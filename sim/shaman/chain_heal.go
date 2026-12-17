package shaman

import (
	"cmp"
	"slices"

	"github.com/wowsims/forever/sim/core"
	"github.com/wowsims/forever/sim/core/spelldata"
)

// The dummy roster, the raid's other players and the shaman itself, last, represent allies. Known health deficits take priority; equal
// deficits and untracked health use roster order. In a fight that places units, a jump reaches only an ally within
// chainHealJumpYards of the last one healed, and the chain ends early when none is.
func (shaman *Shaman) RegisterChainHeal() {
	allies := shaman.Env.Raid.HealTargets(&shaman.Unit)
	if !slices.Contains(allies, &shaman.Unit) {
		allies = append(allies, &shaman.Unit)
	}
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
			order := chainHealBounceOrder(allies, target)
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
			order := chainHealBounceOrder(allies, target)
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

func chainHealBounceOrder(allies []*core.Unit, primary *core.Unit) []*core.Unit {
	missingHealth := func(ally *core.Unit) float64 {
		if ally == primary || !ally.HasHealthBar() {
			return 0
		}
		return max(0, ally.MaxHealth()-ally.CurrentHealth())
	}
	for _, ally := range allies {
		if missingHealth(ally) > 0 {
			ordered := slices.Clone(allies)
			slices.SortStableFunc(ordered, func(a, b *core.Unit) int {
				return cmp.Compare(missingHealth(b), missingHealth(a))
			})
			return ordered
		}
	}
	return allies
}

// Classic's jump radius for chain spells, as the community gives it; the spell data carries none.
// TODO: unverified for Forever.
const chainHealJumpYards = 12.5

// The first ally in order, not yet healed, within jump range of the last one healed.
func nextChainHealBounce(order []*core.Unit, healed []*core.Unit) *core.Unit {
	last := healed[len(healed)-1]
	for _, ally := range order {
		// A unit with no spot is in range of all; where the others have one, it is left out rather than let the
		// chain jump anywhere through it.
		if ally.Position.Placed != healed[0].Position.Placed {
			continue
		}
		if !slices.Contains(healed, ally) && last.WithinYards(ally, chainHealJumpYards) {
			return ally
		}
	}
	return nil
}
