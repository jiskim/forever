//go:build scratch

package restoration

// Scratch comparison, not part of the suite: run with
//   go test -tags=with_db,scratch ./sim/shaman/restoration -run TestTalentCompareScratch -v -count=1
// Compares dropping Tidal Focus, Improved Healing Wave or Tidal Mastery to 3/5,
// and prices each loss in MP5 through a measured MP5 weight.

import (
	"encoding/json"
	"fmt"
	"github.com/wowsims/forever/sim/paladin/holy"
	"github.com/wowsims/forever/sim/priest/healer"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	googleProto "google.golang.org/protobuf/proto"

	"github.com/wowsims/forever/sim/core"
	"github.com/wowsims/forever/sim/core/proto"
	"github.com/wowsims/forever/sim/core/simsignals"
	"github.com/wowsims/forever/sim/core/stats"
	_ "github.com/wowsims/forever/sim/encounters"
)

const waterShield = `{"action":{"castSpell":{"spellId":{"spellId":408510}},"condition":{"not":{"val":{"auraIsActive":{"auraId":{"spellId":408510}}}}}}}`

const manaHeader = `
{"action":{"castSpell":{"spellId":{"otherId":"OtherActionResourcePotion"}},"condition":{"cmp":{"op":"OpLt","lhs":{"currentManaPercent":{}},"rhs":{"const":{"val":"60%"}}}}}},
{"action":{"castSpell":{"spellId":{"itemId":12662}},"condition":{"cmp":{"op":"OpLt","lhs":{"currentManaPercent":{}},"rhs":{"const":{"val":"70%"}}}}}},
{"action":{"castSpell":{"spellId":{"spellId":1325256}},"condition":{"cmp":{"op":"OpLe","lhs":{"currentManaPercent":{}},"rhs":{"const":{"val":"55%"}}}}}},`

var scratchRotations = []struct{ name, body string }{
	{"ChainHeal (preset)", "file:chain_heal"},
	{"ChainHeal R1 Riptide (preset)", "file:mana_first"},
	// The Chain Heal preset with only its filler (the last line, Chain Heal Rank 2) replaced.
	{"HealingWave R10 (preset base)", "file:chain_heal|" + `{"action":{"castFriendlySpell":{"spellId":{"spellId":25357},"target":{"type":"Player","index":1}}}}`},
	{"HealingWave R8 (preset base)", "file:chain_heal|" + `{"action":{"castFriendlySpell":{"spellId":{"spellId":10395},"target":{"type":"Player","index":1}}}}`},
	{"Mixed HW R10/CH R2 (preset base)", "file:chain_heal|" + `{"action":{"resetSequence":{"sequenceName":"mix"},"condition":{"sequenceIsComplete":{"sequenceName":"mix"}}}},
{"action":{"sequence":{"name":"mix","actions":[
 {"castFriendlySpell":{"spellId":{"spellId":25357},"target":{"type":"Player","index":1}}},
 {"castFriendlySpell":{"spellId":{"spellId":10622},"target":{"type":"Player","index":1}}}]}}}`},
}

var scratchTalents = []struct{ name, talents string }{
	{"All three 5/5 (no IGW)", "-2552000100000-5530003315013151"},
	{"Yours: Tidal Focus 3/5", "-2552000100002-5330003315013151"},
	{"Imp Healing Wave 3/5", "-2552000100002-3530003315013151"},
	{"Tidal Mastery 3/5", "-2552000100002-5530003313013151"},
}

func scratchRotation(t *testing.T, body string) *proto.APLRotation {
	var data []byte
	preset := strings.HasPrefix(body, "file:")
	if preset {
		var err error
		file, filler, _ := strings.Cut(body[5:], "|")
		data, err = os.ReadFile("../../../ui/specs/shaman/restoration/rotations/" + file + ".apl.json")
		if filler != "" {
			base := &proto.APLRotation{}
			if err := protojson.Unmarshal(data, base); err != nil {
				t.Fatal(err)
			}
			repl := &proto.APLRotation{}
			if err := protojson.Unmarshal([]byte(`{"type":"TypeAPL","priorityList":[`+filler+`]}`), repl); err != nil {
				t.Fatal(err)
			}
			base.PriorityList = append(base.PriorityList[:len(base.PriorityList)-1], repl.PriorityList...)
			if data, err = protojson.Marshal(base); err != nil {
				t.Fatal(err)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	} else {
		data = []byte(`{"type":"TypeAPL","priorityList":[` + waterShield + `,` + body + `]}`)
	}
	rot := &proto.APLRotation{}
	if err := protojson.Unmarshal(data, rot); err != nil {
		t.Fatal(err)
	}
	if preset {
		ws := &proto.APLListItem{}
		if err := protojson.Unmarshal([]byte(waterShield), ws); err != nil {
			t.Fatal(err)
		}
		rot.PriorityList = append([]*proto.APLListItem{ws}, rot.PriorityList...)
	}
	return rot
}

// The test build's consumables (mana potion, rune, elixirs, food, weapon oil), or none with SCRATCH_NO_CONSUMABLES.
func scratchConsumables(preset *proto.ConsumesSpec) *proto.ConsumesSpec {
	if os.Getenv("SCRATCH_NO_CONSUMABLES") != "" {
		return &proto.ConsumesSpec{}
	}
	return preset
}

func scratchRequest(t *testing.T, talents string, rot *proto.APLRotation, duration float64, mp5 float64, iters int32) *proto.RaidSimRequest {
	build := core.GetTestBuildFromJSON(proto.Class_ClassPaladin, "../../../ui/specs/paladin/holy/builds", "holy_testing",
		core.ItemFilter{}, nil, nil)
	bonus := make([]float64, len(proto.Stat_name))
	bonus[proto.Stat_StatMP5] = mp5
	bonus[proto.Stat_StatMana] = scratchBonusMana
	bonus[proto.Stat_StatSpirit] = scratchBonusSpirit
	player := core.WithSpec(&proto.Player{
		Class:              proto.Class_ClassShaman,
		Race:               proto.Race_RaceDwarf,
		Equipment:          scratchGear(),
		Consumables:        scratchConsumables(build.Consumables),
		BonusStats:         &proto.UnitStats{Stats: bonus},
		TalentsString:      talents,
		Rotation:           rot,
		HealingModel:       build.HealingModel,
		DistanceFromTarget: build.StartingDistance,
		ReactionTimeMs:     build.ReactionTimeMs,
		ReactionTimeMaxMs:  build.ReactionTimeMaxMs,
	}, &proto.Player_RestorationShaman{RestorationShaman: &proto.RestorationShaman{
		Options: &proto.RestorationShaman_Options{ClassOptions: &proto.ShamanOptions{}},
	}})
	raidBuffs := build.RaidBuffs
	if os.Getenv("SCRATCH_NO_PRAYER_OF_SPIRIT") != "" {
		raidBuffs = googleProto.Clone(build.RaidBuffs).(*proto.RaidBuffs)
		raidBuffs.PrayerOfSpirit = false
	}
	raid := core.SinglePlayerRaidProto(player, build.PartyBuffs, raidBuffs, build.Debuffs)
	raid.Parties = append(raid.Parties, &proto.Party{})
	raid.TargetDummies = 9
	enc := build.Encounter.Encounter
	enc.Duration = duration
	return &proto.RaidSimRequest{
		Raid:       raid,
		Encounter:  enc,
		SimOptions: &proto.SimOptions{Iterations: iters, RandomSeed: 101},
	}
}

type scratchResult struct {
	hps   float64
	casts map[int32]float64
	mana  map[string]float64 // per 5 s, by source; "spent" is negative
}

func scratchRun(t *testing.T, req *proto.RaidSimRequest) scratchResult {
	res := core.RunRaidSim(req)
	if res.Error != nil {
		t.Fatal(res.Error.Message)
	}
	p := res.RaidMetrics.Parties[0].Players[0]
	casts := map[int32]float64{}
	for _, a := range p.Actions {
		for _, tg := range a.Targets {
			casts[a.Id.GetSpellId()] += float64(tg.Casts) / float64(req.SimOptions.Iterations)
		}
	}
	mana := map[string]float64{}
	per5 := 5 / req.Encounter.Duration / float64(req.SimOptions.Iterations)
	for _, r := range p.Resources {
		if r.Type != proto.ResourceType_ResourceTypeMana {
			continue
		}
		key := "regen"
		switch {
		case r.Gain < 0:
			key = "spent"
		case r.Id.GetSpellId() == 408511:
			key = "waterShield"
		case r.Id.GetSpellId() != 0 && r.Id.GetSpellId() != 1325256 && r.Id.GetSpellId() != 16190:
			key = "regen"
		}
		if id := r.Id.GetSpellId(); id == 1325256 || (id >= 1325250 && id <= 1325260) {
			key = "manaTide"
		}
		if r.Id.GetItemId() != 0 || r.Id.GetOtherId() != 0 && r.Gain > 0 && r.Id.GetOtherId() != proto.OtherAction_OtherActionManaRegen {
			key = "consumables"
		}
		mana[key] += r.Gain * per5
		mana["src:"+r.Id.String()] += r.Gain * per5
	}
	return scratchResult{hps: p.Hps.Avg, casts: casts, mana: mana}
}

func TestTalentCompareScratch(t *testing.T) {
	const iters = 4000
	const mp5Step = 40.0
	for _, duration := range []float64{180, 300} {
		for _, r := range scratchRotations {
			rot := scratchRotation(t, r.body)
			ref := scratchRun(t, scratchRequest(t, scratchTalents[0].talents, rot, duration, 0, iters))
			plus := scratchRun(t, scratchRequest(t, scratchTalents[0].talents, rot, duration, mp5Step, iters))
			w := (plus.hps - ref.hps) / mp5Step
			fmt.Printf("\n=== %s, %.0f s fight | reference HPS %.1f | 1 MP5 = %.3f HPS | casts/fight:", r.name, duration, ref.hps, w)
			for id, c := range ref.casts {
				if c >= 0.5 {
					fmt.Printf(" %d:%.1f", id, c)
				}
			}
			fmt.Println()
			fmt.Printf("  %-24s HPS %7.1f  (reference)                                       | mana/5s: spent %6.1f  waterShield %5.1f  manaTide %5.1f  regen %5.1f  consumables %5.1f\n",
				scratchTalents[0].name, ref.hps, -ref.mana["spent"], ref.mana["waterShield"], ref.mana["manaTide"], ref.mana["regen"], ref.mana["consumables"])
			if duration == 180 && strings.HasPrefix(r.body, "file:") {
				for k, v := range ref.mana {
					if len(k) > 4 && k[:4] == "src:" {
						fmt.Printf("      %s %.1f\n", k, v)
					}
				}
			}
			for _, v := range scratchTalents[1:] {
				got := scratchRun(t, scratchRequest(t, v.talents, rot, duration, 0, iters))
				loss := ref.hps - got.hps
				eq := 0.0
				if w > 0 {
					eq = loss / w
				}
				fmt.Printf("  %-24s HPS %7.1f  last 2 points worth %5.1f HPS (%4.2f%%) = %5.1f MP5 | mana/5s: spent %6.1f  waterShield %5.1f  manaTide %5.1f  regen %5.1f  consumables %5.1f\n",
					v.name, got.hps, loss, 100*loss/ref.hps, eq, -got.mana["spent"], got.mana["waterShield"], got.mana["manaTide"], got.mana["regen"], got.mana["consumables"])
			}
		}
	}
}

var _ = fmt.Sprintf

// SCRATCH_GEAR=dir/name (no .gear.siml/.gear.json) picks the gear; Resto Phase 1 BiS otherwise.
func scratchGear() *proto.EquipmentSpec {
	if g := os.Getenv("SCRATCH_GEAR"); g != "" {
		i := strings.LastIndex(g, "/")
		return core.GetGearSet(g[:i], g[i+1:]).GearSet
	}
	return core.GetGearSet("../../../ui/specs/shaman/restoration/gear_sets", "phase1_bis").GearSet
}

// Where does 5/5 Tidal Mastery (Tidal Focus 3/5) overtake 5/5 Tidal Focus (Tidal Mastery 3/5) as mana grows?
func TestCritVsFocusCrossover(t *testing.T) {
	const iters = 2000
	focus := "-2552000100002-5530003313013151" // TF 5/5, TM 3/5
	crit := "-2552000100002-5330003315013151"  // TF 3/5, TM 5/5
	for _, duration := range []float64{180, 300} {
		for _, r := range scratchRotations {
			rot := scratchRotation(t, r.body)
			fmt.Printf("\n=== %s, %.0f s\n", r.name, duration)
			for mp5 := 0.0; mp5 <= 1000; mp5 += 50 {
				f := scratchRun(t, scratchRequest(t, focus, rot, duration, mp5, iters))
				c := scratchRun(t, scratchRequest(t, crit, rot, duration, mp5, iters))
				spent := -f.mana["spent"] * duration / 5
				winner := "Tidal Focus"
				if c.hps > f.hps {
					winner = "CRIT (Tidal Mastery)"
				}
				fmt.Printf("  +%4.0f MP5 (+%5.0f mana/fight) | spent %6.0f mana/fight | HPS focus %7.1f  crit %7.1f  diff %+6.1f  -> %s\n",
					mp5, mp5*duration/5, spent, f.hps, c.hps, c.hps-f.hps, winner)
				if c.hps > f.hps+0.5 && mp5 > 0 {
					// one more step to confirm, then stop
					mp5 += 50
					f2 := scratchRun(t, scratchRequest(t, focus, rot, duration, mp5, iters))
					c2 := scratchRun(t, scratchRequest(t, crit, rot, duration, mp5, iters))
					fmt.Printf("  +%4.0f MP5 (+%5.0f mana/fight) | HPS focus %7.1f  crit %7.1f  diff %+6.1f (confirm)\n", mp5, mp5*duration/5, f2.hps, c2.hps, c2.hps-f2.hps)
					break
				}
			}
		}
	}
}

var scratchBonusMana float64

// How much max mana before the 2% crit of Tidal Mastery 5/5 (vs 3/5) returns 30 mana per 5 s through Water Shield?
func TestWaterShieldManaScaling(t *testing.T) {
	const iters = 2000
	tm5 := "-2552000100000-5530003315013151"
	tm3 := "-2552000100002-5530003313013151"
	defer func() { scratchBonusMana = 0 }()
	for _, r := range scratchRotations {
		rot := scratchRotation(t, r.body)
		fmt.Printf("\n=== %s, 180 s\n", r.name)
		for _, extra := range []float64{0, 5000, 10000, 20000, 40000, 80000} {
			scratchBonusMana = extra
			req5 := scratchRequest(t, tm5, rot, 180, 0, iters)
			stats := core.ComputeStats(&proto.ComputeStatsRequest{Raid: req5.Raid, Encounter: req5.Encounter})
			maxMana := stats.RaidStats.Parties[0].Players[0].FinalStats.Stats[proto.Stat_StatMana]
			a := scratchRun(t, req5)
			b := scratchRun(t, scratchRequest(t, tm3, rot, 180, 0, iters))
			d := a.mana["waterShield"] - b.mana["waterShield"]
			fmt.Printf("  max mana %6.0f | Water Shield mana/5s  TM5 %6.1f  TM3 %6.1f  -> 2%% crit adds %5.2f mana/5s (%.3f per 1000 max mana)\n",
				maxMana, a.mana["waterShield"], b.mana["waterShield"], d, d/maxMana*1000)
		}
	}
}

var scratchBonusSpirit float64

// Spirit priced in MP5: by the mana it returns and by the healing it buys.
func TestSpiritVsMP5(t *testing.T) {
	const iters = 4000
	const step = 40.0
	build := "-2552000100002-5530003313013151" // TF 5/5, TM 3/5, IHW 5/5, Improved Ghost Wolf
	defer func() { scratchBonusSpirit = 0 }()
	total := func(r scratchResult) float64 {
		g := 0.0
		for k, v := range r.mana {
			if len(k) > 4 && k[:4] == "src:" && v > 0 {
				g += v
			}
		}
		return g
	}
	for _, duration := range []float64{180, 300} {
		for _, r := range scratchRotations {
			rot := scratchRotation(t, r.body)
			scratchBonusSpirit = 0
			ref := scratchRun(t, scratchRequest(t, build, rot, duration, 0, iters))
			mp5 := scratchRun(t, scratchRequest(t, build, rot, duration, step, iters))
			scratchBonusSpirit = step
			spi := scratchRun(t, scratchRequest(t, build, rot, duration, 0, iters))
			scratchBonusSpirit = 0
			req := scratchRequest(t, build, rot, duration, 0, 1)
			st := core.ComputeStats(&proto.ComputeStatsRequest{Raid: req.Raid, Encounter: req.Encounter})
			fs := st.RaidStats.Parties[0].Players[0].FinalStats.Stats
			hMP5 := (mp5.hps - ref.hps) / step
			hSpi := (spi.hps - ref.hps) / step
			mMP5 := (total(mp5) - total(ref)) / step
			mSpi := (total(spi) - total(ref)) / step
			fmt.Printf("%-30s %3.0fs | spirit %4.0f int %4.0f | per point: MP5 +%.2f mana/5s +%.3f HPS, Spirit +%.2f mana/5s +%.3f HPS | 1 Spirit = %.2f MP5 by mana, %.2f MP5 by HPS\n",
				r.name, duration, fs[proto.Stat_StatSpirit], fs[proto.Stat_StatIntellect], mMP5, hMP5, mSpi, hSpi, mSpi/mMP5, hSpi/hMP5)
		}
	}
}

// HPS stat weights for a 5 minute fight on the highest-HPS rotation, the WoWSims Chain Heal preset.
func TestStatWeights5Min(t *testing.T) {
	build := "-2552000100002-5530003313013151" // TF 5/5, TM 3/5, IHW 5/5, Improved Ghost Wolf
	rot := scratchRotation(t, "file:chain_heal")
	req := scratchRequest(t, build, rot, 300, 0, 40000)
	player := req.Raid.Parties[0].Players[0]
	statList := []proto.Stat{proto.Stat_StatIntellect, proto.Stat_StatSpirit, proto.Stat_StatHealingPower,
		proto.Stat_StatCritRating, proto.Stat_StatHasteRating, proto.Stat_StatMP5, proto.Stat_StatStamina}
	pseudo := []proto.PseudoStat{proto.PseudoStat_PseudoStatSpellCritPercent}
	res := core.StatWeights(&proto.StatWeightsRequest{
		Player:             player,
		Raid:               req.Raid,
		RaidBuffs:          req.Raid.Buffs,
		Encounter:          req.Encounter,
		SimOptions:         &proto.SimOptions{Iterations: 40000, RandomSeed: 101},
		StatsToWeigh:       statList,
		PseudoStatsToWeigh: pseudo,
		EpReferenceStat:    proto.Stat_StatHealingPower,
		HpsReferenceStat:   proto.Stat_StatHealingPower,
	})
	if res.Error != nil {
		t.Fatal(res.Error.Message)
	}
	h := res.Hps
	mp5 := h.Weights.Stats[proto.Stat_StatMP5]
	fmt.Printf("\n=== HPS stat weights, Chain Heal preset, 300 s, P1 BiS, TF 5/5 TM 3/5\n")
	fmt.Printf("  %-22s %10s %8s %10s %10s\n", "stat", "HPS/point", "±", "EP (HP=1)", "in MP5")
	for _, s := range statList {
		fmt.Printf("  %-22s %10.3f %8.3f %10.3f %10.2f\n", s.String(), h.Weights.Stats[s], h.WeightsStdev.Stats[s], h.EpValues.Stats[s], h.Weights.Stats[s]/mp5)
	}
	for _, s := range pseudo {
		fmt.Printf("  %-22s %10.3f %8.3f %10.3f %10.2f  (per 1%%)\n", s.String(), h.Weights.PseudoStats[s], h.WeightsStdev.PseudoStats[s], h.EpValues.PseudoStats[s], h.Weights.PseudoStats[s]/mp5)
	}
}

// At what fight length do the mana stats overtake Healing Power? Chain Heal preset, P1 BiS, final build.
func TestStatWeightsByDuration(t *testing.T) {
	build := "-2552000100002-5530003313013151"
	rot := scratchRotation(t, "file:chain_heal")
	statList := []proto.Stat{proto.Stat_StatIntellect, proto.Stat_StatSpirit, proto.Stat_StatHealingPower,
		proto.Stat_StatCritRating, proto.Stat_StatMP5}
	fmt.Printf("\n  %5s | %7s | EP (Healing Power = 1): %6s %6s %6s %6s | spent before OOM?\n", "fight", "HPS", "MP5", "Spirit", "Int", "Crit")
	for _, d := range []float64{30, 45, 60, 75, 90, 105, 120, 150, 180, 240, 300, 420} {
		req := scratchRequest(t, build, rot, d, 0, 20000)
		res := core.StatWeights(&proto.StatWeightsRequest{
			Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
			SimOptions:   &proto.SimOptions{Iterations: 20000, RandomSeed: 101},
			StatsToWeigh: statList, EpReferenceStat: proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
		})
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		base := scratchRun(t, scratchRequest(t, build, rot, d, 0, 2000))
		ep := res.Hps.EpValues.Stats
		fmt.Printf("  %4.0fs | %7.1f |                         %6.2f %6.2f %6.2f %6.2f | mana spent %6.0f\n",
			d, base.hps, ep[proto.Stat_StatMP5], ep[proto.Stat_StatSpirit], ep[proto.Stat_StatIntellect], ep[proto.Stat_StatCritRating], -base.mana["spent"]*d/5)
	}
}

// How many Spirit equal 1% crit as max mana grows? Both priced in MP5 by HPS stat weights.
func TestSpiritPerCritByMana(t *testing.T) {
	build := "-2552000100002-5530003313013151"
	rot := scratchRotation(t, "file:chain_heal")
	defer func() { scratchBonusMana = 0 }()
	for _, d := range []float64{180, 300} {
		fmt.Printf("\n=== Chain Heal preset, %.0f s\n  %8s | %8s %8s %8s | %s\n", d, "max mana", "MP5 HPS", "1% crit", "Spirit", "Spirit per 1% crit")
		for _, extra := range []float64{0, 1000, 2500, 5000, 10000, 20000, 40000} {
			scratchBonusMana = extra
			req := scratchRequest(t, build, rot, d, 0, 20000)
			st := core.ComputeStats(&proto.ComputeStatsRequest{Raid: req.Raid, Encounter: req.Encounter})
			maxMana := st.RaidStats.Parties[0].Players[0].FinalStats.Stats[proto.Stat_StatMana]
			res := core.StatWeights(&proto.StatWeightsRequest{
				Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
				SimOptions:         &proto.SimOptions{Iterations: 20000, RandomSeed: 101},
				StatsToWeigh:       []proto.Stat{proto.Stat_StatSpirit, proto.Stat_StatMP5, proto.Stat_StatHealingPower},
				PseudoStatsToWeigh: []proto.PseudoStat{proto.PseudoStat_PseudoStatSpellCritPercent},
				EpReferenceStat:    proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
			})
			if res.Error != nil {
				t.Fatal(res.Error.Message)
			}
			w := res.Hps.Weights
			mp5 := w.Stats[proto.Stat_StatMP5]
			spi := w.Stats[proto.Stat_StatSpirit]
			crit := w.PseudoStats[proto.PseudoStat_PseudoStatSpellCritPercent]
			fmt.Printf("  %8.0f | %8.3f %8.2f %8.2f | %6.1f   (1%% crit = %.2f MP5, 1 Spirit = %.2f MP5)\n",
				maxMana, mp5, crit, spi, crit/spi, crit/mp5, spi/mp5)
		}
	}
}

func castOn(id int) string {
	return fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":%d},"target":{"type":"Player","index":1}}}}`, id)
}

func castOnIf(id int, manaAbove string) string {
	return fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":%d},"target":{"type":"Player","index":1}},"condition":{"cmp":{"op":"OpGt","lhs":{"currentManaPercent":{}},"rhs":{"const":{"val":"%s"}}}}}}`, id, manaAbove)
}

// Which spell or rank heals the most over the whole fight?
func TestMostEfficientRotation(t *testing.T) {
	build := "-2552000100002-5530003313013151"
	const rt3, rt1 = 1239243, 408521
	type cand struct{ name, body string }
	spam := func(name string, riptide int, spells ...string) cand {
		b := manaHeader
		if riptide != 0 {
			b += castOn(riptide) + ","
		}
		for i, s := range spells {
			if i > 0 {
				b += ","
			}
			b += s
		}
		return cand{name, b}
	}
	cands := []cand{
		{"WoWSims preset: CH R2 + RT R3/R2", "file:chain_heal"},
		{"WoWSims preset: CH R2 + RT R1", "file:mana_first"},
		spam("CH R3 + RT R3", rt3, castOn(10623)),
		spam("CH R2 + RT R3", rt3, castOn(10622)),
		spam("CH R1 + RT R3", rt3, castOn(1064)),
		spam("CH R1 + RT R1", rt1, castOn(1064)),
		spam("CH R3>60% R2>30% else R1 + RT R3", rt3, castOnIf(10623, "60%"), castOnIf(10622, "30%"), castOn(1064)),
		spam("HW R10 + RT R3", rt3, castOn(25357)),
		spam("HW R8 + RT R3", rt3, castOn(10395)),
		spam("HW R7 + RT R3", rt3, castOn(8005)),
		spam("HW R6 + RT R3", rt3, castOn(959)),
		spam("HW R5 + RT R3", rt3, castOn(939)),
		spam("HW R4 + RT R3", rt3, castOn(913)),
		spam("HW R4 (no Riptide)", 0, castOn(913)),
		spam("LHW R6 + RT R3", rt3, castOn(10468)),
		spam("LHW R4 + RT R3", rt3, castOn(10466)),
	}
	durations := []float64{180, 300, 420, 600}
	fmt.Printf("\n  %-36s", "rotation (total healing, thousands)")
	for _, d := range durations {
		fmt.Printf(" | %4.0fs HPS   total", d)
	}
	fmt.Printf(" | heal/mana @300s\n")
	for _, c := range cands {
		rot := scratchRotation(t, c.body)
		fmt.Printf("  %-36s", c.name)
		var hpm float64
		for _, d := range durations {
			r := scratchRun(t, scratchRequest(t, build, rot, d, 0, 3000))
			fmt.Printf(" | %8.1f %6.0fk", r.hps, r.hps*d/1000)
			if d == 300 {
				hpm = r.hps / -r.mana["spent"] * 5 / 1 // healing per 5 s / mana per 5 s
			}
		}
		fmt.Printf(" | %5.2f\n", hpm)
	}
}

// Pure HPS: 2% crit (TM 5/5, IHW 3/5) against 0.2 s faster Healing Wave (IHW 5/5, TM 3/5), Tidal Focus 5/5 in both.
func TestCritVsCastTime(t *testing.T) {
	crit := "-2552000100002-3530003315013151"
	fast := "-2552000100002-5530003313013151"
	for _, r := range scratchRotations {
		rot := scratchRotation(t, r.body)
		fmt.Printf("\n=== %s\n", r.name)
		for _, d := range []float64{60, 90, 120, 150, 180, 240, 300} {
			c := scratchRun(t, scratchRequest(t, crit, rot, d, 0, 6000))
			f := scratchRun(t, scratchRequest(t, fast, rot, d, 0, 6000))
			w := "2% crit"
			if f.hps > c.hps {
				w = "-0.2s cast"
			}
			fmt.Printf("  %4.0fs | 2%% crit %7.1f | -0.2s cast %7.1f | diff %+6.1f HPS (%+5.2f%%) -> %s\n", d, c.hps, f.hps, c.hps-f.hps, 100*(c.hps-f.hps)/f.hps, w)
		}
	}
}

// HPS stat weights (EP, Healing Power = 1) by fight length for every rotation, on the final build.
func TestStatWeightsByDurationAllRotations(t *testing.T) {
	build := "-2552000100002-3530003315013151" // IHW 3/5, TF 5/5, TM 5/5, Improved Ghost Wolf
	statList := []proto.Stat{proto.Stat_StatMP5, proto.Stat_StatSpirit, proto.Stat_StatIntellect,
		proto.Stat_StatHealingPower, proto.Stat_StatCritRating, proto.Stat_StatHasteRating}
	for _, r := range scratchRotations {
		rot := scratchRotation(t, r.body)
		fmt.Printf("\n=== %s\n  %5s | %7s | %6s %6s %6s %6s %6s %6s | priority\n", r.name, "fight", "HPS", "MP5", "Spirit", "Int", "HealP", "Crit", "Haste")
		for _, d := range []float64{60, 120, 180, 240, 300, 420} {
			req := scratchRequest(t, build, rot, d, 0, 20000)
			res := core.StatWeights(&proto.StatWeightsRequest{
				Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
				SimOptions:   &proto.SimOptions{Iterations: 20000, RandomSeed: 101},
				StatsToWeigh: statList, EpReferenceStat: proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
			})
			if res.Error != nil {
				t.Fatal(res.Error.Message)
			}
			ep := res.Hps.EpValues.Stats
			base := scratchRun(t, scratchRequest(t, build, rot, d, 0, 2000))
			names := map[proto.Stat]string{proto.Stat_StatMP5: "MP5", proto.Stat_StatSpirit: "Spirit", proto.Stat_StatIntellect: "Int",
				proto.Stat_StatHealingPower: "HealP", proto.Stat_StatCritRating: "Crit", proto.Stat_StatHasteRating: "Haste"}
			order := append([]proto.Stat(nil), statList...)
			sort.SliceStable(order, func(i, j int) bool { return ep[order[i]] > ep[order[j]] })
			prio := ""
			for i, s := range order {
				if i > 0 {
					prio += " > "
				}
				prio += names[s]
			}
			fmt.Printf("  %4.0fs | %7.1f | %6.2f %6.2f %6.2f %6.2f %6.2f %6.2f | %s\n", d, base.hps,
				ep[proto.Stat_StatMP5], ep[proto.Stat_StatSpirit], ep[proto.Stat_StatIntellect], ep[proto.Stat_StatHealingPower],
				ep[proto.Stat_StatCritRating], ep[proto.Stat_StatHasteRating], prio)
		}
	}
}

// Prints each rotation's final priority list, one action per line.
func TestPrintRotations(t *testing.T) {
	for _, r := range scratchRotations {
		rot := scratchRotation(t, r.body)
		fmt.Printf("\n=== %s\n", r.name)
		for i, item := range rot.PriorityList {
			b, _ := protojson.Marshal(item)
			fmt.Printf("  %d. %s\n", i+1, b)
		}
	}
}

// For each fight length: the rotation with the most HPS, and its stat weights.
func TestStatWeightsBestRotation(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	cands := append([]struct{ name, body string }{
		{"CH R3 (preset base)", "file:chain_heal|" + castOn(10623)},
		{"CH R3 >50% mana else R2 (preset base)", "file:chain_heal|" + castOnIf(10623, "50%") + "," + castOn(10622)},
		{"CH R3 >70% mana else R2 (preset base)", "file:chain_heal|" + castOnIf(10623, "70%") + "," + castOn(10622)},
	}, scratchRotations...)
	statList := []proto.Stat{proto.Stat_StatMP5, proto.Stat_StatSpirit, proto.Stat_StatIntellect,
		proto.Stat_StatHealingPower, proto.Stat_StatCritRating, proto.Stat_StatHasteRating}
	names := map[proto.Stat]string{proto.Stat_StatMP5: "MP5", proto.Stat_StatSpirit: "Spirit", proto.Stat_StatIntellect: "Int",
		proto.Stat_StatHealingPower: "HealP", proto.Stat_StatCritRating: "Crit", proto.Stat_StatHasteRating: "Haste"}
	for _, d := range []float64{30, 60, 90, 120, 180, 240, 300, 420} {
		fmt.Printf("\n=== %.0f s fight: HPS by rotation\n", d)
		best, bestHPS := -1, 0.0
		for i, c := range cands {
			r := scratchRun(t, scratchRequest(t, build, scratchRotation(t, c.body), d, 0, 4000))
			fmt.Printf("    %-40s %7.1f\n", c.name, r.hps)
			if r.hps > bestHPS {
				best, bestHPS = i, r.hps
			}
		}
		req := scratchRequest(t, build, scratchRotation(t, cands[best].body), d, 0, 20000)
		res := core.StatWeights(&proto.StatWeightsRequest{
			Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
			SimOptions:   &proto.SimOptions{Iterations: 20000, RandomSeed: 101},
			StatsToWeigh: statList, EpReferenceStat: proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
		})
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		ep := res.Hps.EpValues.Stats
		order := append([]proto.Stat(nil), statList...)
		sort.SliceStable(order, func(i, j int) bool { return ep[order[i]] > ep[order[j]] })
		prio := ""
		for i, s := range order {
			if i > 0 {
				prio += " > "
			}
			prio += names[s]
		}
		fmt.Printf("  BEST %.0fs: %s (%.1f HPS) | EP MP5 %.2f Spirit %.2f Int %.2f HealP 1 Crit %.2f Haste %.2f | %s\n", d, cands[best].name, bestHPS,
			ep[proto.Stat_StatMP5], ep[proto.Stat_StatSpirit], ep[proto.Stat_StatIntellect], ep[proto.Stat_StatCritRating], ep[proto.Stat_StatHasteRating], prio)
	}
}

// Riptide rank choice under the Chain Heal fillers: the preset's R3/R2 alternation against one rank only.
func TestRiptideRanks(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	alt := `{"action":{"resetSequence":{"sequenceName":"ranks"},"condition":{"sequenceIsComplete":{"sequenceName":"ranks"}}}},
{"action":{"sequence":{"name":"ranks","actions":[` + `{"castFriendlySpell":{"spellId":{"spellId":1239243},"target":{"type":"Player","index":1}}},{"castFriendlySpell":{"spellId":{"spellId":1239242},"target":{"type":"Player","index":1}}}]}}}`
	riptides := []struct{ name, body string }{
		{"RT R3/R2 alternating (preset)", alt},
		{"RT R3 only", castOn(1239243)},
		{"RT R2 only", castOn(1239242)},
		{"RT R1 only", castOn(408521)},
	}
	fillers := []struct{ name, body string }{
		{"CH R2", castOn(10622)},
		{"CH R3>70% else R2", castOnIf(10623, "70%") + "," + castOn(10622)},
		{"CH R3", castOn(10623)},
	}
	durations := []float64{60, 120, 180, 300, 420}
	for _, f := range fillers {
		fmt.Printf("\n=== filler %s\n  %-32s", f.name, "")
		for _, d := range durations {
			fmt.Printf(" %7.0fs", d)
		}
		fmt.Println()
		for _, r := range riptides {
			rot := scratchRotation(t, manaHeader+r.body+","+f.body)
			fmt.Printf("  %-32s", r.name)
			for _, d := range durations {
				fmt.Printf(" %8.1f", scratchRun(t, scratchRequest(t, build, rot, d, 0, 4000)).hps)
			}
			fmt.Println()
		}
	}
}

// The random healing fight, with its inputs changed by set (label -> number; a Bool input takes 0 or 1).
func healingFight(t *testing.T, req *proto.RaidSimRequest, set map[string]float64) *proto.RaidSimRequest {
	preset := core.GetPresetTargetWithPath("Default/Healing: Random Raid")
	if preset == nil {
		t.Fatal("no healing fight preset")
	}
	target := googleProto.Clone(preset.Config).(*proto.Target)
	for _, in := range target.TargetInputs {
		if v, ok := set[in.Label]; ok {
			in.NumberValue = v
			in.BoolValue = v != 0
		}
	}
	req.Encounter = googleProto.Clone(req.Encounter).(*proto.Encounter)
	req.Encounter.Targets = []*proto.Target{target}
	return req
}

var raid1Target = regexp.MustCompile(`"target":\s*\{\s*"type":\s*"Player",\s*"index":\s*1\s*\}`)
var raid1TargetUnit = regexp.MustCompile(`"targetUnit":\s*\{\s*"type":\s*"Player",\s*"index":\s*1\s*\}`)

// Where the rotation's closing Chain Heal lines start (ranks 3, 2 and 1 by the most injured's missing health).
func chainHealFillerStart(rot *proto.APLRotation) int {
	i := len(rot.PriorityList)
	for i > 0 {
		c := rot.PriorityList[i-1].Action.GetCastFriendlySpell()
		if c == nil {
			break
		}
		if id := c.SpellId.GetSpellId(); id != 1064 && id != 10622 && id != 10623 {
			break
		}
		i--
	}
	return i
}

// The rotation with every action on raid member 1 aimed at the most injured member instead.
func mostInjured(t *testing.T, rot *proto.APLRotation) *proto.APLRotation {
	b, err := protojson.Marshal(rot)
	if err != nil {
		t.Fatal(err)
	}
	out := &proto.APLRotation{}
	j := raid1Target.ReplaceAllString(string(b), `"target":{"type":"MostInjuredFriendlyTarget"}`)
	j = raid1TargetUnit.ReplaceAllString(j, `"targetUnit":{"type":"MostInjuredFriendlyTarget"}`)
	if err := protojson.Unmarshal([]byte(j), out); err != nil {
		t.Fatal(err)
	}
	return out
}

type healingFightResult struct {
	hps, raw, chTargets float64
	chShare             float64 // Chain Heals among the filler heals cast.
	chPerMin            float64
	regen5, shield5     float64 // Spirit regen and Water Shield mana per 5 s.
	shieldPerMin        float64 // Water Shield casts.
}

func healingFightRun(t *testing.T, req *proto.RaidSimRequest) healingFightResult {
	res := core.RunRaidSim(req)
	if res.Error != nil {
		t.Fatal(res.Error.Message)
	}
	p := res.RaidMetrics.Parties[0].Players[0]
	n := float64(req.SimOptions.Iterations)
	var raw, chCasts, chHits, singleCasts float64
	for _, a := range p.Actions {
		id := a.Id.GetSpellId()
		for _, tg := range a.Targets {
			raw += tg.Healing
			if id == 1064 || id == 10622 || id == 10623 {
				chCasts += float64(tg.Casts)
				chHits += float64(tg.Hits + tg.Crits)
			}
			if id == 10395 || id == 25357 || id == 10468 || id == 8005 {
				singleCasts += float64(tg.Casts)
			}
		}
	}
	r := healingFightResult{hps: p.Hps.Avg, raw: raw / n / req.Encounter.Duration}
	if chCasts > 0 {
		r.chTargets = chHits / chCasts
	}
	r.chPerMin = chCasts / n / req.Encounter.Duration * 60
	per5 := 5 / n / req.Encounter.Duration
	for _, res := range p.Resources {
		switch {
		case res.Type != proto.ResourceType_ResourceTypeMana:
		case res.Id.GetOtherId() == proto.OtherAction_OtherActionManaRegen:
			r.regen5 += res.ActualGain * per5
		case res.Id.GetSpellId() == 408511:
			r.shield5 += res.ActualGain * per5
		}
	}
	for _, a := range p.Actions {
		if a.Id.GetSpellId() == 408510 {
			for _, tg := range a.Targets {
				r.shieldPerMin += float64(tg.Casts) / n / req.Encounter.Duration * 60
			}
		}
	}
	if chCasts+singleCasts > 0 {
		r.chShare = chCasts / (chCasts + singleCasts)
	}
	return r
}

// Effective HPS in the random healing fight, by incoming raid damage, for the main rotations aimed at
// the most injured member, and the Chain Heal preset left on raid member 1.
func TestHealingFight(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"CH R2 preset, fixed on member 1", scratchRotation(t, "file:chain_heal")},
		{"CH R2 preset, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal"))},
		{"CH R3>70% else R2, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOnIf(10623, "70%")+","+castOn(10622)))},
		{"CH R3, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10623)))},
		{"HW R8, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10395)))},
	}
	for _, d := range []float64{180, 300} {
		for _, dps := range []float64{600, 900, 1200, 1500} {
			fmt.Printf("\n=== %.0f s, raid DPS %.0f (9 members x 5000 HP, 15 yd spread, caster walks 2 s every ~20 s)\n", d, dps)
			fmt.Printf("  %-34s %8s %8s %9s %8s\n", "rotation", "eff HPS", "raw HPS", "overheal", "CH tgts")
			for _, r := range rots {
				res := healingFightRun(t, healingFight(t, scratchRequest(t, build, r.rot, d, 0, 2000), map[string]float64{"Raid DPS": dps}))
				fmt.Printf("  %-34s %8.1f %8.1f %8.1f%% %8.2f\n", r.name, res.hps, res.raw, 100*(1-res.hps/res.raw), res.chTargets)
			}
		}
	}
}

// How spread and caster movement change the Chain Heal preset aimed at the most injured member.
func TestHealingFightKnobs(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	rot := mostInjured(t, scratchRotation(t, "file:chain_heal"))
	cases := []struct {
		name string
		set  map[string]float64
	}{
		{"stacked, no walking", map[string]float64{"Spread (yards)": 0, "Caster move interval (s)": 0}},
		{"15 yd spread, no walking", map[string]float64{"Caster move interval (s)": 0}},
		{"15 yd spread, 2 s walk / ~20 s (default)", nil},
		{"15 yd spread, 2 s walk / ~20 s, cancel casts", map[string]float64{"Finish casts before moving": 0}},
		{"15 yd spread, 3 s walk / ~10 s", map[string]float64{"Caster move interval (s)": 10, "Caster move duration (s)": 3}},
		{"25 yd spread, 2 s walk / ~20 s", map[string]float64{"Spread (yards)": 25}},
	}
	fmt.Printf("  %-46s %8s %8s %9s %8s\n", "setting", "eff HPS", "raw HPS", "overheal", "CH tgts")
	for _, c := range cases {
		set := map[string]float64{"Raid DPS": 1200}
		for k, v := range c.set {
			set[k] = v
		}
		res := healingFightRun(t, healingFight(t, scratchRequest(t, build, rot, 300, 0, 2000), set))
		fmt.Printf("  %-46s %8.1f %8.1f %8.1f%% %8.2f\n", c.name, res.hps, res.raw, 100*(1-res.hps/res.raw), res.chTargets)
	}
}

// Effective-HPS stat weights in the spread healing fight, by fight length, for the rotation with the most effective HPS.
func TestHealingFightStatWeights(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	cands := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"CH R2 preset", mostInjured(t, scratchRotation(t, "file:chain_heal"))},
		{"CH R3>70% else R2", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOnIf(10623, "70%")+","+castOn(10622)))},
		{"CH R3", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10623)))},
		{"HW R8", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10395)))},
	}
	statList := []proto.Stat{proto.Stat_StatMP5, proto.Stat_StatSpirit, proto.Stat_StatIntellect,
		proto.Stat_StatHealingPower, proto.Stat_StatCritRating, proto.Stat_StatHasteRating}
	names := map[proto.Stat]string{proto.Stat_StatMP5: "MP5", proto.Stat_StatSpirit: "Spirit", proto.Stat_StatIntellect: "Int",
		proto.Stat_StatHealingPower: "HealP", proto.Stat_StatCritRating: "Crit", proto.Stat_StatHasteRating: "Haste"}
	for _, dps := range []float64{900, 1500} {
		set := map[string]float64{"Raid DPS": dps}
		fmt.Printf("\n=== raid DPS %.0f\n", dps)
		for _, d := range []float64{60, 120, 180, 240, 300, 420} {
			best, bestHPS := -1, 0.0
			for i, c := range cands {
				r := healingFightRun(t, healingFight(t, scratchRequest(t, build, c.rot, d, 0, 2000), set))
				if r.hps > bestHPS {
					best, bestHPS = i, r.hps
				}
			}
			req := healingFight(t, scratchRequest(t, build, cands[best].rot, d, 0, 20000), set)
			res := core.StatWeights(&proto.StatWeightsRequest{
				Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
				SimOptions:   &proto.SimOptions{Iterations: 20000, RandomSeed: 101},
				StatsToWeigh: statList, EpReferenceStat: proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
			})
			if res.Error != nil {
				t.Fatal(res.Error.Message)
			}
			ep := res.Hps.EpValues.Stats
			order := append([]proto.Stat(nil), statList...)
			sort.SliceStable(order, func(i, j int) bool { return ep[order[i]] > ep[order[j]] })
			prio := ""
			for i, s := range order {
				if i > 0 {
					prio += " > "
				}
				prio += names[s]
			}
			fmt.Printf("  BEST %3.0fs | %-18s %6.1f | MP5 %.2f Spirit %.2f Int %.2f HealP 1 Crit %.2f Haste %.2f | %s\n", d, cands[best].name, bestHPS,
				ep[proto.Stat_StatMP5], ep[proto.Stat_StatSpirit], ep[proto.Stat_StatIntellect], ep[proto.Stat_StatCritRating], ep[proto.Stat_StatHasteRating], prio)
		}
	}
}

// The log replay fight with the timeline from SCRATCH_TIMELINE, its inputs changed by set.
func replayFight(t *testing.T, req *proto.RaidSimRequest, set map[string]float64) *proto.RaidSimRequest {
	return replayFightFile(t, req, set, os.Getenv("SCRATCH_TIMELINE"))
}

// The log replay fight with the timeline at path, its inputs changed by set.
func replayFightFile(t *testing.T, req *proto.RaidSimRequest, set map[string]float64, path string) *proto.RaidSimRequest {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("set SCRATCH_TIMELINE to a wcl_timeline export: ", err)
	}
	tl := &proto.HealingTimeline{}
	if err := protojson.Unmarshal(data, tl); err != nil {
		t.Fatal(err)
	}
	target := googleProto.Clone(core.GetPresetTargetWithPath("Default/Healing: Log Replay").Config).(*proto.Target)
	for _, in := range target.TargetInputs {
		if v, ok := set[in.Label]; ok {
			in.NumberValue = v
			in.BoolValue = v != 0
		}
	}
	target.HealingTimeline = tl
	req.Raid = googleProto.Clone(req.Raid).(*proto.Raid)
	// The other healers the sim can play join the raid, one a party after the healer's, in the timeline's order;
	// the rest (Resto Druid has no heals in the sim) keep their logged heals. SCRATCH_SOLO_HEALER: none of them.
	var simulated []*proto.HealingTimeline_Healer
	if os.Getenv("SCRATCH_SOLO_HEALER") == "" {
		for _, h := range tl.Healers {
			if player := replayHealerPlayer(t, h, req.Raid.Parties[0].Players[0]); player != nil {
				simulated = append(simulated, h)
				req.Raid.Parties = append(req.Raid.Parties, &proto.Party{Players: []*proto.Player{player}})
			}
		}
	}
	tl.Healers = simulated
	// A dummy for each other logged player, up to a 40-player raid, in the parties' free slots.
	dummies := int32(min(39-len(simulated), max(9, len(tl.Players)-1-len(simulated))))
	req.Raid.TargetDummies = dummies
	for free := 4 + 4*len(simulated) + 5*(len(req.Raid.Parties)-1-len(simulated)); free < int(dummies); free += 5 {
		req.Raid.Parties = append(req.Raid.Parties, &proto.Party{})
	}
	req.Encounter = googleProto.Clone(req.Encounter).(*proto.Encounter)
	req.Encounter.Targets = []*proto.Target{target}
	req.Encounter.Duration = tl.Duration
	req.Encounter.DurationVariation = 0
	return req
}

// The sim healer in the replaced healer's place: effective HPS by rotation, against what they did in the log.
func TestLogReplay(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"CH R2 preset, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal"))},
		{"CH R3>70% else R2, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOnIf(10623, "70%")+","+castOn(10622)))},
		{"CH R3, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10623)))},
		{"HW R8, most injured", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10395)))},
		{"CH R2 preset, fixed on member 1", scratchRotation(t, "file:chain_heal")},
	}
	cases := []struct {
		name string
		set  map[string]float64
	}{
		{"as logged", nil},
		{"no Prayer of Mending", map[string]float64{"Simulate Prayer of Mending": 0}},
	}
	for _, c := range cases {
		fmt.Printf("\n=== %s\n  %-34s %8s %8s %9s %8s\n", c.name, "rotation", "eff HPS", "raw HPS", "overheal", "CH tgts")
		for _, r := range rots {
			res := healingFightRun(t, replayFight(t, scratchRequest(t, build, r.rot, 0, 0, 2000), c.set))
			fmt.Printf("  %-34s %8.1f %8.1f %8.1f%% %8.2f\n", r.name, res.hps, res.raw, 100*(1-res.hps/res.raw), res.chTargets)
		}
	}
}

// Prayer of Mending procs per replay, from the dummies' health metrics, against the log's.
func TestLogReplayMendingProcs(t *testing.T) {
	rot := mostInjured(t, scratchRotation(t, "file:chain_heal"))
	req := replayFight(t, scratchRequest(t, "-2552000100002-3530003315013151", rot, 0, 0, 500), nil)
	res := core.RunRaidSim(req)
	if res.Error != nil {
		t.Fatal(res.Error.Message)
	}
	var procs, gain, logged float64
	for _, party := range res.RaidMetrics.Parties {
		for _, p := range party.Players {
			for _, r := range p.Resources {
				if r.Type == proto.ResourceType_ResourceTypeHealth && r.Id.GetSpellId() == 1313381 {
					procs += float64(r.Events)
					gain += r.ActualGain
				}
			}
		}
	}
	for _, h := range req.Encounter.Targets[0].HealingTimeline.Heals {
		if h.PrayerOfMending {
			logged++
		}
	}
	n := float64(req.SimOptions.Iterations)
	fmt.Printf("Prayer of Mending procs per fight: sim %.1f (on raid members), log %.0f (all players); health restored per fight %.0f\n", procs/n, logged, gain/n)
}

// Chain Heal R2 on the most injured when it would reach at least k players missing at least missing health, else single.
func chainOrSingle(k int, missing float64, single int) string {
	return fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":10622},"target":{"type":"MostInjuredFriendlyTarget"}},"condition":{"cmp":{"op":"OpGe","lhs":{"injuredInChainRange":{"targetUnit":{"type":"MostInjuredFriendlyTarget"},"minMissing":%g}},"rhs":{"const":{"val":"%d"}}}}}},`, missing, k) + castOn(single)
}

// Chain Heal only when it would reach enough injured players, else a single-target heal, in the replay and the spread fight.
func TestChainOrSingle(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	type rotation struct {
		name string
		rot  *proto.APLRotation
	}
	rots := []rotation{
		{"CH R2 always (preset)", mostInjured(t, scratchRotation(t, "file:chain_heal"))},
		{"HW R8 always", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10395)))},
		{"LHW R6 always", mostInjured(t, scratchRotation(t, "file:chain_heal|"+castOn(10468)))},
	}
	for _, single := range []struct {
		name string
		id   int
	}{{"HW R8", 10395}, {"LHW R6", 10468}} {
		for _, k := range []int{2, 3} {
			for _, missing := range []float64{300, 800} {
				rots = append(rots, rotation{fmt.Sprintf("CH if >=%d missing %.0f, else %s", k, missing, single.name),
					mostInjured(t, scratchRotation(t, "file:chain_heal|"+chainOrSingle(k, missing, single.id)))})
			}
		}
	}
	fights := []struct {
		name string
		req  func(*proto.APLRotation) *proto.RaidSimRequest
	}{
		{"log replay (Chillhowl, 176 s)", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return replayFight(t, scratchRequest(t, build, rot, 0, 0, 1000), nil)
		}},
		{"spread fight, raid DPS 900, 300 s", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, 300, 0, 1000), map[string]float64{"Raid DPS": 900})
		}},
		{"spread fight, raid DPS 1500, 300 s", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, 300, 0, 1000), map[string]float64{"Raid DPS": 1500})
		}},
	}
	for _, fight := range fights {
		fmt.Printf("\n=== %s\n  %-38s %8s %9s %8s %8s\n", fight.name, "rotation", "eff HPS", "overheal", "CH tgts", "CH share")
		for _, r := range rots {
			res := healingFightRun(t, fight.req(r.rot))
			fmt.Printf("  %-38s %8.1f %8.1f%% %8.2f %7.0f%%\n", r.name, res.hps, 100*(1-res.hps/res.raw), res.chTargets, 100*res.chShare)
		}
	}
}

func effHeal(id int, rate string) string {
	field := map[string]string{"PerSecond": `"perSecond":true`, "PerMana": `"perMana":true`}[rate]
	return fmt.Sprintf(`{"spellEffectiveHeal":{"spellId":{"spellId":%d},"targetUnit":{"type":"MostInjuredFriendlyTarget"},%s}}`, id, field)
}

// Casts whichever of the heals lands the most effective healing at the rate, on the most injured; ties go to the first.
// A non-empty manaGate adds the condition to every line.
func bestHealFiller(ids []int, rate, manaGate string) string {
	var lines []string
	for i, id := range ids {
		var conds []string
		for j, other := range ids {
			if j > i {
				conds = append(conds, fmt.Sprintf(`{"cmp":{"op":"OpGe","lhs":%s,"rhs":%s}}`, effHeal(id, rate), effHeal(other, rate)))
			}
		}
		if manaGate != "" {
			conds = append(conds, manaGate)
		}
		cond := ""
		if len(conds) > 0 {
			cond = fmt.Sprintf(`,"condition":{"and":{"vals":[%s]}}`, strings.Join(conds, ","))
		}
		lines = append(lines, fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":%d},"target":{"type":"MostInjuredFriendlyTarget"}}%s}}`, id, cond))
	}
	return strings.Join(lines, ",")
}

// Picking the heal with the most effective healing, against always Chain Heal, in the replay and the spread fights.
func TestBestHeal(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	three := []int{10622, 10395, 10468}
	four := []int{10622, 10623, 10395, 10468}
	above40 := `{"cmp":{"op":"OpGt","lhs":{"currentManaPercent":{}},"rhs":{"const":{"val":"40%"}}}}`
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"CH R2 always (preset)", mostInjured(t, scratchRotation(t, "file:chain_heal"))},
		{"best per second (CH2/HW8/LHW6)", scratchRotation(t, "file:chain_heal|"+bestHealFiller(three, "PerSecond", ""))},
		{"best per mana (CH2/HW8/LHW6)", scratchRotation(t, "file:chain_heal|"+bestHealFiller(three, "PerMana", ""))},
		{"per second >40% mana, else per mana", scratchRotation(t, "file:chain_heal|"+bestHealFiller(three, "PerSecond", above40)+","+bestHealFiller(three, "PerMana", ""))},
		{"per second >40%, else per mana, +CH3", scratchRotation(t, "file:chain_heal|"+bestHealFiller(four, "PerSecond", above40)+","+bestHealFiller(three, "PerMana", ""))},
	}
	for i := 1; i < len(rots); i++ { // Riptide and the rest of the preset on the most injured too.
		rots[i].rot = mostInjured(t, rots[i].rot)
	}
	fights := []struct {
		name string
		req  func(*proto.APLRotation) *proto.RaidSimRequest
	}{
		{"log replay (Chillhowl, 176 s)", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return replayFight(t, scratchRequest(t, build, rot, 0, 0, 1000), nil)
		}},
		{"spread fight, raid DPS 900, 300 s", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, 300, 0, 1000), map[string]float64{"Raid DPS": 900})
		}},
		{"spread fight, raid DPS 1500, 300 s", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, 300, 0, 1000), map[string]float64{"Raid DPS": 1500})
		}},
		{"spread fight, raid DPS 900, 120 s", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, 120, 0, 1000), map[string]float64{"Raid DPS": 900})
		}},
	}
	for _, fight := range fights {
		fmt.Printf("\n=== %s\n  %-38s %8s %9s %8s %8s\n", fight.name, "rotation", "eff HPS", "overheal", "CH tgts", "CH share")
		for _, r := range rots {
			res := healingFightRun(t, fight.req(r.rot))
			fmt.Printf("  %-38s %8.1f %8.1f%% %8.2f %7.0f%%\n", r.name, res.hps, 100*(1-res.hps/res.raw), res.chTargets, 100*res.chShare)
		}
	}
}

// Chain Heal R2 on the most injured only when it would land at least threshold effective healing; else wait.
func waitFiller(threshold float64) string {
	return fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":10622},"target":{"type":"MostInjuredFriendlyTarget"}},"condition":{"cmp":{"op":"OpGe","lhs":%s,"rhs":{"const":{"val":"%g"}}}}}}`,
		`{"spellEffectiveHeal":{"spellId":{"spellId":10622},"targetUnit":{"type":"MostInjuredFriendlyTarget"}}}`, threshold)
}

// Waiting for enough to heal, against casting nonstop, across fight lengths and damage.
func TestWaitForDamage(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	type rotation struct {
		name string
		rot  *proto.APLRotation
	}
	rots := []rotation{{"CH R2 nonstop (preset)", mostInjured(t, scratchRotation(t, "file:chain_heal"))}}
	for _, threshold := range []float64{400, 800, 1200, 1600} {
		rots = append(rots, rotation{fmt.Sprintf("CH R2 only if it lands >= %.0f", threshold),
			mostInjured(t, scratchRotation(t, "file:chain_heal|"+waitFiller(threshold)))})
	}
	type fight struct {
		name string
		req  func(*proto.APLRotation) *proto.RaidSimRequest
	}
	spread := func(dps, d float64) fight {
		return fight{fmt.Sprintf("spread fight, raid DPS %.0f, %.0f s", dps, d), func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, d, 0, 1000), map[string]float64{"Raid DPS": dps})
		}}
	}
	fights := []fight{
		{"log replay (Chillhowl, 176 s)", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return replayFight(t, scratchRequest(t, build, rot, 0, 0, 1000), nil)
		}},
		spread(600, 300), spread(900, 300), spread(900, 600), spread(1500, 300),
	}
	for _, f := range fights {
		fmt.Printf("\n=== %s\n  %-34s %8s %9s %9s\n", f.name, "rotation", "eff HPS", "overheal", "CH/min")
		for _, r := range rots {
			res := healingFightRun(t, f.req(r.rot))
			fmt.Printf("  %-34s %8.1f %8.1f%% %9.1f\n", r.name, res.hps, 100*(1-res.hps/res.raw), res.chPerMin)
		}
	}
}

const shieldRefresh = `{"action":{"castSpell":{"spellId":{"spellId":408510}},"condition":{"cmp":{"op":"OpLt","lhs":{"auraNumStacks":{"auraId":{"spellId":408510}}},"rhs":{"const":{"val":"3"}}}}}}`

// Chain Heal R2 on the most injured if it lands >= high, or >= low while the five-second rule has more than 2 s
// left (casting then costs little regen); else let regen resume. Water Shield refreshed in the downtime.
func fsrFiller(high, low float64) string {
	eff := `{"spellEffectiveHeal":{"spellId":{"spellId":10622},"targetUnit":{"type":"MostInjuredFriendlyTarget"}}}`
	ch := `{"action":{"castFriendlySpell":{"spellId":{"spellId":10622},"target":{"type":"MostInjuredFriendlyTarget"}},"condition":%s}}`
	big := fmt.Sprintf(`{"cmp":{"op":"OpGe","lhs":%s,"rhs":{"const":{"val":"%g"}}}}`, eff, high)
	small := fmt.Sprintf(`{"and":{"vals":[{"cmp":{"op":"OpGe","lhs":%s,"rhs":{"const":{"val":"%g"}}}},{"cmp":{"op":"OpGt","lhs":{"fiveSecondRuleRemaining":{}},"rhs":{"const":{"val":"2s"}}}}]}}`, eff, low)
	return fmt.Sprintf(ch, big) + "," + fmt.Sprintf(ch, small) + "," + shieldRefresh
}

// Waiting with Water Shield refreshed in the downtime and the five-second rule let run out, against nonstop casting.
func TestDowntimeAndFiveSecondRule(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"nonstop (preset)", mostInjured(t, scratchRotation(t, "file:chain_heal"))},
		{"wait >=800", mostInjured(t, scratchRotation(t, "file:chain_heal|"+waitFiller(800)))},
		{"wait >=800 + shield refresh", mostInjured(t, scratchRotation(t, "file:chain_heal|"+waitFiller(800)+","+shieldRefresh))},
		{"5s rule: >=1200, >=400 in it", mostInjured(t, scratchRotation(t, "file:chain_heal|"+fsrFiller(1200, 400)))},
		{"5s rule: >=1600, >=600 in it", mostInjured(t, scratchRotation(t, "file:chain_heal|"+fsrFiller(1600, 600)))},
		{"5s rule: >=2000, >=800 in it", mostInjured(t, scratchRotation(t, "file:chain_heal|"+fsrFiller(2000, 800)))},
	}
	type fight struct {
		name string
		req  func(*proto.APLRotation) *proto.RaidSimRequest
	}
	spread := func(dps, d float64) fight {
		return fight{fmt.Sprintf("spread fight, raid DPS %.0f, %.0f s", dps, d), func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, d, 0, 1000), map[string]float64{"Raid DPS": dps})
		}}
	}
	fights := []fight{
		{"log replay (Chillhowl, 176 s)", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return replayFight(t, scratchRequest(t, build, rot, 0, 0, 1000), nil)
		}},
		spread(600, 300), spread(900, 300), spread(900, 600), spread(1500, 300),
	}
	for _, f := range fights {
		fmt.Printf("\n=== %s\n  %-30s %8s %9s %7s %8s %8s %8s\n", f.name, "rotation", "eff HPS", "overheal", "CH/min", "regen/5", "shield/5", "WS/min")
		for _, r := range rots {
			res := healingFightRun(t, f.req(r.rot))
			fmt.Printf("  %-30s %8.1f %8.1f%% %7.1f %8.1f %8.1f %8.2f\n", r.name, res.hps, 100*(1-res.hps/res.raw), res.chPerMin, res.regen5, res.shield5, res.shieldPerMin)
		}
	}
}

// The regen at stake: mana per 5 s inside and outside the five-second rule, with the fight's buffs.
func TestRegenRates(t *testing.T) {
	req := scratchRequest(t, "-2552000100002-3530003315013151", mostInjured(t, scratchRotation(t, "file:chain_heal")), 60, 0, 1)
	sim := core.NewSim(req, simsignals.CreateSignals())
	sim.Reset()
	u := &sim.Raid.Parties[0].Players[0].GetCharacter().Unit
	fmt.Printf("mana per 5 s: while casting %.1f, not casting %.1f (gap %.1f); max mana %.0f\n",
		5*u.ManaRegenPerSecondWhileCasting(), 5*u.ManaRegenPerSecondWhileNotCasting(), 5*(u.ManaRegenPerSecondWhileNotCasting()-u.ManaRegenPerSecondWhileCasting()), u.MaxMana())
}

// The five-second-rule filler with Riptide held too, outside the rule and unless a big Chain Heal is due.
func TestFiveSecondRuleRiptide(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	eff := `{"spellEffectiveHeal":{"spellId":{"spellId":10622},"targetUnit":{"type":"MostInjuredFriendlyTarget"}}}`
	gate := func(high float64) string {
		return fmt.Sprintf(`{"or":{"vals":[{"cmp":{"op":"OpGt","lhs":{"fiveSecondRuleRemaining":{}},"rhs":{"const":{"val":"0s"}}}},{"cmp":{"op":"OpGe","lhs":%s,"rhs":{"const":{"val":"%g"}}}}]}}`, eff, high)
	}
	// The preset with its Riptide sequence lines gated.
	gated := func(high, low float64) *proto.APLRotation {
		rot := mostInjured(t, scratchRotation(t, "file:chain_heal|"+fsrFiller(high, low)))
		for _, item := range rot.PriorityList {
			if item.Action.GetSequence() != nil || item.Action.GetResetSequence() != nil {
				cond := &proto.APLValue{}
				if err := protojson.Unmarshal([]byte(gate(high)), cond); err != nil {
					t.Fatal(err)
				}
				if item.Action.Condition != nil {
					cond = &proto.APLValue{Value: &proto.APLValue_And{And: &proto.APLValueAnd{Vals: []*proto.APLValue{item.Action.Condition, cond}}}}
				}
				item.Action.Condition = cond
			}
		}
		return rot
	}
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"nonstop (preset)", mostInjured(t, scratchRotation(t, "file:chain_heal"))},
		{"5s rule: >=2000, >=800 in it", mostInjured(t, scratchRotation(t, "file:chain_heal|"+fsrFiller(2000, 800)))},
		{"  + Riptide held too", gated(2000, 800)},
		{"5s rule: >=1600, >=600 + Riptide held", gated(1600, 600)},
		{"5s rule: >=1200, >=400 + Riptide held", gated(1200, 400)},
	}
	type fight struct {
		name string
		req  func(*proto.APLRotation) *proto.RaidSimRequest
	}
	spread := func(dps, d float64) fight {
		return fight{fmt.Sprintf("spread fight, raid DPS %.0f, %.0f s", dps, d), func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return healingFight(t, scratchRequest(t, build, rot, d, 0, 1000), map[string]float64{"Raid DPS": dps})
		}}
	}
	fights := []fight{
		{"log replay (Chillhowl, 176 s)", func(rot *proto.APLRotation) *proto.RaidSimRequest {
			return replayFight(t, scratchRequest(t, build, rot, 0, 0, 1000), nil)
		}},
		spread(600, 300), spread(900, 600),
	}
	for _, f := range fights {
		fmt.Printf("\n=== %s\n  %-38s %8s %9s %7s %8s %8s\n", f.name, "rotation", "eff HPS", "overheal", "CH/min", "regen/5", "shield/5")
		for _, r := range rots {
			res := healingFightRun(t, f.req(r.rot))
			fmt.Printf("  %-38s %8.1f %8.1f%% %7.1f %8.1f %8.1f\n", r.name, res.hps, 100*(1-res.hps/res.raw), res.chPerMin, res.regen5, res.shield5)
		}
	}
}

// The preset on the most injured, with each Riptide rank sent to its own target (nil: the most injured) and
// optionally a Chain Heal line ahead of the filler that starts on tank when it lands at least as much there.
func riptideTargets(t *testing.T, r3, r2 *proto.UnitReference, tank *proto.UnitReference) *proto.APLRotation {
	rot := mostInjured(t, scratchRotation(t, "file:chain_heal"))
	for i, item := range rot.PriorityList {
		if seq := item.Action.GetSequence(); seq != nil {
			for _, a := range seq.Actions {
				c := a.GetCastFriendlySpell()
				if c == nil {
					continue
				}
				if c.SpellId.GetSpellId() == 1239243 && r3 != nil {
					c.Target = r3
				}
				if c.SpellId.GetSpellId() == 1239242 && r2 != nil {
					c.Target = r2
				}
			}
		}
		if c := item.Action.GetCastFriendlySpell(); c != nil && c.SpellId.GetSpellId() == 10622 && tank != nil {
			eff := func(u string) string {
				return fmt.Sprintf(`{"spellEffectiveHeal":{"spellId":{"spellId":10622},"targetUnit":%s}}`, u)
			}
			tj, _ := protojson.Marshal(tank)
			line := fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":10622},"target":%s},"condition":{"cmp":{"op":"OpGe","lhs":%s,"rhs":%s}}}}`,
				tj, eff(string(tj)), eff(`{"type":"MostInjuredFriendlyTarget"}`))
			extra := &proto.APLListItem{}
			if err := protojson.Unmarshal([]byte(line), extra); err != nil {
				t.Fatal(err)
			}
			rot.PriorityList = append(rot.PriorityList[:i], append([]*proto.APLListItem{extra}, rot.PriorityList[i:]...)...)
			break
		}
	}
	return rot
}

// Riptide on the tanks against the most injured or a random raid member, in the log replay (Marklund = raid 6,
// Norline = raid 2), and Chain Heal starting on the Riptided tank when it pays as much as the most injured.
func TestRiptideTankVsDps(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	player := func(i int32) *proto.UnitReference {
		return &proto.UnitReference{Type: proto.UnitReference_Player, Index: i}
	}
	random := &proto.UnitReference{Type: proto.UnitReference_RandomFriendlyTarget}
	mt, ot := scratchTanks()
	_ = player
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"Riptide on most injured (preset)", riptideTargets(t, nil, nil, nil)},
		{"Riptide on main tank", riptideTargets(t, mt, mt, nil)},
		{"Riptide R3 main tank, R2 off tank", riptideTargets(t, mt, ot, nil)},
		{"Riptide on a random raid member", riptideTargets(t, random, random, nil)},
		{"main tank + CH from MT when it pays", riptideTargets(t, mt, mt, mt)},
		{"most injured + CH from MT when it pays", riptideTargets(t, nil, nil, mt)},
	}
	for _, scale := range []float64{100, 150} {
		fmt.Printf("\n=== log replay, damage %.0f%%\n  %-40s %8s %9s %8s\n", scale, "rotation", "eff HPS", "overheal", "CH tgts")
		for _, r := range rots {
			res := healingFightRun(t, replayFight(t, scratchRequest(t, build, r.rot, 0, 0, 1000), map[string]float64{"Damage scale %": scale}))
			fmt.Printf("  %-40s %8.1f %8.1f%% %8.2f\n", r.name, res.hps, 100*(1-res.hps/res.raw), res.chTargets)
		}
	}
}

// Riptide targets as the other healers' logged healing grows, so more of ours gets sniped.
func TestRiptideTargetsUnderSnipes(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	mt, ot := scratchTanks()
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"Riptide on most injured (preset)", riptideTargets(t, nil, nil, nil)},
		{"Riptide on main tank", riptideTargets(t, mt, mt, nil)},
		{"Riptide R3 main tank, R2 off tank", riptideTargets(t, mt, ot, nil)},
		{"most injured + CH from MT when it pays", riptideTargets(t, nil, nil, mt)},
	}
	for _, other := range []float64{0, 100, 150, 200} {
		fmt.Printf("\n=== log replay, other healers' healing %.0f%%\n  %-40s %8s %9s\n", other, "rotation", "eff HPS", "overheal")
		for _, r := range rots {
			res := healingFightRun(t, replayFight(t, scratchRequest(t, build, r.rot, 0, 0, 1000), map[string]float64{"Other healing scale %": other}))
			fmt.Printf("  %-40s %8.1f %8.1f%%\n", r.name, res.hps, 100*(1-res.hps/res.raw))
		}
	}
}

// The replay's main and off tank by raid index, from SCRATCH_TANKS ("main,off"); 6,2 fits the Chillhowl sample.
func scratchTanks() (*proto.UnitReference, *proto.UnitReference) {
	mt, ot := int32(6), int32(2)
	if v := os.Getenv("SCRATCH_TANKS"); v != "" {
		fmt.Sscanf(v, "%d,%d", &mt, &ot)
	}
	return &proto.UnitReference{Type: proto.UnitReference_Player, Index: mt}, &proto.UnitReference{Type: proto.UnitReference_Player, Index: ot}
}

// Stat weights on the log replay, for the preset and Riptide on both tanks, as logged and with more sniping.
func TestLogReplayStatWeights(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	mt, ot := scratchTanks()
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"Riptide most injured", riptideTargets(t, nil, nil, nil)},
		{"Riptide R3 MT, R2 OT", riptideTargets(t, mt, ot, nil)},
	}
	statList := []proto.Stat{proto.Stat_StatMP5, proto.Stat_StatSpirit, proto.Stat_StatIntellect,
		proto.Stat_StatHealingPower, proto.Stat_StatCritRating, proto.Stat_StatHasteRating}
	names := map[proto.Stat]string{proto.Stat_StatMP5: "MP5", proto.Stat_StatSpirit: "Spirit", proto.Stat_StatIntellect: "Int",
		proto.Stat_StatHealingPower: "HealP", proto.Stat_StatCritRating: "Crit", proto.Stat_StatHasteRating: "Haste"}
	for _, set := range []map[string]float64{{"Other healing scale %": 100}, {"Other healing scale %": 150}, {"Damage scale %": 150}} {
		fmt.Printf("\n=== %v\n", set)
		for _, r := range rots {
			req := replayFight(t, scratchRequest(t, build, r.rot, 0, 0, 10000), set)
			res := core.StatWeights(&proto.StatWeightsRequest{
				Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
				SimOptions:   &proto.SimOptions{Iterations: 10000, RandomSeed: 101},
				StatsToWeigh: statList, EpReferenceStat: proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
			})
			if res.Error != nil {
				t.Fatal(res.Error.Message)
			}
			ep := res.Hps.EpValues.Stats
			order := append([]proto.Stat(nil), statList...)
			sort.SliceStable(order, func(i, j int) bool { return ep[order[i]] > ep[order[j]] })
			prio := ""
			for i, s := range order {
				if i > 0 {
					prio += " > "
				}
				prio += names[s]
			}
			fmt.Printf("  %-22s HPS per HealP %.3f | MP5 %.2f Spirit %.2f Int %.2f HealP 1 Crit %.2f Haste %.2f | %s\n", r.name, res.Hps.Weights.Stats[proto.Stat_StatHealingPower],
				ep[proto.Stat_StatMP5], ep[proto.Stat_StatSpirit], ep[proto.Stat_StatIntellect], ep[proto.Stat_StatCritRating], ep[proto.Stat_StatHasteRating], prio)
		}
	}
}

// How often the sim's shaman dies in the log replay now that it takes its logged hits, by damage scale.
func TestReplayHealerDeaths(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	rot := riptideTargets(t, nil, nil, nil)
	for _, set := range []map[string]float64{
		{"Healer takes its hits": 0}, {"Damage scale %": 100}, {"Damage scale %": 125}, {"Damage scale %": 150}, {"Damage scale %": 175},
	} {
		req := replayFight(t, scratchRequest(t, build, rot, 0, 0, 2000), set)
		res := core.RunRaidSim(req)
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		p := res.RaidMetrics.Parties[0].Players[0]
		var hps float64
		r := healingFightRun(t, req)
		hps = r.hps
		fmt.Printf("  %-28v eff HPS %6.1f  chance of death %5.1f%%\n", set, hps, 100*p.ChanceOfDeath)
	}
}

func TestReplayHealerSheet(t *testing.T) {
	req := replayFight(t, scratchRequest(t, "-2552000100002-3530003315013151", riptideTargets(t, nil, nil, nil), 0, 0, 1), nil)
	sim := core.NewSim(req, simsignals.CreateSignals())
	sim.Reset()
	u := &sim.Raid.Parties[0].Players[0].GetCharacter().Unit
	s := u.GetStats()
	fmt.Printf("sim shaman: health %.0f stamina %.0f armor %.0f frost res %.0f arcane res %.0f shadow res %.0f\n",
		u.MaxHealth(), s[stats.Stamina], s[stats.Armor], s[stats.FrostResistance], s[stats.ArcaneResistance], s[stats.ShadowResistance])
}

// Chance of death on the replay with extra resistance of the school given by SCRATCH_SCHOOL, against the log's.
func TestReplayResistanceDeaths(t *testing.T) {
	school := map[string]proto.Stat{"frost": proto.Stat_StatFrostResistance, "arcane": proto.Stat_StatArcaneResistance}[os.Getenv("SCRATCH_SCHOOL")]
	for _, extra := range []float64{0, 20, 40, 60, 80, 100} {
		req := replayFight(t, scratchRequest(t, "-2552000100002-3530003315013151", riptideTargets(t, nil, nil, nil), 0, 0, 2000), nil)
		bonus := make([]float64, len(proto.Stat_name))
		bonus[school] = extra
		req.Raid.Parties[0].Players[0].BonusStats = &proto.UnitStats{Stats: bonus}
		res := core.RunRaidSim(req)
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		p := res.RaidMetrics.Parties[0].Players[0]
		var taken, raw float64
		for _, tgt := range res.EncounterMetrics.Targets {
			for _, a := range tgt.Actions {
				for _, tg := range a.Targets {
					taken += tg.Damage
				}
			}
		}
		_ = raw
		fmt.Printf("  +%3.0f resistance: chance of death %5.1f%%  eff HPS %6.1f  damage taken by the shaman per run %6.0f\n", extra, 100*p.ChanceOfDeath, p.Hps.Avg, taken/float64(req.SimOptions.Iterations))
	}
}

// One logged run of the replay: when the shaman dies, its health and casts before it.
func TestReplayDeathLog(t *testing.T) {
	for seed := int64(1); seed < 30; seed++ {
		req := replayFight(t, scratchRequest(t, "-2552000100002-3530003315013151", riptideTargets(t, nil, nil, nil), 0, 0, 1), nil)
		req.SimOptions.Debug = true
		req.SimOptions.RandomSeed = seed
		res := core.RunRaidSim(req)
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		if !strings.Contains(res.Logs, "Dead") {
			continue
		}
		lines := strings.Split(res.Logs, "\n")
		for i, l := range lines {
			if strings.Contains(l, "Dead") {
				for _, m := range lines[max(0, i-400) : i+1] {
					if strings.Contains(m, "Dead") || strings.Contains(m, "Tag: 31149") && strings.Contains(m, "AfterOutcome") ||
						strings.Contains(m, "[ (#1)]") && (strings.Contains(m, "ealth") || strings.Contains(m, "Casting") || strings.Contains(m, "Completed cast")) {
						fmt.Println(m)
					}
				}
				return
			}
		}
	}
}

// Stat weights on the replay with the shaman taking its hits: Stamina, armor and the fight's resistances beside the
// healing stats. SCRATCH_EXTRA_RES adds that much resistance of every school first, to match the log's resists.
func TestReplaySurvivalStatWeights(t *testing.T) {
	build := "-2552000100002-3530003315013151"
	statList := []proto.Stat{proto.Stat_StatMP5, proto.Stat_StatSpirit, proto.Stat_StatIntellect, proto.Stat_StatHealingPower,
		proto.Stat_StatCritRating, proto.Stat_StatStamina, proto.Stat_StatArmor,
		proto.Stat_StatFrostResistance, proto.Stat_StatArcaneResistance, proto.Stat_StatShadowResistance}
	names := map[proto.Stat]string{proto.Stat_StatMP5: "MP5", proto.Stat_StatSpirit: "Spirit", proto.Stat_StatIntellect: "Int",
		proto.Stat_StatHealingPower: "HealP", proto.Stat_StatCritRating: "Crit", proto.Stat_StatStamina: "Stam", proto.Stat_StatArmor: "Armor",
		proto.Stat_StatFrostResistance: "FrostR", proto.Stat_StatArcaneResistance: "ArcR", proto.Stat_StatShadowResistance: "ShadR"}
	var extra float64
	fmt.Sscanf(os.Getenv("SCRATCH_EXTRA_RES"), "%g", &extra)
	for _, scale := range []float64{100, 125} {
		req := replayFight(t, scratchRequest(t, build, riptideTargets(t, nil, nil, nil), 0, 0, 5000), map[string]float64{"Damage scale %": scale})
		bonus := make([]float64, len(proto.Stat_name))
		for _, s := range []proto.Stat{proto.Stat_StatFrostResistance, proto.Stat_StatArcaneResistance, proto.Stat_StatShadowResistance} {
			bonus[s] = extra
		}
		req.Raid.Parties[0].Players[0].BonusStats = &proto.UnitStats{Stats: bonus}
		base := core.RunRaidSim(req)
		res := core.StatWeights(&proto.StatWeightsRequest{
			Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
			SimOptions:   &proto.SimOptions{Iterations: 5000, RandomSeed: 101},
			StatsToWeigh: statList, EpReferenceStat: proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
		})
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		ep := res.Hps.EpValues.Stats
		line := ""
		for _, s := range statList {
			line += fmt.Sprintf(" %s %.2f", names[s], ep[s])
		}
		fmt.Printf("  damage %3.0f%%, +%.0f res: chance of death %4.1f%%, eff HPS %.0f |%s\n", scale, extra,
			100*base.RaidMetrics.Parties[0].Players[0].ChanceOfDeath, base.RaidMetrics.Parties[0].Players[0].Hps.Avg, line)
	}
}

// Stat weights over every timeline matching SCRATCH_TIMELINES (a glob), the shaman taking its hits: each fight's,
// then all of them together, each weighted by its length, which is the healing a point adds over all of them.
func TestReplayStatWeightsAllFights(t *testing.T) {
	paths, _ := filepath.Glob(os.Getenv("SCRATCH_TIMELINES"))
	if len(paths) == 0 {
		t.Fatal("set SCRATCH_TIMELINES to a glob of wcl_timeline exports")
	}
	sort.Strings(paths)
	build := "-2552000100002-3530003315013151"
	iters := int32(3000)
	if v := os.Getenv("SCRATCH_ITERS"); v != "" {
		fmt.Sscanf(v, "%d", &iters)
	}
	statList := []proto.Stat{proto.Stat_StatMP5, proto.Stat_StatSpirit, proto.Stat_StatIntellect, proto.Stat_StatHealingPower,
		proto.Stat_StatCritRating, proto.Stat_StatHasteRating, proto.Stat_StatStamina, proto.Stat_StatArmor,
		proto.Stat_StatFireResistance, proto.Stat_StatFrostResistance, proto.Stat_StatNatureResistance,
		proto.Stat_StatShadowResistance, proto.Stat_StatArcaneResistance}
	// SCRATCH_NO_HEALER_HITS: the shaman takes no damage, so only the healing stats are weighed.
	var set map[string]float64
	if os.Getenv("SCRATCH_NO_HEALER_HITS") != "" {
		set = map[string]float64{"Healer takes its hits": 0}
		statList = statList[:6]
	}
	names := map[proto.Stat]string{proto.Stat_StatMP5: "MP5", proto.Stat_StatSpirit: "Spirit", proto.Stat_StatIntellect: "Int",
		proto.Stat_StatHealingPower: "HealP", proto.Stat_StatCritRating: "Crit", proto.Stat_StatHasteRating: "Haste",
		proto.Stat_StatStamina: "Stam", proto.Stat_StatArmor: "Armor", proto.Stat_StatFireResistance: "FireR",
		proto.Stat_StatFrostResistance: "FrostR", proto.Stat_StatNatureResistance: "NatR",
		proto.Stat_StatShadowResistance: "ShadR", proto.Stat_StatArcaneResistance: "ArcR"}
	header := fmt.Sprintf("  %-34s %5s %6s %6s", "fight", "secs", "death", "HPS")
	for _, s := range statList {
		header += fmt.Sprintf(" %6s", names[s])
	}
	fmt.Println(header)
	sum := map[proto.Stat]float64{}
	var total float64
	// SCRATCH_PARALLEL fights at once (default 2): one fight's stat weights keep only about 7 threads busy.
	// Lines print as fights finish; the totals do not depend on the order.
	parallel := 2
	if v := os.Getenv("SCRATCH_PARALLEL"); v != "" {
		fmt.Sscanf(v, "%d", &parallel)
	}
	reqs := make([]*proto.RaidSimRequest, len(paths))
	for i, path := range paths {
		reqs[i] = replayFightFile(t, scratchRequest(t, build, selfSave(t, 10622, "50%"), 0, 0, iters), set, path)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failure string
	slots := make(chan struct{}, max(1, parallel))
	for i, path := range paths {
		req := reqs[i]
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			base := core.RunRaidSim(req)
			if base.Error != nil {
				mu.Lock()
				failure = base.Error.Message
				mu.Unlock()
				return
			}
			// A fight the shaman nearly always dies in has weights of noise: listed, left out of the total.
			if death := base.RaidMetrics.Parties[0].Players[0].ChanceOfDeath; death > 0.9 {
				mu.Lock()
				fmt.Printf("  %-34s left out: chance of death %.0f%%\n", filepath.Base(path), 100*death)
				mu.Unlock()
				return
			}
			res := core.StatWeights(&proto.StatWeightsRequest{
				Player: req.Raid.Parties[0].Players[0], Raid: req.Raid, RaidBuffs: req.Raid.Buffs, Encounter: req.Encounter,
				SimOptions:   &proto.SimOptions{Iterations: iters, RandomSeed: 101},
				StatsToWeigh: statList, EpReferenceStat: proto.Stat_StatHealingPower, HpsReferenceStat: proto.Stat_StatHealingPower,
			})
			mu.Lock()
			defer mu.Unlock()
			if res.Error != nil {
				failure = res.Error.Message
				return
			}
			d := req.Encounter.Duration
			total += d
			p := base.RaidMetrics.Parties[0].Players[0]
			line := fmt.Sprintf("  %-34s %5.0f %5.1f%% %6.0f", filepath.Base(path)+" "+req.Encounter.Targets[0].HealingTimeline.Name, d, 100*p.ChanceOfDeath, p.Hps.Avg)
			for _, s := range statList {
				sum[s] += d * res.Hps.Weights.Stats[s]
				line += fmt.Sprintf(" %6.2f", res.Hps.EpValues.Stats[s])
			}
			fmt.Println(line)
		}()
	}
	wg.Wait()
	if failure != "" {
		t.Fatal(failure)
	}
	line := fmt.Sprintf("  %-34s %5.0f %6s %6s", "ALL, by length", total, "", "")
	ep := map[proto.Stat]float64{}
	for _, s := range statList {
		ep[s] = sum[s] / sum[proto.Stat_StatHealingPower]
		line += fmt.Sprintf(" %6.2f", ep[s])
	}
	fmt.Println(line)

	// The Pawn scale: crit per 1% (14 rating), as Forever items state it. Haste and Stamina are set by hand
	// (PAWN_HASTE per 1%, PAWN_STAMINA), since the replays' haste is noise from the logged damage timing.
	haste, stamina := "5", "0.5"
	if v := os.Getenv("PAWN_HASTE"); v != "" {
		haste = v
	}
	if v := os.Getenv("PAWN_STAMINA"); v != "" {
		stamina = v
	}
	round := func(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }
	fmt.Printf("  PAWN ( Pawn: v1: \"Resto Shaman (sim, raid)\": Class=Shaman, Spec=3, Healing=1, SpellPower=1, Mp5=%s, Intellect=%s, Spirit=%s, SpellCritRating=%s, SpellHasteRating=%s, HasteRating=%s, Stamina=%s )\n",
		round(ep[proto.Stat_StatMP5]), round(ep[proto.Stat_StatIntellect]), round(ep[proto.Stat_StatSpirit]),
		round(ep[proto.Stat_StatCritRating]*core.CritRatingPerCritPercent), haste, haste, stamina)
}

// The preset with a line ahead of everything: spell on self below pct health.
func selfSave(t *testing.T, spell int32, pct string) *proto.APLRotation {
	rot := riptideTargets(t, nil, nil, nil)
	line := fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":%d},"target":{"type":"Self"}},"condition":{"cmp":{"op":"OpLt","lhs":{"currentHealthPercent":{"sourceUnit":{"type":"Self"}}},"rhs":{"const":{"val":"%s"}}}}}}`, spell, pct)
	item := &proto.APLListItem{}
	if err := protojson.Unmarshal([]byte(line), item); err != nil {
		t.Fatal(err)
	}
	rot.PriorityList = append([]*proto.APLListItem{item}, rot.PriorityList...)
	return rot
}

// Self-preservation rules across every timeline matching SCRATCH_TIMELINES: chance of death and effective HPS.
func TestSelfPreservation(t *testing.T) {
	paths, _ := filepath.Glob(os.Getenv("SCRATCH_TIMELINES"))
	sort.Strings(paths)
	rots := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"none (most injured only)", riptideTargets(t, nil, nil, nil)},
		{"CH on self <50%", selfSave(t, 10622, "50%")},
		{"LHW on self <40%", selfSave(t, 10468, "40%")},
		{"LHW on self <50%", selfSave(t, 10468, "50%")},
		{"HW R8 on self <50%", selfSave(t, 10396, "50%")},
	}
	fmt.Printf("  %-36s", "fight")
	for _, r := range rots {
		fmt.Printf(" | %-24s", r.name)
	}
	fmt.Println()
	for _, path := range paths {
		var name string
		line := ""
		for _, r := range rots {
			req := replayFightFile(t, scratchRequest(t, "-2552000100002-3530003315013151", r.rot, 0, 0, 1000), nil, path)
			name = req.Encounter.Targets[0].HealingTimeline.Name
			res := core.RunRaidSim(req)
			if res.Error != nil {
				t.Fatal(res.Error.Message)
			}
			p := res.RaidMetrics.Parties[0].Players[0]
			line += fmt.Sprintf(" | death %5.1f%% HPS %5.0f   ", 100*p.ChanceOfDeath, p.Hps.Avg)
		}
		fmt.Printf("  %-36s%s\n", filepath.Base(path)[:18]+" "+name, line)
	}
}

// When the shaman dies in the replay at SCRATCH_TIMELINE, over a few seeds, with the CH-on-self-below-50% rule.
func TestReplayDeathTimes(t *testing.T) {
	var times []string
	for seed := int64(1); seed <= 20; seed++ {
		req := replayFight(t, scratchRequest(t, "-2552000100002-3530003315013151", selfSave(t, 10622, "50%"), 0, 0, 1), nil)
		req.SimOptions.Debug = true
		req.SimOptions.RandomSeed = seed
		res := core.RunRaidSim(req)
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		at := "lived"
		for _, l := range strings.Split(res.Logs, "\n") {
			if strings.HasSuffix(l, "Dead") {
				at = strings.SplitN(strings.TrimPrefix(l, "["), "]", 2)[0]
			}
		}
		times = append(times, at)
	}
	fmt.Println("  deaths at:", strings.Join(times, " "))
}

// Effective HPS of each gear in SCRATCH_GEARS (comma-separated <dir>/<name> of .gear.json or .gear.siml files) on
// every timeline matching SCRATCH_TIMELINES, and over all of them by length. The shaman takes no damage unless
// SCRATCH_WITH_DAMAGE is set.
func TestReplayGearCompare(t *testing.T) {
	paths, _ := filepath.Glob(os.Getenv("SCRATCH_TIMELINES"))
	sort.Strings(paths)
	gears := strings.Split(os.Getenv("SCRATCH_GEARS"), ",")
	if len(paths) == 0 || gears[0] == "" {
		t.Fatal("set SCRATCH_TIMELINES and SCRATCH_GEARS")
	}
	iters := int32(1000)
	if v := os.Getenv("SCRATCH_ITERS"); v != "" {
		fmt.Sscanf(v, "%d", &iters)
	}
	var set map[string]float64
	if os.Getenv("SCRATCH_WITH_DAMAGE") == "" {
		set = map[string]float64{"Healer takes its hits": 0}
	}
	header := fmt.Sprintf("  %-44s %5s", "fight", "secs")
	for _, g := range gears {
		header += fmt.Sprintf(" %22s", filepath.Base(g))
	}
	fmt.Println(header)
	totals := make([]float64, len(gears))
	deaths := make([]float64, len(gears))
	var total float64
	for _, path := range paths {
		var line string
		var d float64
		for i, g := range gears {
			os.Setenv("SCRATCH_GEAR", g)
			req := replayFightFile(t, scratchRequest(t, "-2552000100002-3530003315013151", selfSave(t, 10622, "50%"), 0, 0, iters), set, path)
			d = req.Encounter.Duration
			if i == 0 {
				line = fmt.Sprintf("  %-44s %5.0f", filepath.Base(path)+" "+req.Encounter.Targets[0].HealingTimeline.Name, d)
			}
			res := core.RunRaidSim(req)
			if res.Error != nil {
				t.Fatal(res.Error.Message)
			}
			p := res.RaidMetrics.Parties[0].Players[0]
			totals[i] += d * p.Hps.Avg
			deaths[i] += d * p.ChanceOfDeath
			line += fmt.Sprintf(" %10.1f HPS %5.1f%%☠", p.Hps.Avg, 100*p.ChanceOfDeath)
		}
		total += d
		fmt.Println(line)
	}
	os.Unsetenv("SCRATCH_GEAR")
	line := fmt.Sprintf("  %-44s %5.0f", "ALL, by length", total)
	for i := range gears {
		line += fmt.Sprintf(" %10.1f HPS %5.1f%%☠", totals[i]/total, 100*deaths[i]/total)
	}
	fmt.Println(line)
	for i := 1; i < len(gears); i++ {
		fmt.Printf("  %s vs %s: %+.1f HPS (%+.2f%%)\n", filepath.Base(gears[i]), filepath.Base(gears[0]), (totals[i]-totals[0])/total, 100*(totals[i]/totals[0]-1))
	}
}

// Which resto talent to leave at 3/5 on the logged fights: Improved Healing Wave, Tidal Focus or Tidal Mastery.
// SCRATCH_TIMELINES, SCRATCH_GEAR, SCRATCH_ITERS (default 2000), SCRATCH_WITH_DAMAGE as in TestReplayGearCompare.
func TestReplayTalentCompare(t *testing.T) {
	paths, _ := filepath.Glob(os.Getenv("SCRATCH_TIMELINES"))
	if len(paths) == 0 {
		t.Fatal("set SCRATCH_TIMELINES")
	}
	sort.Strings(paths)
	builds := []struct{ name, talents string }{
		{"IHW 3/5", "-2552000100002-3530003315013151"},
		{"Tidal Focus 3/5", "-2552000100002-5330003315013151"},
		{"Tidal Mastery 3/5", "-2552000100002-5530003313013151"},
	}
	iters := int32(2000)
	if v := os.Getenv("SCRATCH_ITERS"); v != "" {
		fmt.Sscanf(v, "%d", &iters)
	}
	var set map[string]float64
	if os.Getenv("SCRATCH_WITH_DAMAGE") == "" {
		set = map[string]float64{"Healer takes its hits": 0}
	}
	header := fmt.Sprintf("  %-44s %5s", "fight", "secs")
	for _, b := range builds {
		header += fmt.Sprintf(" %18s", b.name)
	}
	fmt.Println(header + "   (HPS, % against the first)")
	totals := make([]float64, len(builds))
	mana := make([]map[string]float64, len(builds)) // per 5 s times seconds, summed over the fights
	for i := range mana {
		mana[i] = map[string]float64{}
	}
	var total float64
	for _, path := range paths {
		hps := make([]float64, len(builds))
		var d float64
		var name string
		for i, b := range builds {
			req := replayFightFile(t, scratchRequest(t, b.talents, selfSave(t, 10622, "50%"), 0, 0, iters), set, path)
			d, name = req.Encounter.Duration, req.Encounter.Targets[0].HealingTimeline.Name
			res := scratchRun(t, req)
			hps[i] = res.hps
			totals[i] += d * hps[i]
			for k, v := range res.mana {
				mana[i][k] += d * v
			}
		}
		total += d
		fmt.Printf("  %-44s %5.0f", filepath.Base(path)+" "+name, d)
		for i := range builds {
			fmt.Printf(" %8.1f %+6.2f%%", hps[i], 100*(hps[i]/hps[0]-1))
		}
		fmt.Println()
	}
	fmt.Printf("  %-44s %5.0f", "ALL, by length", total)
	for i := range builds {
		fmt.Printf(" %8.1f %+6.2f%%", totals[i]/total, 100*(totals[i]/totals[0]-1))
	}
	fmt.Println()

	// Mana per 5 s over all the fights, by length; and the sources in detail.
	fmt.Printf("\n  mana per 5 s %26s", "")
	for _, b := range builds {
		fmt.Printf(" %18s", b.name)
	}
	fmt.Println()
	keys := map[string]bool{}
	for i := range builds {
		for k := range mana[i] {
			keys[k] = true
		}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Slice(sorted, func(a, b int) bool {
		sa, sb := strings.HasPrefix(sorted[a], "src:"), strings.HasPrefix(sorted[b], "src:")
		if sa != sb {
			return !sa
		}
		return math.Abs(mana[0][sorted[a]]) > math.Abs(mana[0][sorted[b]])
	})
	for _, k := range sorted {
		if math.Abs(mana[0][k]/total) < 0.05 && math.Abs(mana[len(builds)-1][k]/total) < 0.05 {
			continue
		}
		fmt.Printf("  %-39s", strings.TrimPrefix(k, "src:"))
		for i := range builds {
			fmt.Printf(" %18.1f", mana[i][k]/total)
		}
		fmt.Println()
	}
}

// What each consumable is worth on the logged fights: the user's set with one taken out, or one swapped for
// another or added, as total healing over all the fights and as the healing power that gives the same healing.
// The set: Flask of Distilled Wisdom, Major Mana Potion, Demonic Rune, Elixir of Sages, Greater Mageblood Elixir,
// Sage's Tea, Kreeg's Stout Beatdown and Lesser Mana Oil (Brilliant Mana Oil is not out on Forever yet).
// Elixirs of one group (Sages, Owl, Grizzly) do not stack: the sim keeps the first; Prayer of Spirit replaces
// Sages' Spirit but not Kreeg's. SCRATCH_TIMELINES, SCRATCH_GEAR, SCRATCH_ITERS (default 1000), SCRATCH_PARALLEL.
func TestReplayConsumables(t *testing.T) {
	paths, _ := filepath.Glob(os.Getenv("SCRATCH_TIMELINES"))
	if len(paths) == 0 {
		t.Fatal("set SCRATCH_TIMELINES")
	}
	sort.Strings(paths)
	iters := int32(1000)
	if v := os.Getenv("SCRATCH_ITERS"); v != "" {
		fmt.Sscanf(v, "%d", &iters)
	}
	parallel := runtime.NumCPU()
	if v := os.Getenv("SCRATCH_PARALLEL"); v != "" {
		fmt.Sscanf(v, "%d", &parallel)
	}
	const (
		sages, mageblood, cleric, owl              = 250338, 250341, 250333, 250337
		sagesTea, sunnyTea, batHachee, kreegs, oil = 249870, 249869, 250067, 18284, 20747
	)
	full := func() *proto.ConsumesSpec {
		return &proto.ConsumesSpec{FlaskId: 13511, ResourcePotId: 13444, ConjuredId: 12662,
			ElixirIds: []int32{sages, mageblood}, FoodId: sagesTea, ExtraIds: []int32{kreegs}, MhImbueId: oil}
	}
	swapElixir := func(from, to int32) func(*proto.ConsumesSpec) {
		return func(c *proto.ConsumesSpec) {
			var keep []int32
			for _, e := range c.ElixirIds {
				if e == from {
					e = to
				}
				if e != 0 {
					keep = append(keep, e)
				}
			}
			c.ElixirIds = keep
		}
	}
	type variant struct {
		name   string
		change func(*proto.ConsumesSpec)
		heal   float64
	}
	variants := []variant{
		{"your set", nil, 0},
		{"+50 healing power (to compare)", nil, 50},
		{"nothing at all", func(c *proto.ConsumesSpec) { *c = proto.ConsumesSpec{} }, 0},
		{"without Flask of Distilled Wisdom", func(c *proto.ConsumesSpec) { c.FlaskId = 0 }, 0},
		{"without Major Mana Potion", func(c *proto.ConsumesSpec) { c.ResourcePotId = 0 }, 0},
		{"without Demonic Rune", func(c *proto.ConsumesSpec) { c.ConjuredId = 0 }, 0},
		{"without Lesser Mana Oil", func(c *proto.ConsumesSpec) { c.MhImbueId = 0 }, 0},
		{"without Elixir of Sages", swapElixir(sages, 0), 0},
		{"without Greater Mageblood Elixir", swapElixir(mageblood, 0), 0},
		{"without Sage's Tea (food)", func(c *proto.ConsumesSpec) { c.FoodId = 0 }, 0},
		{"without Kreeg's Stout Beatdown", func(c *proto.ConsumesSpec) { c.ExtraIds = nil }, 0},
		{"with Greater Cleric's Elixir too", func(c *proto.ConsumesSpec) { c.ElixirIds = append(c.ElixirIds, cleric) }, 0},
		{"Elixir of the Owl for Sages", swapElixir(sages, owl), 0},
		{"Sunny Tea for Sage's Tea", func(c *proto.ConsumesSpec) { c.FoodId = sunnyTea }, 0},
		{"Bat Hachee for Sage's Tea", func(c *proto.ConsumesSpec) { c.FoodId = batHachee }, 0},
		{"Superior Mana Potion for Major", func(c *proto.ConsumesSpec) { c.ResourcePotId = 13443 }, 0},
		// A shadow priest's Dark Inspiration (5/5: +15% Spirit, up nearly all the time from Mind Flay) on the
		// user's 232 raid Spirit, as flat Spirit.
		{"in a shadow priest's group (+35 Spirit)", nil, 0},
	}
	// SCRATCH_VARIANTS: only the variants whose name starts with one of these (comma separated), besides the
	// first two, which the others are measured against.
	if only := os.Getenv("SCRATCH_VARIANTS"); only != "" {
		kept := variants[:2]
		for _, v := range variants[2:] {
			for _, prefix := range strings.Split(only, ",") {
				if strings.HasPrefix(v.name, prefix) {
					kept = append(kept, v)
					break
				}
			}
		}
		variants = kept
	}
	set := map[string]float64{"Healer takes its hits": 0}
	hps := make([]float64, len(variants))
	var total float64
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failure string
	slots := make(chan struct{}, max(1, parallel))
	for _, path := range paths {
		for i, v := range variants {
			req := replayFightFile(t, scratchRequest(t, "-2552000100002-3530003315013151", selfSave(t, 10622, "50%"), 0, 0, iters), set, path)
			player := req.Raid.Parties[0].Players[0]
			c := full()
			if v.change != nil {
				v.change(c)
			}
			player.Consumables = c
			player.BonusStats.Stats[proto.Stat_StatHealingPower] += v.heal
			if strings.HasPrefix(v.name, "in a shadow priest's group") {
				player.BonusStats.Stats[proto.Stat_StatSpirit] += 35
			}
			if i == 0 {
				total += req.Encounter.Duration
			}
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-slots; wg.Done() }()
				res := core.RunRaidSim(req)
				mu.Lock()
				defer mu.Unlock()
				if res.Error != nil {
					failure = res.Error.Message
					return
				}
				hps[i] += req.Encounter.Duration * res.RaidMetrics.Parties[0].Players[0].Hps.Avg
			}()
		}
	}
	wg.Wait()
	if failure != "" {
		t.Fatal(failure)
	}
	perHeal := (hps[1] - hps[0]) / total / 50
	fmt.Printf("  %d fights, %.0f s; 1 healing power = %.3f HPS\n", len(paths), total, perHeal)
	// hps[i] is the healing summed over the fights: HPS times each fight's length.
	fmt.Printf("  %-36s %14s %9s %13s %18s\n", "", "total healing", "change", "difference", "as healing power")
	for i, v := range variants {
		fmt.Printf("  %-36s %14.0f %+8.2f%% %+13.0f %18.0f\n", v.name, hps[i], 100*(hps[i]/hps[0]-1), hps[i]-hps[0], (hps[i]-hps[0])/total/perHeal)
	}
}

// The other healers' specs, for replays that simulate them. restoration_test.go registers the shaman.
func init() {
	healer.RegisterHealerPriest()
	holy.RegisterHolyPaladin()
}

// The sim player for another logged healer: their class's healer build with its preset talents, their logged gear
// (items and enchants the sim does not know left out) and a rotation that heals the most injured. A Resto Shaman
// plays like the healer the test runs (talents and rotation of self). Nil for a healer the sim cannot play.
func replayHealerPlayer(t *testing.T, h *proto.HealingTimeline_Healer, self *proto.Player) *proto.Player {
	var player *proto.Player
	switch {
	case h.Class == "Shaman" && h.Spec == "Restoration":
		player = googleProto.Clone(self).(*proto.Player)
	case h.Class == "Priest" && (h.Spec == "Holy" || h.Spec == "Discipline"):
		build, talents := "holy_testing", "00500502103-33505003030121531"
		if h.Spec == "Discipline" {
			build, talents = "disc_testing", "005005031330011531-335020030301"
		}
		player = buildPlayer(t, "../../../ui/specs/priest/healer/builds/"+build+".build.json")
		player.TalentsString = talents
	case h.Class == "Paladin" && h.Spec == "Holy":
		player = buildPlayer(t, "../../../ui/specs/paladin/holy/builds/holy_testing.build.json")
		player.TalentsString = "55320015022101251-503020005001"
	default:
		return nil
	}
	player.Name = fmt.Sprintf("%s %s %d", h.Spec, h.Class, h.Player)
	player.Equipment = loggedGear(h)
	if player.BonusStats == nil {
		player.BonusStats = &proto.UnitStats{Stats: make([]float64, len(proto.Stat_name))}
	}
	if h.Class != "Shaman" {
		b, err := protojson.Marshal(player.Rotation)
		if err != nil {
			t.Fatal(err)
		}
		text := raid1Target.ReplaceAllString(string(b), `"target":{"type":"MostInjuredFriendlyTarget"}`)
		text = randomFriendly.ReplaceAllString(text, `"target":{"type":"MostInjuredFriendlyTarget"}`)
		player.Rotation = &proto.APLRotation{}
		if err := protojson.Unmarshal([]byte(text), player.Rotation); err != nil {
			t.Fatal(err)
		}
	}
	return player
}

var randomFriendly = regexp.MustCompile(`"target":\s*\{\s*"type":\s*"RandomFriendlyTarget"\s*\}`)

// The "player" of a UI build file.
func buildPlayer(t *testing.T, path string) *proto.Player {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var build struct {
		Player json.RawMessage `json:"player"`
	}
	if err := json.Unmarshal(data, &build); err != nil {
		t.Fatal(err)
	}
	player := &proto.Player{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(build.Player, player); err != nil {
		t.Fatal(err)
	}
	return player
}

// A logged healer's gear in the sim's slot order. The log's slots run head, neck, shoulder, shirt, chest, waist,
// legs, feet, wrist, hands, finger, finger, trinket, trinket, back, main hand, off hand, ranged, tabard.
func loggedGear(h *proto.HealingTimeline_Healer) *proto.EquipmentSpec {
	order := []int{0, 1, 2, 14, 4, 8, 9, 5, 6, 7, 10, 11, 12, 13, 15, 16, 17}
	gear := &proto.EquipmentSpec{}
	for _, slot := range order {
		item := &proto.ItemSpec{}
		if slot < len(h.Items) && h.Items[slot] != 0 && core.GetItemByID(h.Items[slot]) != nil {
			item.Id = h.Items[slot]
			if slot < len(h.Enchants) && h.Enchants[slot] != 0 && core.GetEnchantByEffectID(h.Enchants[slot]) != nil {
				item.Enchant = h.Enchants[slot]
			}
		}
		gear.Items = append(gear.Items, item)
	}
	return gear
}

// One logged fight with the other healers simulated, then with only the healer: each simulated player's HPS,
// overheal and chance of death, and the logged healing the replay still plays. SCRATCH_TIMELINE, SCRATCH_GEAR.
func TestReplayHealers(t *testing.T) {
	iters := int32(300)
	if v := os.Getenv("SCRATCH_ITERS"); v != "" {
		fmt.Sscanf(v, "%d", &iters)
	}
	for _, mode := range []struct {
		name, solo string
		move       float64
	}{{"healers simulated, moving as logged", "", 1}, {"healers simulated, standing still", "", 0}, {"only you simulated, moving as logged", "1", 1}} {
		os.Setenv("SCRATCH_SOLO_HEALER", mode.solo)
		req := replayFight(t, scratchRequest(t, "-2552000100002-3530003315013151", selfSave(t, 10622, "50%"), 0, 0, iters), map[string]float64{"Healers move as logged": mode.move})
		res := core.RunRaidSim(req)
		if res.Error != nil {
			t.Fatal(res.Error.Message)
		}
		fmt.Printf("  %s (%.0f s, %d other healers simulated)\n", mode.name, req.Encounter.Duration, len(req.Encounter.Targets[0].HealingTimeline.Healers))
		for pi, party := range res.RaidMetrics.Parties {
			for si, p := range party.Players {
				cfg := req.Raid.Parties[pi]
				if si >= len(cfg.Players) || cfg.Players[si].Class == proto.Class_ClassUnknown || p.Hps == nil || p.Hps.Avg == 0 && p.ChanceOfDeath == 0 {
					continue
				}
				name := cfg.Players[si].Name
				if pi == 0 && si == 0 {
					name = "you (resto shaman)"
				}
				fmt.Printf("    %-28s %7.1f HPS %5.1f%% dead\n", name, p.Hps.Avg, 100*p.ChanceOfDeath)
			}
		}
	}
	os.Unsetenv("SCRATCH_SOLO_HEALER")
}

func manaAbove(pct int) string {
	return fmt.Sprintf(`{"cmp":{"op":"OpGt","lhs":{"currentManaPercent":{}},"rhs":{"const":{"val":"%d%%"}}}}`, pct)
}

// The rotation with a Lesser Healing Wave (rank 6) line before Chain Heal, cast on the most injured when cond holds.
func withLesserHealingWave(t *testing.T, cond string) *proto.APLRotation {
	return withLesserHealingWaveRank(t, 10468, cond)
}

func withLesserHealingWaveRank(t *testing.T, spell int32, cond string) *proto.APLRotation {
	return withLesserHealingWaveLines(t, []int32{spell}, []string{cond})
}

// Lesser Healing Wave's ranks and their average heal with the user's gear, crits included (measured on the
// Ancient of Decay replay; ranks 1 and 2 lose most of their healing power to the downranking rule).
var lesserHealingWaveRanks = []struct {
	id   int32
	heal float64
}{{10468, 1631}, {10467, 1324}, {10466, 1053}, {8010, 726}, {8008, 450}}

// The highest Lesser Healing Wave rank whose heal (90% of its average) fits in the most injured's missing health
// less the heals others are casting on them, when cond also holds.
func withDownrankedLesserHealingWave(t *testing.T, cond string) *proto.APLRotation {
	const mi = `{"type":"MostInjuredFriendlyTarget"}`
	var spells []int32
	var conds []string
	for _, r := range lesserHealingWaveRanks {
		fits := fmt.Sprintf(`{"cmp":{"op":"OpGe","lhs":{"incomingHeal":{"targetUnit":%s,"netMissing":true}},"rhs":{"const":{"val":"%.0f"}}}}`, mi, 0.9*r.heal)
		if cond != "" {
			fits = `{"and":{"vals":[` + cond + `,` + fits + `]}}`
		}
		spells = append(spells, r.id)
		conds = append(conds, fits)
	}
	return withLesserHealingWaveLines(t, spells, conds)
}

// The rotation with Lesser Healing Wave lines before Chain Heal, each cast on the most injured when its condition holds.
func withLesserHealingWaveLines(t *testing.T, spells []int32, conds []string) *proto.APLRotation {
	rot := selfSave(t, 10622, "50%")
	var items []*proto.APLListItem
	for i, spell := range spells {
		line := fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":%d},"target":{"type":"MostInjuredFriendlyTarget"}},"condition":%s}}`, spell, conds[i])
		item := &proto.APLListItem{}
		if err := protojson.Unmarshal([]byte(line), item); err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	last := chainHealFillerStart(rot) // Chain Heal on the most injured.
	rot.PriorityList = append(rot.PriorityList[:last], append(items, rot.PriorityList[last:]...)...)
	return rot
}

// Lesser Healing Wave on a lone injured player when it fits after the heals others are casting on them.
// SCRATCH_TIMELINES, SCRATCH_GEAR, SCRATCH_ITERS (default 500), SCRATCH_PARALLEL (default CPUs).
func TestReplayLesserHealingWave(t *testing.T) {
	paths, _ := filepath.Glob(os.Getenv("SCRATCH_TIMELINES"))
	if len(paths) == 0 {
		t.Fatal("set SCRATCH_TIMELINES")
	}
	sort.Strings(paths)
	iters := int32(500)
	if v := os.Getenv("SCRATCH_ITERS"); v != "" {
		fmt.Sscanf(v, "%d", &iters)
	}
	parallel := runtime.NumCPU()
	if v := os.Getenv("SCRATCH_PARALLEL"); v != "" {
		fmt.Sscanf(v, "%d", &parallel)
	}
	const mi = `{"type":"MostInjuredFriendlyTarget"}`
	lone := `{"cmp":{"op":"OpLt","lhs":{"injuredInChainRange":{"targetUnit":` + mi + `,"minMissing":500}},"rhs":{"const":{"val":"2"}}}}`
	// Room for the whole heal after the heals others are casting: about 90% of its average with the user's gear
	// (rank 6 heals 1631 on average crits included, rank 4 1053). Blind: the missing health alone.
	room := func(min int) string {
		return fmt.Sprintf(`{"cmp":{"op":"OpGe","lhs":{"incomingHeal":{"targetUnit":%s,"netMissing":true}},"rhs":{"const":{"val":"%d"}}}}`, mi, min)
	}
	fits, fitsRank4 := room(1300), room(850)
	fitsBlind := `{"cmp":{"op":"OpGe","lhs":{"math":{"op":"OpAdd","lhs":{"incomingHeal":{"targetUnit":` + mi + `,"netMissing":true}},"rhs":{"incomingHeal":{"targetUnit":` + mi + `}}}},"rhs":{"const":{"val":"1300"}}}}`
	rotations := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"A: current (no Lesser Healing Wave)", selfSave(t, 10622, "50%")},
		{"B: LHW on a lone injured, if it fits", withLesserHealingWave(t, `{"and":{"vals":[`+lone+`,`+fits+`]}}`)},
		{"C: same, blind to incoming heals", withLesserHealingWave(t, `{"and":{"vals":[`+lone+`,`+fitsBlind+`]}}`)},
		{"D: LHW whenever it fits", withLesserHealingWave(t, fits)},
		{"E: B with rank 4 (cheaper)", withLesserHealingWaveRank(t, 10466, `{"and":{"vals":[`+lone+`,`+fitsRank4+`]}}`)},
		{"F: B only above 70% mana", withLesserHealingWave(t, `{"and":{"vals":[`+lone+`,`+fits+`,`+manaAbove(70)+`]}}`)},
		{"G: B only above 40% mana", withLesserHealingWave(t, `{"and":{"vals":[`+lone+`,`+fits+`,`+manaAbove(40)+`]}}`)},
		{"H: downranked LHW on a lone injured", withDownrankedLesserHealingWave(t, lone)},
		{"I: H only above 70% mana", withDownrankedLesserHealingWave(t, `{"and":{"vals":[`+lone+`,`+manaAbove(70)+`]}}`)},
		{"J: downranked LHW whenever it fits", withDownrankedLesserHealingWave(t, "")},
	}
	healing := make([]float64, len(rotations))
	others := make([]float64, len(rotations))
	var total float64
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failure string
	slots := make(chan struct{}, max(1, parallel))
	for _, path := range paths {
		for i, r := range rotations {
			req := replayFightFile(t, scratchRequest(t, "-2552000100002-3530003315013151", r.rot, 0, 0, iters), map[string]float64{"Healer takes its hits": 0}, path)
			if i == 0 {
				total += req.Encounter.Duration
			}
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-slots; wg.Done() }()
				res := core.RunRaidSim(req)
				mu.Lock()
				defer mu.Unlock()
				if res.Error != nil {
					failure = res.Error.Message
					return
				}
				d := req.Encounter.Duration
				for pi, party := range res.RaidMetrics.Parties {
					for si, p := range party.Players {
						if p.Hps == nil {
							continue
						}
						if pi == 0 && si == 0 {
							healing[i] += d * p.Hps.Avg
						} else if si < len(req.Raid.Parties[pi].Players) && req.Raid.Parties[pi].Players[si].Class != proto.Class_ClassUnknown {
							others[i] += d * p.Hps.Avg
						}
					}
				}
			}()
		}
	}
	wg.Wait()
	if failure != "" {
		t.Fatal(failure)
	}
	fmt.Printf("  %d fights, %.0f s\n  %-38s %14s %9s %20s\n", len(paths), total, "", "your healing", "change", "other healers' total")
	for i, r := range rotations {
		fmt.Printf("  %-38s %14.0f %+8.2f%% %20.0f\n", r.name, healing[i], 100*(healing[i]/healing[0]-1), others[i])
	}
}

// The rotation with the Chain Heal on the most injured (its last line, rank 2) cast at other ranks: always one rank,
// or the cheaper rank 1 when mana is low or when the most injured misses little. Rank 1 (taught at 40) keeps 85% of
// healing power under Forever's downranking rule, ranks 2 and 3 all of it.
func chainHealRanks(t *testing.T, lines ...string) *proto.APLRotation {
	rot := selfSave(t, 10622, "50%")
	last := chainHealFillerStart(rot)
	var items []*proto.APLListItem
	for _, line := range lines {
		item := &proto.APLListItem{}
		if err := protojson.Unmarshal([]byte(line), item); err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	rot.PriorityList = append(rot.PriorityList[:last], items...)
	return rot
}

func chainHealLine(rank int32, cond string) string {
	if cond == "" {
		return fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":%d},"target":{"type":"MostInjuredFriendlyTarget"}}}}`, rank)
	}
	return fmt.Sprintf(`{"action":{"castFriendlySpell":{"spellId":{"spellId":%d},"target":{"type":"MostInjuredFriendlyTarget"}},"condition":%s}}`, rank, cond)
}

// Whether more healing power makes downranking Chain Heal pay: total healing over the fights for each rank choice,
// at the gear's healing power and with SCRATCH_HEAL_STEPS more (default "0,100,200"). The user's consumables.
func TestReplayChainHealRanksByHealingPower(t *testing.T) {
	paths, _ := filepath.Glob(os.Getenv("SCRATCH_TIMELINES"))
	if len(paths) == 0 {
		t.Fatal("set SCRATCH_TIMELINES")
	}
	sort.Strings(paths)
	iters := int32(500)
	if v := os.Getenv("SCRATCH_ITERS"); v != "" {
		fmt.Sscanf(v, "%d", &iters)
	}
	parallel := runtime.NumCPU()
	if v := os.Getenv("SCRATCH_PARALLEL"); v != "" {
		fmt.Sscanf(v, "%d", &parallel)
	}
	steps := []float64{0, 100, 200}
	if v := os.Getenv("SCRATCH_HEAL_STEPS"); v != "" {
		steps = nil
		for _, f := range strings.Split(v, ",") {
			var x float64
			fmt.Sscanf(f, "%g", &x)
			steps = append(steps, x)
		}
	}
	const mi = `{"type":"MostInjuredFriendlyTarget"}`
	missing := func(min int) string {
		return fmt.Sprintf(`{"cmp":{"op":"OpGe","lhs":{"incomingHeal":{"targetUnit":%s,"netMissing":true}},"rhs":{"const":{"val":"%d"}}}}`, mi, min)
	}
	rotations := []struct {
		name string
		rot  *proto.APLRotation
	}{
		{"rank 2 always", chainHealRanks(t, chainHealLine(10622, ""))},
		{"rank 1", chainHealRanks(t, chainHealLine(1064, ""))},
		{"rank 3", chainHealRanks(t, chainHealLine(10623, ""))},
		{"rank 2, rank 1 below 50% mana", chainHealRanks(t, chainHealLine(10622, manaAbove(50)), chainHealLine(1064, ""))},
		{"rank 2, rank 1 below 30% mana", chainHealRanks(t, chainHealLine(10622, manaAbove(30)), chainHealLine(1064, ""))},
		{"rank 2 if 1000+ missing, else 1", chainHealRanks(t, chainHealLine(10622, missing(1000)), chainHealLine(1064, ""))},
		{"rank 3 if 1500+ missing, 2 if 1000+, else 1", chainHealRanks(t, chainHealLine(10623, missing(1500)), chainHealLine(10622, missing(1000)), chainHealLine(1064, ""))},
		{"the default rotation", selfSave(t, 10622, "50%")},
	}
	consumes := &proto.ConsumesSpec{FlaskId: 13511, ResourcePotId: 13444, ConjuredId: 12662,
		ElixirIds: []int32{250338, 250341}, FoodId: 249870, ExtraIds: []int32{18284}, MhImbueId: 20747}
	healing := make([][]float64, len(steps))
	for s := range steps {
		healing[s] = make([]float64, len(rotations))
	}
	var total float64
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failure string
	slots := make(chan struct{}, max(1, parallel))
	for _, path := range paths {
		for s, step := range steps {
			for i, r := range rotations {
				req := replayFightFile(t, scratchRequest(t, "-2552000100002-3530003315013151", r.rot, 0, 0, iters), map[string]float64{"Healer takes its hits": 0}, path)
				player := req.Raid.Parties[0].Players[0]
				player.Consumables = googleProto.Clone(consumes).(*proto.ConsumesSpec)
				if player.BonusStats == nil {
					player.BonusStats = &proto.UnitStats{Stats: make([]float64, len(proto.Stat_name))}
				}
				player.BonusStats.Stats[proto.Stat_StatHealingPower] += step
				if s == 0 && i == 0 {
					total += req.Encounter.Duration
				}
				slots <- struct{}{}
				wg.Add(1)
				go func() {
					defer func() { <-slots; wg.Done() }()
					res := core.RunRaidSim(req)
					mu.Lock()
					defer mu.Unlock()
					if res.Error != nil {
						failure = res.Error.Message
						return
					}
					healing[s][i] += req.Encounter.Duration * res.RaidMetrics.Parties[0].Players[0].Hps.Avg
				}()
			}
		}
	}
	wg.Wait()
	if failure != "" {
		t.Fatal(failure)
	}
	fmt.Printf("  %d fights, %.0f s; total healing, and the change against rank 2 at the same healing power\n  %-44s", len(paths), total, "")
	for _, step := range steps {
		fmt.Printf(" %21s", fmt.Sprintf("+%.0f healing power", step))
	}
	fmt.Println()
	for i, r := range rotations {
		fmt.Printf("  %-44s", r.name)
		for s := range steps {
			fmt.Printf(" %12.0f %+7.2f%%", healing[s][i], 100*(healing[s][i]/healing[s][0]-1))
		}
		fmt.Println()
	}
}
