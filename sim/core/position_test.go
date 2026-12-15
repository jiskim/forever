package core

import (
	"testing"

	"github.com/wowsims/forever/sim/core/stats"
)

func TestWithinYards(t *testing.T) {
	a, b := &Unit{}, &Unit{}
	if !a.WithinYards(b, 1) {
		t.Error("units no fight places should always be in reach")
	}
	a.Position = Position{Placed: true}
	b.Position = Position{X: 3, Y: 4, Placed: true}
	if !a.WithinYards(b, 5) || a.WithinYards(b, 4.9) {
		t.Error("placed units 5 yards apart")
	}
}

func TestMostInjuredUnit(t *testing.T) {
	units := make([]*Unit, 3)
	for i := range units {
		units[i] = &Unit{}
		units[i].stats[stats.Health] = 1000
		units[i].EnableHealthBar()
		units[i].currentHealth = 1000
	}
	if mostInjuredUnit(units) != units[0] {
		t.Error("all at full health should pick the first")
	}
	units[2].currentHealth = 400
	units[1].currentHealth = 600
	if mostInjuredUnit(units) != units[2] {
		t.Error("expected the lowest health percent")
	}
}
