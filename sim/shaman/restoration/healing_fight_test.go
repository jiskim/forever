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
