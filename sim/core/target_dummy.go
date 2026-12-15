package core

import (
	"fmt"

	"github.com/wowsims/forever/sim/core/proto"
	"github.com/wowsims/forever/sim/core/stats"
)

type TargetDummy struct {
	Character
}

func NewTargetDummy(dummyIndex int, party *Party, partyIndex int) *TargetDummy {
	name := fmt.Sprintf("Target Dummy %d", dummyIndex+1)
	td := &TargetDummy{
		Character: Character{
			Unit: Unit{
				Type:        PlayerUnit,
				Index:       int32(party.Index*5 + partyIndex),
				Level:       CharacterLevel,
				PseudoStats: stats.NewPseudoStats(),
				auraTracker: newAuraTracker(),
				Metrics:     NewUnitMetrics(),

				StatDependencyManager: stats.NewStatDependencyManager(),
				ReactionTime:          NeverExpires,
			},
			Name:       name,
			Party:      party,
			PartyIndex: partyIndex,
			baseStats: stats.Stats{
				stats.Health: 10000,
			},
		},
	}

	td.Label = fmt.Sprintf("%s (#%d)", td.Name, td.Index+1)
	td.GCD = td.NewTimer()
	td.RotationTimer = td.NewTimer()

	return td
}

// Sets the dummy's health pool and gives it a health bar, before the environment initializes. A dummy
// takes no character effects, so its stats are set as well as its base stats.
func (td *TargetDummy) EnableHealth(maxHealth float64) {
	td.baseStats[stats.Health] = maxHealth
	td.stats[stats.Health] = maxHealth
	td.EnableHealthBar()
}

func (td *TargetDummy) GetCharacter() *Character {
	return &td.Character
}
func (td *TargetDummy) AddRaidBuffs(raidBuffs *proto.RaidBuffs)    {}
func (td *TargetDummy) AddPartyBuffs(partyBuffs *proto.PartyBuffs) {}
func (td *TargetDummy) ApplyTalents()                              {}
func (td *TargetDummy) Initialize()                                {}
func (td *TargetDummy) Reset(sim *Simulation)                      {}
func (td *TargetDummy) ExecuteCustomRotation(sim *Simulation)      {}
func (td *TargetDummy) OnEncounterStart(sim *Simulation)           {}
