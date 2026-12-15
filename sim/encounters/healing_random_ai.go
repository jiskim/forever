package encounters

import (
	"math"
	"time"

	"github.com/wowsims/forever/sim/core"
	"github.com/wowsims/forever/sim/core/proto"
	"github.com/wowsims/forever/sim/core/stats"
)

// A raid-healing fight: the target dummies get health, take random hits, stand spread out and move,
// and the healers walk now and then. HPS counts only the health heals restore.
func addHealingRandomAI() {
	number := func(label, tooltip string, value float64) *proto.TargetInput {
		return &proto.TargetInput{Label: label, Tooltip: tooltip, InputType: proto.InputType_Number, NumberValue: value}
	}
	core.AddPresetTarget(&core.PresetTarget{
		PathPrefix: "Default",
		Config: &proto.Target{
			Id:        31148,
			Name:      "Healing: Random Raid",
			Level:     63,
			MobType:   proto.MobType_MobTypeUnknown,
			TankIndex: 0,
			Stats: stats.Stats{
				stats.Health: 1_428_900,
				stats.Armor:  3731,
			}.ToProtoArray(),
			// No swing speed: the target never melees, and its rotation only drives the fight.
			TargetInputs: []*proto.TargetInput{
				number("Raid DPS", "Damage per second the raid members take, all of them together", 600),
				number("Hit size %", "Average hit, in % of a raid member's health; each hit rolls 50% to 150% of it", 15),
				number("Members per hit", "How many raid members each hit lands on", 3),
				number("Starting missing health %", "Each raid member starts missing a random 0 to this % of its health", 30),
				number("Raid member health", "Each raid member's maximum health", 5000),
				number("Spread (yards)", "Raid members stand at random within a circle of this radius; 0 stacks them", 15),
				number("Reposition interval (s)", "Average time between the raid's moves to new random spots; 0 never moves", 10),
				number("Caster move interval (s)", "Average time between the healers' walks; 0 never walks", 20),
				number("Caster move duration (s)", "How long each walk lasts; only instant casts are possible meanwhile", 2),
				{
					Label: "Finish casts before moving", InputType: proto.InputType_Bool, BoolValue: true,
					Tooltip: "On: a walk waits for the cast under way. Off: the walk cancels it.",
				},
			},
		},
		AI: func() core.TargetAI { return &HealingRandomAI{} },
	})
	core.AddPresetEncounter("Healing: Random Raid", []string{
		"Default/Healing: Random Raid",
	})
}

type HealingRandomAI struct {
	target  *core.Target
	members []*core.TargetDummy
	casters []*core.Unit

	raidDPS, hitFraction, startMissing, spread, memberHealth float64
	membersPerHit                                            int
	repositionInterval, moveInterval, moveDuration           time.Duration
	finishCasts                                              bool

	started        bool
	nextHit        time.Duration
	nextReposition time.Duration
	nextMoves      []time.Duration
}

func (ai *HealingRandomAI) Initialize(target *core.Target, config *proto.Target) {
	ai.target = target
	in := config.TargetInputs
	num := func(i int, fallback float64) float64 {
		if i < len(in) {
			return in[i].NumberValue
		}
		return fallback
	}
	ai.raidDPS = max(0, num(0, 600))
	ai.hitFraction = max(0.001, num(1, 15)/100)
	ai.membersPerHit = max(1, int(num(2, 3)))
	ai.startMissing = min(1, max(0, num(3, 30)/100))
	ai.memberHealth = max(1, num(4, 5000))
	ai.spread = max(0, num(5, 15))
	ai.repositionInterval = core.DurationFromSeconds(max(0, num(6, 10)))
	ai.moveInterval = core.DurationFromSeconds(max(0, num(7, 20)))
	ai.moveDuration = core.DurationFromSeconds(max(0, num(8, 2)))
	ai.finishCasts = len(in) <= 9 || in[9].BoolValue

	env := target.Env
	env.EffectiveHealingOnly = true
	ai.members = env.Raid.GetTargetDummies()
	for _, member := range ai.members {
		member.EnableHealth(ai.memberHealth)
	}
	ai.casters = ai.casters[:0]
	for _, party := range env.Raid.Parties {
		for _, player := range party.Players {
			if _, isDummy := player.(*core.TargetDummy); !isDummy {
				ai.casters = append(ai.casters, &player.GetCharacter().Unit)
			}
		}
	}
	ai.nextMoves = make([]time.Duration, len(ai.casters))
}

func (ai *HealingRandomAI) Reset(_ *core.Simulation) {
	ai.started = false
}

// An exponential wait with the given mean: events at random with no memory, NeverExpires for a 0 mean.
func exponential(sim *core.Simulation, label string, mean time.Duration) time.Duration {
	if mean <= 0 {
		return core.NeverExpires
	}
	return time.Duration(-float64(mean) * math.Log(1-sim.RandomFloat(label)))
}

func (ai *HealingRandomAI) ExecuteCustomRotation(sim *core.Simulation) {
	now := sim.CurrentTime
	if !ai.started {
		ai.started = true
		for _, member := range ai.members {
			member.SetCurrentHealthPercent(1 - ai.startMissing*sim.RandomFloat("Healing Fight Starting Health"))
		}
		ai.reposition(sim)
		ai.nextHit = now + ai.hitWait(sim)
		ai.nextReposition = now + exponential(sim, "Healing Fight Reposition", ai.repositionInterval)
		for i := range ai.nextMoves {
			ai.nextMoves[i] = now + exponential(sim, "Healing Fight Caster Move", ai.moveInterval)
		}
	}

	for ai.nextHit <= now {
		ai.hit(sim)
		ai.nextHit += ai.hitWait(sim)
	}
	if ai.nextReposition <= now {
		ai.reposition(sim)
		ai.nextReposition = now + exponential(sim, "Healing Fight Reposition", ai.repositionInterval)
	}
	for i, caster := range ai.casters {
		if ai.nextMoves[i] <= now {
			ai.move(sim, caster)
			ai.nextMoves[i] = now + ai.moveDuration + exponential(sim, "Healing Fight Caster Move", ai.moveInterval)
		}
	}

	next := min(ai.nextHit, ai.nextReposition)
	for _, at := range ai.nextMoves {
		next = min(next, at)
	}
	if next != core.NeverExpires {
		ai.target.WaitUntil(sim, next)
	}
}

// The raid's damage comes in hits on membersPerHit members, sized around hitFraction of their health.
func (ai *HealingRandomAI) hitWait(sim *core.Simulation) time.Duration {
	if ai.raidDPS == 0 || len(ai.members) == 0 {
		return core.NeverExpires
	}
	perHit := ai.hitFraction * ai.memberHealth * float64(min(ai.membersPerHit, len(ai.members)))
	return max(time.Millisecond, exponential(sim, "Healing Fight Hit", core.DurationFromSeconds(perHit/ai.raidDPS)))
}

func (ai *HealingRandomAI) hit(sim *core.Simulation) {
	count := min(ai.membersPerHit, len(ai.members))
	order := make([]int, len(ai.members))
	for i := range order {
		order[i] = i
	}
	for i := 0; i < count; i++ {
		j := i + int(sim.RandomFloat("Healing Fight Hit Member")*float64(len(order)-i))
		order[i], order[j] = order[j], order[i]
		member := ai.members[order[i]]
		amount := ai.hitFraction * member.MaxHealth() * (0.5 + sim.RandomFloat("Healing Fight Hit Size"))
		member.RemoveHealth(sim, min(amount, member.CurrentHealth()))
	}
}

// Every member to a random spot within the spread circle, uniform over its area.
func (ai *HealingRandomAI) reposition(sim *core.Simulation) {
	for _, member := range ai.members {
		r := ai.spread * math.Sqrt(sim.RandomFloat("Healing Fight Position"))
		a := 2 * math.Pi * sim.RandomFloat("Healing Fight Position")
		member.Position = core.Position{X: r * math.Cos(a), Y: r * math.Sin(a), Placed: true}
	}
}

func (ai *HealingRandomAI) move(sim *core.Simulation, caster *core.Unit) {
	if ai.moveDuration == 0 {
		return
	}
	if caster.Hardcast.Expires > sim.CurrentTime && !caster.Hardcast.CanMove {
		if !ai.finishCasts {
			caster.Interrupt(sim)
			caster.MoveDurationByHand(ai.moveDuration, sim)
			return
		}
		sim.AddPendingAction(core.NewDelayedAction(core.DelayedActionOptions{
			DoAt:     caster.Hardcast.Expires,
			Priority: core.ActionPriorityPrePull + 1,
			OnAction: func(sim *core.Simulation) { caster.MoveDurationByHand(ai.moveDuration, sim) },
		}))
		return
	}
	caster.MoveDurationByHand(ai.moveDuration, sim)
}
