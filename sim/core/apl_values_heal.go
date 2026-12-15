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
