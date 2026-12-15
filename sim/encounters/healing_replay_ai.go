package encounters

import (
	"sort"
	"time"

	"github.com/wowsims/forever/sim/core"
	"github.com/wowsims/forever/sim/core/proto"
	"github.com/wowsims/forever/sim/core/stats"
)

// Plays a logged fight back on the target dummies: each logged player but the one the sim heals for becomes a
// dummy with its logged health, hits, heals from everyone else and spot over time. The sim's healer follows the
// replaced player's spots. Prayer of Mending is simulated rather than replayed, since its procs answer heals and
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
	kind int // replayHit, replayHeal, replaySpot or replayMendingCast
	i    int // Index into the timeline's list of that kind.
}

const (
	replaySpot = iota // Spots first at a shared time, so a jump at that time reads them.
	replayMendingCast
	replayHit
	replayHeal
)

type mendingJump struct {
	at      time.Duration
	to      *core.Unit
	charges int
}

type HealingReplayAI struct {
	target   *core.Target
	timeline *proto.HealingTimeline
	healer   *core.Unit
	units    map[int32]*core.Unit // Logged player id to its dummy, or to the healer for the replaced player.
	dummies  []*core.Unit
	metrics  map[*core.Unit]map[int32]*core.ResourceMetrics
	events   []replayEvent

	damageScale, healScale float64
	mending                bool
	mendingYards           float64
	mendingDelay           time.Duration
	mendingHeal            float64 // The average logged proc, overheal included.
	mendingMetrics         map[*core.Unit]*core.ResourceMetrics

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

	env := target.Env
	env.EffectiveHealingOnly = true
	ai.timeline = config.HealingTimeline
	if ai.timeline == nil {
		return
	}
	tl := ai.timeline
	for _, party := range env.Raid.Parties {
		for _, player := range party.Players {
			if _, isDummy := player.(*core.TargetDummy); !isDummy && ai.healer == nil {
				ai.healer = &player.GetCharacter().Unit
			}
		}
	}
	ai.units = map[int32]*core.Unit{tl.ReplacedPlayer: ai.healer}
	dummies := env.Raid.GetTargetDummies()
	players := append([]*proto.HealingTimeline_Player(nil), tl.Players...)
	sort.Slice(players, func(i, j int) bool { return players[i].Id < players[j].Id })
	for _, p := range players {
		if p.Id == tl.ReplacedPlayer || len(ai.dummies) == len(dummies) {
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
		// Heals on the replaced player still set off a Prayer of Mending it holds; the sim healer's health is not replayed.
		if unit := ai.units[h.Target]; unit != nil && h.Source != tl.ReplacedPlayer {
			if unit != ai.healer {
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
	if ai.mending {
		for i, c := range tl.PrayerOfMendingCasts {
			add(c.T, replayMendingCast, i)
		}
	}
	sort.SliceStable(ai.events, func(i, j int) bool {
		if ai.events[i].t != ai.events[j].t {
			return ai.events[i].t < ai.events[j].t
		}
		return ai.events[i].kind < ai.events[j].kind
	})
}

func (ai *HealingReplayAI) Reset(_ *core.Simulation) {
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
		if unit != ai.healer && unit.CurrentHealth() > 0 {
			unit.RemoveHealth(sim, min(h.Amount*ai.damageScale, unit.CurrentHealth()))
		}
		ai.trigger(sim, unit) // A hit with all of it absorbed still counts as taken.
	case replayHeal:
		h := tl.Heals[e.i]
		unit := ai.units[h.Target]
		if amount := (h.Amount + h.Overheal) * ai.healScale; amount > 0 && unit != ai.healer {
			unit.GainHealth(sim, amount, ai.metrics[unit][h.Ability])
		}
		ai.trigger(sim, unit)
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
	if unit != ai.healer && ai.mendingHeal > 0 {
		unit.GainHealth(sim, ai.mendingHeal*ai.healScale, ai.mendingMetrics[unit])
	}
	if charges == 0 {
		return
	}
	var inRange []*core.Unit
	for _, other := range append(ai.dummies, ai.healer) {
		if other != unit && unit.WithinYards(other, ai.mendingYards) {
			inRange = append(inRange, other)
		}
	}
	if len(inRange) == 0 {
		return
	}

	// It jumps to the most injured in range: 32 of 43 logged jumps went to the lowest health percent, and every
	// one went to an injured player while one was in range. The sim healer's health is not replayed, so it counts
	// as full. Equal health picks at random.
	healthOf := func(u *core.Unit) float64 {
		if u == ai.healer || !u.HasHealthBar() {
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
