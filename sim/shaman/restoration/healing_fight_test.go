package restoration

import (
	"testing"

	"github.com/wowsims/forever/sim/core"
	"github.com/wowsims/forever/sim/core/proto"
	_ "github.com/wowsims/forever/sim/encounters"
	googleProto "google.golang.org/protobuf/proto"
)

// In a fight that places units, each bounce reaches only an ally within jump range of the last one healed.
func TestChainHealJumpRange(t *testing.T) {
	sim, sh, targets := healingFixture(t, "")
	chain := sh.GetSpell(core.ActionID{SpellID: 10622})
	healedBy := func() []bool {
		before := make([]float64, len(targets))
		for i, target := range targets {
			before[i] = chain.SpellMetrics[target.UnitIndex].TotalHealing
		}
		chain.SkipCastAndApplyEffects(sim, &targets[0].Unit)
		got := make([]bool, len(targets))
		for i, target := range targets {
			got[i] = chain.SpellMetrics[target.UnitIndex].TotalHealing > before[i]
		}
		return got
	}
	place := func(xs ...float64) {
		for i, x := range xs {
			targets[i].Position = core.Position{X: x, Placed: true}
		}
	}
	check := func(name string, want ...bool) {
		t.Helper()
		got := healedBy()
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: target %d healed %v, expected %v", name, i, got[i], want[i])
			}
		}
	}
	// The third ally is 21 yards from the primary but 11 from the first bounce: the chain reaches it from there.
	place(0, 10, 21, 60)
	check("chained in range", true, true, true, false)
	place(0, 10, 40, 60)
	check("out of range ends early", true, true, false, false)
	place(0, 60, 70, 80)
	check("nobody in range", true, false, false, false)
}

// A short run of the random healing fight: health, damage, effective healing and caster movement.
func TestHealingRandomFight(t *testing.T) {
	player := core.WithSpec(&proto.Player{
		Class: proto.Class_ClassShaman, Race: proto.Race_RaceDwarf,
		Equipment: &proto.EquipmentSpec{}, TalentsString: "--5533523315513151",
		Rotation: &proto.APLRotation{PriorityList: []*proto.APLListItem{{Action: &proto.APLAction{
			Action: &proto.APLAction_CastFriendlySpell{CastFriendlySpell: &proto.APLActionCastFriendlySpell{
				SpellId: core.ActionID{SpellID: 10622}.ToProto(),
				Target:  &proto.UnitReference{Type: proto.UnitReference_MostInjuredFriendlyTarget},
			}},
		}}}},
	}, &proto.Player_RestorationShaman{RestorationShaman: &proto.RestorationShaman{
		Options: &proto.RestorationShaman_Options{ClassOptions: &proto.ShamanOptions{}},
	}})
	raid := core.SinglePlayerRaidProto(player, &proto.PartyBuffs{}, &proto.RaidBuffs{}, &proto.Debuffs{})
	raid.Parties = append(raid.Parties, &proto.Party{}) // room for nine dummies
	raid.Parties = append(raid.Parties, &proto.Party{}) // room for nine dummies
	raid.TargetDummies = 9
	target := googleProto.Clone(core.GetPresetTargetWithPath("Default/Healing: Random Raid").Config).(*proto.Target)
	target.TargetInputs[0].NumberValue = 300 // low raid damage, so the heals overheal
	res := core.RunRaidSim(&proto.RaidSimRequest{
		Raid:       raid,
		Encounter:  &proto.Encounter{Duration: 60, Targets: []*proto.Target{target}},
		SimOptions: &proto.SimOptions{Iterations: 50, RandomSeed: 7},
	})
	if res.Error != nil {
		t.Fatal(res.Error.Message)
	}
	p := res.RaidMetrics.Parties[0].Players[0]
	var raw, moves float64
	for _, action := range p.Actions {
		for _, tg := range action.Targets {
			raw += tg.Healing
			if action.Id.GetOtherId() == proto.OtherAction_OtherActionMove {
				moves += float64(tg.Casts)
			}
		}
	}
	raw /= 50 * 60
	if p.Hps.Avg <= 0 || p.Hps.Avg >= raw {
		t.Errorf("effective HPS %.1f should be above 0 and below the raw %.1f", p.Hps.Avg, raw)
	}
	if moves == 0 {
		t.Error("the healer never walked")
	}
}

// A bounce never returns to the primary target, even while it stays the most injured.
func TestChainHealNeverBouncesBackToPrimary(t *testing.T) {
	sim, sh, targets := healingFixture(t, "")
	chain := sh.GetSpell(core.ActionID{SpellID: 10622})
	for i, target := range targets {
		target.EnableHealth(100_000)
		target.SetCurrentHealthPercent(0.9)
		if i == 0 {
			target.SetCurrentHealthPercent(0.1) // still the most injured after any one heal
		}
	}
	hits := func(target *core.TargetDummy) int32 {
		m := chain.SpellMetrics[target.UnitIndex]
		return m.Hits + m.Crits
	}
	before := make([]int32, len(targets))
	for i, target := range targets {
		before[i] = hits(target)
	}
	chain.SkipCastAndApplyEffects(sim, &targets[0].Unit)
	total := int32(0)
	for i, target := range targets {
		got := hits(target) - before[i]
		total += got
		if got > 1 {
			t.Errorf("target %d was healed %d times by one Chain Heal", i, got)
		}
	}
	if hits(targets[0])-before[0] != 1 || total != 3 {
		t.Errorf("expected the primary once and 3 heals in all; got primary %d, total %d", hits(targets[0])-before[0], total)
	}
}

// A hand-made log: hits and others' heals land, the replaced healer's heals drop, and Prayer of Mending procs on
// a hit, jumps to the most injured in range, procs on a heal there, and waits on a player only the dropped heal reached.
func TestHealingLogReplay(t *testing.T) {
	const mending, otherHeal, replacedHeal = 1313381, 2061, 25357
	tl := &proto.HealingTimeline{
		Duration:       10,
		ReplacedPlayer: 1,
		Players: []*proto.HealingTimeline_Player{
			{Id: 1, MaxHealth: 1000}, {Id: 2, MaxHealth: 1000}, {Id: 3, MaxHealth: 1000}, {Id: 4, MaxHealth: 1000},
		},
		Positions: []*proto.HealingTimeline_Spot{
			{Player: 1}, {Player: 2}, {Player: 3, X: 5}, {Player: 4, Y: 5},
		},
		Hits: []*proto.HealingTimeline_Hit{
			{T: 1, Player: 3, Amount: 500, Ability: 1},
			{T: 1, Player: 4, Amount: 100, Ability: 1},
			{T: 3, Player: 2, Amount: 100, Ability: 1}, // Sets off the Prayer of Mending cast on player 2.
		},
		Heals: []*proto.HealingTimeline_Heal{
			{T: 4, Source: 9, Target: 3, Amount: 100, Ability: otherHeal},                        // Lands, and sets off the jumped charge.
			{T: 5, Source: 1, Target: 4, Amount: 300, Ability: replacedHeal},                     // The sim's to replace: dropped.
			{T: 9, Source: 9, Target: 2, Overheal: 200, Ability: mending, PrayerOfMending: true}, // Only sizes the procs.
		},
		PrayerOfMendingCasts: []*proto.HealingTimeline_Cast{{T: 2, Source: 9, Target: 2}},
	}
	player := core.WithSpec(&proto.Player{
		Class: proto.Class_ClassShaman, Race: proto.Race_RaceDwarf,
		Equipment: &proto.EquipmentSpec{}, TalentsString: "--5533523315513151",
		Rotation: &proto.APLRotation{},
	}, &proto.Player_RestorationShaman{RestorationShaman: &proto.RestorationShaman{
		Options: &proto.RestorationShaman_Options{ClassOptions: &proto.ShamanOptions{}},
	}})
	raid := core.SinglePlayerRaidProto(player, &proto.PartyBuffs{}, &proto.RaidBuffs{}, &proto.Debuffs{})
	raid.TargetDummies = 3
	target := googleProto.Clone(core.GetPresetTargetWithPath("Default/Healing: Log Replay").Config).(*proto.Target)
	target.HealingTimeline = tl
	res := core.RunRaidSim(&proto.RaidSimRequest{
		Raid:       raid,
		Encounter:  &proto.Encounter{Duration: 10, Targets: []*proto.Target{target}},
		SimOptions: &proto.SimOptions{Iterations: 1, RandomSeed: 3},
	})
	if res.Error != nil {
		t.Fatal(res.Error.Message)
	}
	// Dummies take the logged players in id order past the replaced one: 2, 3 and 4.
	gained := map[string]map[int32]float64{}
	events := map[string]map[int32]int32{}
	for _, p := range res.RaidMetrics.Parties[0].Players {
		gained[p.Name], events[p.Name] = map[int32]float64{}, map[int32]int32{}
		for _, r := range p.Resources {
			if r.Type == proto.ResourceType_ResourceTypeHealth {
				gained[p.Name][r.Id.GetSpellId()] += r.ActualGain
				events[p.Name][r.Id.GetSpellId()] += r.Events
			}
		}
	}
	check := func(who string, ability int32, wantEvents int32, wantGain float64) {
		t.Helper()
		if events[who][ability] != wantEvents || gained[who][ability] != wantGain {
			t.Errorf("%s, ability %d: %d events restoring %g; expected %d restoring %g",
				who, ability, events[who][ability], gained[who][ability], wantEvents, wantGain)
		}
	}
	check("Target Dummy 1", mending, 1, 100)   // Hit to 900, the proc tops it off.
	check("Target Dummy 2", otherHeal, 1, 100) // 500 -> 600.
	check("Target Dummy 2", mending, 1, 200)   // The jump came here, the most injured; 600 -> 800.
	check("Target Dummy 3", replacedHeal, 0, 0)
	check("Target Dummy 3", mending, 0, 0) // Holds the last jump: only the dropped heal touched it.
}
