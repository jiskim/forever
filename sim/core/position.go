package core

import "math"

// A spot on the floor in yards. Only a fight that places units sets one; Placed is false everywhere else.
type Position struct {
	X, Y   float64
	Placed bool
}

// Whether the unit stands within yards of other. A unit no fight places is always in reach, as before positions.
func (unit *Unit) WithinYards(other *Unit, yards float64) bool {
	if !unit.Position.Placed || !other.Position.Placed {
		return true
	}
	return math.Hypot(unit.Position.X-other.Position.X, unit.Position.Y-other.Position.Y) <= yards
}
