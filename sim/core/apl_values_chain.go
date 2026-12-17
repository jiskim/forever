package core

import (
	"fmt"
	"slices"

	"github.com/wowsims/forever/sim/core/proto"
)

// How many players a chain heal on the target would reach with at least a set health missing, for rotations that
// choose between a chain heal and a single-target heal.
type APLValueInjuredInChainRange struct {
	DefaultAPLValueImpl
	target     UnitReference
	dummies    []*Unit
	maxTargets int
	jumpYards  float64
	minMissing float64
}

func (rot *APLRotation) newValueInjuredInChainRange(config *proto.APLValueInjuredInChainRange, uuid *proto.UUID) APLValue {
	if len(rot.unit.Env.Raid.GetTargetDummies()) == 0 {
		rot.ValidationMessageByUUID(uuid, proto.LogLevel_Warning, "No target dummy for a chain to reach")
		return nil
	}
	// The other players and the caster too, after the dummies, as Chain Heal bounces onto them.
	dummies := rot.unit.Env.Raid.HealTargets(rot.unit)
	if !slices.Contains(dummies, rot.unit) {
		dummies = append(dummies, rot.unit)
	}
	maxTargets := int(config.MaxTargets)
	if maxTargets <= 0 {
		maxTargets = 3
	}
	jumpYards := config.JumpYards
	if jumpYards <= 0 {
		jumpYards = 12.5
	}
	return &APLValueInjuredInChainRange{
		target:     rot.GetTargetUnit(config.TargetUnit),
		dummies:    dummies,
		maxTargets: maxTargets,
		jumpYards:  jumpYards,
		minMissing: max(0, config.MinMissing),
	}
}

func (value *APLValueInjuredInChainRange) Type() proto.APLValueType {
	return proto.APLValueType_ValueTypeInt
}

// Health missing, or every bit of it for a player whose health is not tracked.
func chainMissingHealth(unit *Unit) float64 {
	if !unit.HasHealthBar() || unit.MaxHealth() <= 0 {
		return untrackedMissingHealth
	}
	return unit.MaxHealth() - unit.CurrentHealth()
}

// A player whose health is not tracked counts as missing all of it.
const untrackedMissingHealth = 1e300

func (value *APLValueInjuredInChainRange) GetInt(_ *Simulation) int32 {
	target := value.target.Get()
	if target == nil {
		return 0
	}
	reached := []*Unit{target}
	for len(reached) < value.maxTargets {
		last := reached[len(reached)-1]
		var next *Unit
		for _, unit := range value.dummies {
			// A unit with no spot, like an unplaced caster, stays out of a chain among placed ones.
			if unit.Position.Placed != target.Position.Placed || slices.Contains(reached, unit) || !last.WithinYards(unit, value.jumpYards) {
				continue
			}
			if next == nil || chainMissingHealth(unit) > chainMissingHealth(next) {
				next = unit
			}
		}
		if next == nil {
			break
		}
		reached = append(reached, next)
	}
	count := int32(0)
	for _, unit := range reached {
		if missing := chainMissingHealth(unit); missing > 0 && missing >= value.minMissing {
			count++
		}
	}
	return count
}

func (value *APLValueInjuredInChainRange) String() string {
	return fmt.Sprintf("Injured In Chain Range(%d targets, %.1f yd, %.0f missing)", value.maxTargets, value.jumpYards, value.minMissing)
}
