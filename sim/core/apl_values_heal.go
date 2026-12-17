package core

import (
	"fmt"
	"time"

	"github.com/wowsims/forever/sim/core/proto"
)

// The healing a heal would land on the target now, overheal left out, per cast, per second of casting or per mana:
// for rotations that pick the heal that does the most good.
type APLValueSpellEffectiveHeal struct {
	DefaultAPLValueImpl
	spell     *Spell
	targetRef UnitReference
	perSecond bool
	perMana   bool
}

func (rot *APLRotation) newValueSpellEffectiveHeal(config *proto.APLValueSpellEffectiveHeal, uuid *proto.UUID) APLValue {
	spell := rot.GetAPLSpell(config.SpellId)
	if spell == nil {
		return nil
	}
	if spell.expectedEffectiveHealing == nil {
		rot.ValidationMessageByUUID(uuid, proto.LogLevel_Warning, "%s states no effective heal", spell.ActionID)
		return nil
	}
	return &APLValueSpellEffectiveHeal{spell: spell, targetRef: rot.GetTargetUnit(config.TargetUnit), perSecond: config.PerSecond, perMana: config.PerMana}
}

func (value *APLValueSpellEffectiveHeal) Type() proto.APLValueType {
	return proto.APLValueType_ValueTypeFloat
}

func (value *APLValueSpellEffectiveHeal) GetFloat(sim *Simulation) float64 {
	target := value.targetRef.Get()
	if target == nil {
		return 0
	}
	spell := value.spell
	healing := spell.expectedEffectiveHealing(sim, target, spell)
	switch {
	case value.perMana:
		if spell.Cost == nil || spell.Cost.GetCurrentCost() <= 0 {
			return healing
		}
		return healing / spell.Cost.GetCurrentCost()
	case value.perSecond:
		cast := spell.DefaultCast.CastTime
		if !spell.IgnoreHaste {
			cast = spell.CastTime().Round(time.Millisecond)
		}
		cast = max(cast, spell.hastedGCD(spell.DefaultCast.GCD))
		if cast <= 0 {
			return healing
		}
		return healing / cast.Seconds()
	}
	return healing
}

func (value *APLValueSpellEffectiveHeal) String() string {
	rate := "per cast"
	if value.perMana {
		rate = "per mana"
	} else if value.perSecond {
		rate = "per second"
	}
	return fmt.Sprintf("Effective Heal(%s, %s)", value.spell.ActionID, rate)
}

// How long until Spirit mana regen resumes, so a rotation can let the five-second rule run out on purpose.
type APLValueFiveSecondRuleRemaining struct {
	DefaultAPLValueImpl
	unit *Unit
}

func (value *APLValueFiveSecondRuleRemaining) Type() proto.APLValueType {
	return proto.APLValueType_ValueTypeDuration
}

func (value *APLValueFiveSecondRuleRemaining) GetDuration(sim *Simulation) time.Duration {
	return max(0, value.unit.PseudoStats.FiveSecondRuleRefreshTime-sim.CurrentTime)
}

func (value *APLValueFiveSecondRuleRemaining) String() string {
	return "Five Second Rule Remaining"
}

// The heals the raid's other players are casting on a unit, or the unit's missing health less them.
type APLValueIncomingHeal struct {
	DefaultAPLValueImpl
	unit       *Unit
	target     UnitReference
	netMissing bool
}

func (rot *APLRotation) newValueIncomingHeal(config *proto.APLValueIncomingHeal, uuid *proto.UUID) APLValue {
	target := rot.GetTargetUnit(config.TargetUnit)
	if target.Get() == nil {
		return nil
	}
	return &APLValueIncomingHeal{unit: rot.unit, target: target, netMissing: config.NetMissing}
}

func (value *APLValueIncomingHeal) Type() proto.APLValueType {
	return proto.APLValueType_ValueTypeFloat
}

func (value *APLValueIncomingHeal) GetFloat(sim *Simulation) float64 {
	target := value.target.Get()
	incoming := IncomingHeal(sim, target, value.unit)
	if !value.netMissing {
		return incoming
	}
	if !target.HasHealthBar() {
		return 0
	}
	return max(0, target.MaxHealth()-target.CurrentHealth()-incoming)
}

func (value *APLValueIncomingHeal) String() string {
	if value.netMissing {
		return fmt.Sprintf("Missing Health Less Incoming Heals(%s)", value.target.String())
	}
	return fmt.Sprintf("Incoming Heal(%s)", value.target.String())
}

// What the raid's players but self are casting on target: each heal under way counts its expected heal, or the
// spell's average direct heal so far where it states none.
func IncomingHeal(sim *Simulation, target *Unit, self *Unit) float64 {
	if target == nil {
		return 0
	}
	var total float64
	for _, unit := range target.Env.Raid.AllPlayerUnits {
		cast := unit.Hardcast
		spell := cast.spell
		if unit == self || cast.Target != target || cast.Expires <= sim.CurrentTime || spell == nil || spell.ProcMask&ProcMaskSpellHealing == 0 {
			continue
		}
		switch {
		case spell.expectedEffectiveHealing != nil:
			total += spell.expectedEffectiveHealing(sim, target, spell)
		case spell.directHealCount > 0:
			total += spell.directHealTotal / spell.directHealCount
		}
	}
	return total
}
