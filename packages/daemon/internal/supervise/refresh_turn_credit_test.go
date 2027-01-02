package supervise

import "testing"

func freeCredits(gate *RefreshGate) int {
	var granted []*RefreshCredit
	for len(granted) <= wakeRate {
		c := gate.Admit()
		if c == nil {
			break
		}
		granted = append(granted, c)
	}
	for _, c := range granted {
		c.Release()
	}
	return len(granted)
}
