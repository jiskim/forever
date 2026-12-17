package encounters

import (
	"math"
	"sort"
	"time"

	"github.com/wowsims/forever/sim/core"
	"github.com/wowsims/forever/sim/core/proto"
	"github.com/wowsims/forever/sim/core/stats"
)

// Plays a logged fight back on the target dummies: each logged player but the one the sim heals for becomes a
// dummy with its logged health, hits, heals from everyone else and spot over time. The sim's healer follows the
// replaced player's spots and, unless turned off, takes its hits and the others' heals on it, with its own armor and
// resistances on them, and stops when it dies, so Stamina, armor and resistances weigh in. // replaced player's spots. Prayer of Mending is simulated rather than replayed, since its procs answer heals and
// the sim's heals land elsewhere than the replaced healer's did. HPS counts only the health heals restore.
func addHealingReplayAI() {
	core.AddPresetTarget(&core.PresetTarget{
		PathPrefix: "Default",
		Config: &proto.Target{
			Id:        31149,
			Name:      "Healing: Log Replay",
			Level:     63,
			MobType:   proto.MobType_MobTypeUnknown,
			TankIndex: 0,
			Stats: stats.Stats{
				stats.Health: 1_428_900,
				stats.Armor:  3731,
			}.ToProtoArray(),
			TargetInputs: []*proto.TargetInput{
				{Label: "Damage scale %", Tooltip: "Scales every logged hit", InputType: proto.InputType_Number, NumberValue: 100},
				{Label: "Other healing scale %", Tooltip: "Scales the other players' logged heals and Prayer of Mending", InputType: proto.InputType_Number, NumberValue: 100},
				{Label: "Simulate Prayer of Mending", Tooltip: "Procs when its holder is hit or healed, then jumps; off drops it", InputType: proto.InputType_Bool, BoolValue: true},
				{Label: "Prayer of Mending range (yards)", Tooltip: "How far a jump reaches", InputType: proto.InputType_Number, NumberValue: 20},
				{Label: "Prayer of Mending jump delay (s)", Tooltip: "From a proc to the next holder; 0.34 s in the logs measured", InputType: proto.InputType_Number, NumberValue: 0.34},
				{Label: "Healer takes its hits", Tooltip: "The replaced player's hits land on the sim healer, its own armor on the physical ones, and the others' heals on it too; it dies at 0 health and stops", InputType: proto.InputType_Bool, BoolValue: true},
				{Label: "Healer damage variation %", Tooltip: "Each iteration scales the healer's hits by a random factor this far either side of 1, so the chance of death moves smoothly with Stamina and armor", InputType: proto.InputType_Number, NumberValue: 15},
				{Label: "Healers move as logged", Tooltip: "Where the log has a simulated healer cover ground between two spots, it walks that long at run speed before the second, and casts only instants meanwhile; a cast under way finishes first", InputType: proto.InputType_Bool, BoolValue: true},
				{Label: "Movement threshold (yards)", Tooltip: "Steps shorter than this between two logged spots are taken as standing still: the log's positions jitter", InputType: proto.InputType_Number, NumberValue: 2},
			},
		},
		AI: func() core.TargetAI { return &HealingReplayAI{} },
	})
	core.AddPresetEncounter("Healing: Log Replay", []string{
		"Default/Healing: Log Replay",
	})
}

// Prayer of Mending's charges per cast, as the log's buff stacks and the priest's spell data give them.
const prayerOfMendingCharges = 5

type replayEvent struct {
	t    time.Duration
	kind int // replayHit, replayHeal, replaySpot, replayMendingCast or replayMove
	i    int // Index into the timeline's list of that kind.
}

const (
	replaySpot = iota // Spots first at a shared time, so a jump at that time reads them.
	replayMendingCast
	replayHit
	replayHeal
	replayMove
)

// Logged players walk at run speed: 7 yards a second.
const replayRunSpeed = 7.0

type replayWalk struct {
	unit     *core.Unit
	duration time.Duration
}

type mendingJump struct {
	at      time.Duration
	to      *core.Unit
	charges int
}

type HealingReplayAI struct {
	target   *core.Target
	timeline *proto.HealingTimeline
	healer   *core.Unit
	units    map[int32]*core.Unit // Logged player id to its dummy, or to the sim's player in its place.
	// The players the sim plays: the healer, then any of the timeline's other healers the raid has a player for.
	sims    []*core.Unit
	isSim   map[*core.Unit]bool
	simIDs  map[int32]bool // Their logged ids.
	dummies []*core.Unit
	metrics map[*core.Unit]map[int32]*core.ResourceMetrics
	events  []replayEvent

	damageScale, healScale float64
	mending                bool
	mendingYards           float64
	mendingDelay           time.Duration
	mendingHeal            float64 // The average logged proc, overheal included.
	mendingMetrics         map[*core.Unit]*core.ResourceMetrics

	healerHit       bool
	healerVariation float64
	healerScale     float64                          // This iteration's factor on the healer's hits.
	hitSpells       map[core.SpellSchool]*core.Spell // By the logged school mask; 0 for a hit dealt as it landed.

	walks []replayWalk // The simulated healers' logged moves, by event index.

	next          int
	started       bool
	holder        *core.Unit
	holderCharges int
	jumps         []mendingJump
}

func (ai *HealingReplayAI) Initialize(target *core.Target, config *proto.Target) {
	ai.target = target
	in := config.TargetInputs
	num := func(i int, fallback float64) float64 {
		if i < len(in) {
			return in[i].NumberValue
		}
		return fallback
	}
	ai.damageScale = max(0, num(0, 100)) / 100
	ai.healScale = max(0, num(1, 100)) / 100
	ai.mending = len(in) <= 2 || in[2].BoolValue
	ai.mendingYards = max(0, num(3, 20))
	ai.mendingDelay = core.DurationFromSeconds(max(0, num(4, 0.34)))
	ai.healerHit = len(in) <= 5 || in[5].BoolValue
	ai.healerVariation = min(1, max(0, num(6, 15))/100)
	moveAsLogged := len(in) <= 7 || in[7].BoolValue
	moveThreshold := max(0, num(8, 2))

	env := target.Env
	env.EffectiveHealingOnly = true
	env.DeathStopsActions = true
	ai.timeline = config.HealingTimeline
	if ai.timeline == nil {
		return
	}
	tl := ai.timeline
	// The raid's first player plays the replaced healer; the next ones the timeline's other healers, in order.
	ai.units, ai.isSim, ai.simIDs = map[int32]*core.Unit{}, map[*core.Unit]bool{}, map[int32]bool{}
	nextHealer := 0
	for _, party := range env.Raid.Parties {
		for _, player := range party.Players {
			if _, isDummy := player.(*core.TargetDummy); isDummy {
				continue
			}
			unit := &player.GetCharacter().Unit
			id := tl.ReplacedPlayer
			if ai.healer == nil {
				ai.healer = unit
			} else if nextHealer < len(tl.Healers) {
				id = tl.Healers[nextHealer].Player
				nextHealer++
			} else {
				continue // A player past the timeline's healers stays out of the replay.
			}
			ai.units[id] = unit
			ai.sims = append(ai.sims, unit)
			ai.isSim[unit] = true
			ai.simIDs[id] = true
		}
	}
	if ai.healer == nil {
		ai.healerHit = false
	}
	if ai.healerHit {
		// One spell per school the healer is hit by, so its own armor or resistance takes its share. A hit from an
		// export without the damage before mitigation lands as logged.
		ai.hitSpells = map[core.SpellSchool]*core.Spell{}
		for _, h := range tl.Hits {
			school := core.SpellSchool(h.School)
			if !ai.simIDs[h.Player] || h.Unmitigated <= 0 || school == core.SpellSchoolNone {
				school = core.SpellSchoolNone
			}
			if ai.hitSpells[school] != nil {
				continue
			}
			flags := core.SpellFlagIgnoreAttackerModifiers | core.SpellFlagNoOnCastComplete
			if school == core.SpellSchoolNone {
				flags |= core.SpellFlagIgnoreModifiers | core.SpellFlagIgnoreResists
			}
			ai.hitSpells[school] = target.RegisterSpell(core.SpellConfig{
				ActionID:         core.ActionID{SpellID: int32(school) + 1}.WithTag(31149),
				SpellSchool:      max(school, core.SpellSchoolPhysical),
				ProcMask:         core.ProcMaskEmpty,
				Flags:            flags,
				DamageMultiplier: 1,
				ApplyEffects:     func(*core.Simulation, *core.Unit, *core.Spell) {},
			})
		}
		if ai.mending {
			for _, unit := range ai.sims {
				unit.OnHealed = append(unit.OnHealed, func(sim *core.Simulation) { ai.trigger(sim, unit) })
			}
		}
	}
	dummies := env.Raid.GetTargetDummies()
	players := append([]*proto.HealingTimeline_Player(nil), tl.Players...)
	sort.Slice(players, func(i, j int) bool { return players[i].Id < players[j].Id })
	for _, p := range players {
		if ai.simIDs[p.Id] || len(ai.dummies) == len(dummies) {
			continue // Players past the dummies' count drop out of the replay.
		}
		dummy := dummies[len(ai.dummies)]
		dummy.EnableHealth(max(1, p.MaxHealth))
		ai.units[p.Id] = &dummy.Unit
		ai.dummies = append(ai.dummies, &dummy.Unit)
		if ai.mending {
			unit := &dummy.Unit
			unit.OnHealed = append(unit.OnHealed, func(sim *core.Simulation) { ai.trigger(sim, unit) })
		}
	}

	ai.metrics = map[*core.Unit]map[int32]*core.ResourceMetrics{}
	metric := func(unit *core.Unit, ability int32) {
		if ai.metrics[unit] == nil {
			ai.metrics[unit] = map[int32]*core.ResourceMetrics{}
		}
		if ai.metrics[unit][ability] == nil {
			ai.metrics[unit][ability] = unit.NewHealthMetrics(core.ActionID{SpellID: ability})
		}
	}
	add := func(t float64, kind, i int) {
		ai.events = append(ai.events, replayEvent{t: core.DurationFromSeconds(t), kind: kind, i: i})
	}
	var mendingTotal, mendingCount float64
	var mendingID int32
	for i, h := range tl.Heals {
		if h.PrayerOfMending {
			mendingTotal += h.Amount + h.Overheal
			mendingCount++
			mendingID = h.Ability
			continue
		}
		// The sim's players' logged heals are theirs to cast. Heals on them set off a Prayer of Mending they hold, and
		// heal them when they take their hits.
		if unit := ai.units[h.Target]; unit != nil && !ai.simIDs[h.Source] {
			if !ai.isSim[unit] || ai.healerHit {
				metric(unit, h.Ability)
			}
			add(h.T, replayHeal, i)
		}
	}
	if mendingCount > 0 {
		ai.mendingHeal = mendingTotal / mendingCount
		ai.mendingMetrics = map[*core.Unit]*core.ResourceMetrics{}
		for _, dummy := range ai.dummies {
			ai.mendingMetrics[dummy] = dummy.NewHealthMetrics(core.ActionID{SpellID: mendingID})
		}
		if ai.healerHit {
			for _, unit := range ai.sims {
				ai.mendingMetrics[unit] = unit.NewHealthMetrics(core.ActionID{SpellID: mendingID})
			}
		}
	}
	for i, h := range tl.Hits {
		if ai.units[h.Player] != nil {
			add(h.T, replayHit, i)
		}
	}
	for i, s := range tl.Positions {
		if ai.units[s.Player] != nil {
			add(s.T, replaySpot, i)
		}
	}
	if moveAsLogged {
		// A step of d yards between two spots is a walk of d / run speed seconds that ends at the second spot,
		// not before the first. Sparse spots leave the walk at the end of the gap.
		last := map[int32]*proto.HealingTimeline_Spot{}
		for _, s := range tl.Positions {
			unit := ai.units[s.Player]
			if !ai.isSim[unit] {
				continue
			}
			if prev := last[s.Player]; prev != nil {
				if d := math.Hypot(s.X-prev.X, s.Y-prev.Y); d >= max(moveThreshold, 0.01) {
					start := max(prev.T, s.T-d/replayRunSpeed)
					if s.T > start {
						ai.walks = append(ai.walks, replayWalk{unit: unit, duration: core.DurationFromSeconds(s.T - start)})
						add(start, replayMove, len(ai.walks)-1)
					}
				}
			}
			last[s.Player] = s
		}
	}
	if ai.mending {
		for i, c := range tl.PrayerOfMendingCasts {
			if !ai.simIDs[c.Source] { // A simulated priest casts its own.
				add(c.T, replayMendingCast, i)
			}
		}
	}
	sort.SliceStable(ai.events, func(i, j int) bool {
		if ai.events[i].t != ai.events[j].t {
			return ai.events[i].t < ai.events[j].t
		}
		return ai.events[i].kind < ai.events[j].kind
	})
}

func (ai *HealingReplayAI) Reset(sim *core.Simulation) {
	ai.healerScale = 1 + ai.healerVariation*(2*sim.RandomFloat("Healer damage variation")-1)
	ai.started = false
	ai.next = 0
	ai.holder = nil
	ai.holderCharges = 0
	ai.jumps = ai.jumps[:0]
}

func (ai *HealingReplayAI) ExecuteCustomRotation(sim *core.Simulation) {
	if ai.timeline == nil {
		return
	}
	now := sim.CurrentTime
	if !ai.started {
		ai.started = true
		// Everyone starts at full health and at the first spot the log has for them.
		for _, s := range ai.timeline.Positions {
			if unit := ai.units[s.Player]; unit != nil && !unit.Position.Placed {
				unit.Position = core.Position{X: s.X, Y: s.Y, Placed: true}
			}
		}
	}
	for {
		jumpAt := core.NeverExpires
		if len(ai.jumps) > 0 {
			jumpAt = ai.jumps[0].at
		}
		eventAt := core.NeverExpires
		if ai.next < len(ai.events) {
			eventAt = ai.events[ai.next].t
		}
		if min(jumpAt, eventAt) > now {
			break
		}
		if jumpAt <= eventAt {
			jump := ai.jumps[0]
			ai.jumps = ai.jumps[1:]
			ai.holder, ai.holderCharges = jump.to, jump.charges
			continue
		}
		ai.apply(sim, ai.events[ai.next])
		ai.next++
	}
	next := core.NeverExpires
	if ai.next < len(ai.events) {
		next = ai.events[ai.next].t
	}
	if len(ai.jumps) > 0 {
		next = min(next, ai.jumps[0].at)
	}
	if next != core.NeverExpires {
		ai.target.WaitUntil(sim, next)
	}
}

func (ai *HealingReplayAI) apply(sim *core.Simulation, e replayEvent) {
	tl := ai.timeline
	switch e.kind {
	case replaySpot:
		s := tl.Positions[e.i]
		ai.units[s.Player].Position = core.Position{X: s.X, Y: s.Y, Placed: true}
	case replayHit:
		h := tl.Hits[e.i]
		unit := ai.units[h.Player]
		if ai.isSim[unit] {
			if ai.healerHit && !unit.Metrics.Died {
				ai.hitHealer(sim, unit, h)
			}
		} else if unit.CurrentHealth() > 0 {
			unit.RemoveHealth(sim, min(h.Amount*ai.damageScale, unit.CurrentHealth()))
		}
		ai.trigger(sim, unit) // A hit with all of it absorbed still counts as taken.
	case replayHeal:
		h := tl.Heals[e.i]
		unit := ai.units[h.Target]
		if amount := (h.Amount + h.Overheal) * ai.healScale; amount > 0 && (!ai.isSim[unit] || ai.healerHit && !unit.Metrics.Died) {
			unit.GainHealth(sim, amount, ai.metrics[unit][h.Ability])
		}
		ai.trigger(sim, unit)
	case replayMove:
		walk := ai.walks[e.i]
		unit := walk.unit
		if unit.Metrics.Died {
			return
		}
		if unit.Hardcast.Expires > sim.CurrentTime && !unit.Hardcast.CanMove {
			// A cast under way finishes, then the walk takes the time it took in the log.
			sim.AddPendingAction(core.NewDelayedAction(core.DelayedActionOptions{
				DoAt:     unit.Hardcast.Expires,
				Priority: core.ActionPriorityPrePull + 1,
				OnAction: func(sim *core.Simulation) {
					if !unit.Metrics.Died {
						unit.MoveDurationByHand(walk.duration, sim)
					}
				},
			}))
			return
		}
		unit.MoveDurationByHand(walk.duration, sim)
	case replayMendingCast:
		c := tl.PrayerOfMendingCasts[e.i]
		// A recast takes the charges off the holder (EV-0242); a jump already under way still lands, as logged.
		if unit := ai.units[c.Target]; unit != nil {
			ai.holder, ai.holderCharges = unit, prayerOfMendingCharges
		}
	}
}

// A hit or a heal on the holder: Prayer of Mending heals it and jumps on with a charge fewer.
func (ai *HealingReplayAI) trigger(sim *core.Simulation, unit *core.Unit) {
	if !ai.mending || unit != ai.holder || ai.holderCharges <= 0 {
		return
	}
	charges := ai.holderCharges - 1

	ai.holder, ai.holderCharges = nil, 0 // Before the heal, which lands on it again.
	if (!ai.isSim[unit] || ai.healerHit && !unit.Metrics.Died) && ai.mendingHeal > 0 {
		unit.GainHealth(sim, ai.mendingHeal*ai.healScale, ai.mendingMetrics[unit])
	}
	if charges == 0 {
		return
	}
	var inRange []*core.Unit
	for _, other := range append(append([]*core.Unit(nil), ai.dummies...), ai.sims...) {
		if other != unit && unit.WithinYards(other, ai.mendingYards) {
			inRange = append(inRange, other)
		}
	}
	if len(inRange) == 0 {
		return
	}

	// It jumps to the most injured in range: 32 of 43 logged jumps went to the lowest health percent, and every
	// one went to an injured player while one was in range. The sim healer counts as full unless it takes its
	// hits. Equal health picks at random.
	healthOf := func(u *core.Unit) float64 {
		if ai.isSim[u] && !ai.healerHit || !u.HasHealthBar() {
			return 1
		}
		return u.CurrentHealthPercent()
	}
	lowest := healthOf(inRange[0])
	for _, u := range inRange[1:] {
		lowest = min(lowest, healthOf(u))
	}
	var picks []*core.Unit
	for _, u := range inRange {
		if healthOf(u) == lowest {
			picks = append(picks, u)
		}
	}
	to := picks[int(sim.RandomFloat("Prayer of Mending jump target")*float64(len(picks)))]
	ai.jumps = append(ai.jumps, mendingJump{at: sim.CurrentTime + ai.mendingDelay, to: to, charges: charges})
	sort.SliceStable(ai.jumps, func(i, j int) bool { return ai.jumps[i].at < ai.jumps[j].at })
	if ai.target.NextRotationActionAt() > ai.jumps[0].at {
		ai.target.WaitUntil(sim, ai.jumps[0].at)
	}
}

// A hit on the sim healer from before armor and resists, so its own take their share; a shield's share comes
// off first, as it did in the log. An export without that lands the hit as logged.
func (ai *HealingReplayAI) hitHealer(sim *core.Simulation, unit *core.Unit, h *proto.HealingTimeline_Hit) {
	scale := ai.damageScale * ai.healerScale
	school := core.SpellSchool(h.School)
	if h.Unmitigated <= 0 || school == core.SpellSchoolNone {
		if h.Amount > 0 {
			spell := ai.hitSpells[core.SpellSchoolNone]
			spell.CalcAndDealDamage(sim, unit, h.Amount*scale, spell.OutcomeAlwaysHit)
		}
		return
	}
	landed := 1.0
	if h.Amount+h.Absorbed > 0 {
		landed = h.Amount / (h.Amount + h.Absorbed)
	}
	spell := ai.hitSpells[school]
	spell.CalcAndDealDamage(sim, unit, h.Unmitigated*landed*scale, spell.OutcomeAlwaysHit)
}
