package shaman

import (
	"cmp"
	"slices"

	"github.com/wowsims/forever/sim/core"
	"github.com/wowsims/forever/sim/core/spelldata"
)

// The dummy roster represents allies. Known health deficits take priority; equal deficits and
// untracked health use roster order. In a fight that places units, a jump reaches only an ally within
// chainHealJumpYards of the last one healed, and the chain ends early when none is.
func (shaman *Shaman) RegisterChainHeal() {
	dummies := shaman.Env.Raid.GetTargetDummies()
	spellData.ChainHeal.Each(func(_ int32, row *spelldata.Spell) {
		heal := row.HealEffect()
		config := shaman.healConfig(row)
		config.ApplyEffects = func(sim *core.Simulation, target *core.Unit, spell *core.Spell) {
			base := spell.DamageMultiplier
			multiplier := base * shaman.riptideChainHealMultiplier(target)
			results := make([]*core.SpellResult, 0, int(heal.ChainTargets))
			hit := func(unit *core.Unit) {
				spell.DamageMultiplier = multiplier
				results = append(results, spell.CalcHealing(sim, unit, heal.Average(), spell.OutcomeHealingCrit))
				multiplier *= float64(heal.ChainAmp)
			}
			hit(target)
			order := chainHealBounceOrder(dummies, target)
			healed := []*core.Unit{target}
			for len(results) < int(heal.ChainTargets) {
				next := nextChainHealBounce(order, healed)
				if next == nil {
					break
				}
				hit(next)
				healed = append(healed, next)
			}
			spell.DamageMultiplier = base
			for _, result := range results {
				spell.DealHealing(sim, result)
			}
		}
		// The same path as the cast, each heal held to its target's missing health.
		config.ExpectedEffectiveHealing = func(sim *core.Simulation, target *core.Unit, spell *core.Spell) float64 {
			base := spell.DamageMultiplier
			multiplier := base * shaman.riptideChainHealMultiplier(target)
			order := chainHealBounceOrder(dummies, target)
			healed := []*core.Unit{target}
			total := 0.0
			for unit := target; unit != nil; {
				spell.DamageMultiplier = multiplier
				total += min(spell.ExpectedHealing(sim, unit, heal.Average()), unit.MissingHealth())
				multiplier *= float64(heal.ChainAmp)
				if len(healed) >= int(heal.ChainTargets) {
					break
				}
				if unit = nextChainHealBounce(order, healed); unit != nil {
					healed = append(healed, unit)
				}
			}
			spell.DamageMultiplier = base
			return total
		}
		shaman.RegisterSpell(config)
	})
}

func chainHealBounceOrder(dummies []*core.TargetDummy, primary *core.Unit) []*core.TargetDummy {
	missingHealth := func(dummy *core.TargetDummy) float64 {
		if &dummy.Unit == primary || !dummy.HasHealthBar() {
			return 0
		}
		return max(0, dummy.MaxHealth()-dummy.CurrentHealth())
	}
	for _, dummy := range dummies {
		if missingHealth(dummy) > 0 {
			ordered := slices.Clone(dummies)
			slices.SortStableFunc(ordered, func(a, b *core.TargetDummy) int {
				return cmp.Compare(missingHealth(b), missingHealth(a))
			})
			return ordered
		}
	}
	return dummies
}

// Classic's jump radius for chain spells, as the community gives it; the spell data carries none.
// TODO: unverified for Forever.
const chainHealJumpYards = 12.5

// The first ally in order, not yet healed, within jump range of the last one healed.
func nextChainHealBounce(order []*core.TargetDummy, healed []*core.Unit) *core.Unit {
	last := healed[len(healed)-1]
	for _, dummy := range order {
		if !slices.Contains(healed, &dummy.Unit) && last.WithinYards(&dummy.Unit, chainHealJumpYards) {
			return &dummy.Unit
		}
	}
	return nil
}
