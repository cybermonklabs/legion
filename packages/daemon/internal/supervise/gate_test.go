package supervise

import "testing"

const gateRate = 8

func grant(t *testing.T, g *RefreshGate, limit int) []*RefreshCredit {
	t.Helper()
	var credits []*RefreshCredit
	for range limit {
		c := g.Admit()
		if c == nil {
			return credits
		}
		credits = append(credits, c)
	}
	t.Fatalf("the gate granted %d admissions in a row, want it to refuse one inside %d asks", len(credits), limit)
	return nil
}

func admissions(t *testing.T, g *RefreshGate, limit int) int {
	t.Helper()
	return len(grant(t, g, limit))
}

func admit(t *testing.T, g *RefreshGate) *RefreshCredit {
	t.Helper()
	c := g.Admit()
	if c == nil {
		t.Fatal("the gate refused an admission")
	}
	return c
}
