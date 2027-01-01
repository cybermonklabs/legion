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

func TestTheRefreshGateGrantsTheRateAndNoMoreUntilACreditComesBack(t *testing.T) {
	t.Parallel()
	g := NewRefreshGate(gateRate)
	credits := make([]*RefreshCredit, gateRate)
	for i := range gateRate {
		credits[i] = admit(t, g)
	}
	if g.Admit() != nil {
		t.Fatalf("a %dth admission was granted, want the lane held to %d", gateRate+1, gateRate)
	}
	credits[0].Release()
	c := admit(t, g)
	if g.Admit() != nil {
		t.Fatal("a second admission after one release was granted")
	}
	c.Release()
	for _, c := range credits[1:] {
		c.Release()
	}
	credits[0].Release()
	if granted := admissions(t, g, gateRate+1); granted != gateRate {
		t.Fatalf("got %d admissions after every credit came back, want %d", granted, gateRate)
	}
}

func TestWithNoPacingTheRefreshGateGrantsEveryRefresh(t *testing.T) {
	t.Parallel()
	for _, rate := range []int{0, -1} {
		g := NewRefreshGate(rate)
		for i := range gateRate * 4 {
			if g.Admit() == nil {
				t.Fatalf("admission %d at rate %d refused", i+1, rate)
			}
		}
		g.Correct(gateRate * 4)
		if g.held != 0 || len(g.out) != 0 {
			t.Fatalf("at rate %d the gate holds %d with %d credits out, want neither counted", rate, g.held, len(g.out))
		}
		for i := range gateRate * 4 {
			if g.Admit() == nil {
				t.Fatalf("admission %d at rate %d after a correction refused", i+1, rate)
			}
		}
		g.Admit().Release()
		if g.Admit() == nil {
			t.Fatalf("an admission at rate %d after a release refused", rate)
		}
	}
}

func TestTheRefreshGateCorrectsTheHeldCountFromTheWakesWaiting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		admit   int
		release int
		waiting int
		held    int
	}{
		{name: "a reading that sees every credit's wake is the count", admit: 5, waiting: 5, held: 5},
		{name: "a reading that sees none of the credits out is floored at them", admit: 5, waiting: 0, held: 5},
		{name: "a credit given back is no floor", admit: 5, release: 5, waiting: 0, held: 0},
		{name: "the floor is the credits still out", admit: 5, release: 2, waiting: 0, held: 3},
		{name: "a reading above the credits out is taken as it stands", admit: 3, waiting: 6, held: 6},
		{name: "a wake a view still shows after its credit came back is counted", admit: 0, waiting: 2, held: 2},
		{name: "a lane whose credits are all back is given its whole share again", admit: 0, waiting: 0, held: 0},
		{name: "a gate whose whole share is out keeps it", admit: gateRate, waiting: 2, held: gateRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewRefreshGate(gateRate)
			credits := make([]*RefreshCredit, tc.admit)
			for i := range tc.admit {
				credits[i] = admit(t, g)
			}
			for i := range tc.release {
				credits[i].Release()
			}
			g.Correct(tc.waiting)
			if g.held != tc.held {
				t.Fatalf("the gate holds %d after a correction from %d waiting with %d granted and %d back, want %d",
					g.held, tc.waiting, tc.admit, tc.release, tc.held)
			}
			want := max(gateRate-tc.held, 0)
			if granted := admissions(t, g, gateRate+1); granted != want {
				t.Fatalf("the gate granted %d admissions after that correction, want %d: %d of %d credits held",
					granted, want, tc.held, gateRate)
			}
		})
	}
}

func TestTheRefreshGateGivesItsWholeShareBackAtTheNextSweep(t *testing.T) {
	t.Parallel()
	g := NewRefreshGate(gateRate)
	for sweep := 1; sweep <= 3; sweep++ {
		g.Correct(0)
		credits := grant(t, g, gateRate+1)
		if len(credits) != gateRate {
			t.Fatalf("the gate granted %d admissions at sweep %d, want the rate, %d", len(credits), sweep, gateRate)
		}
		for _, c := range credits {
			c.Release()
		}
	}
}

func TestTwoCorrectionsInOneWindowKeepTheCreditsOutAsTheFloor(t *testing.T) {
	t.Parallel()
	g := NewRefreshGate(gateRate)
	credits := make([]*RefreshCredit, gateRate)
	for i := range gateRate {
		credits[i] = admit(t, g)
	}
	g.Correct(1)
	if got := admissions(t, g, gateRate+1); got != 0 {
		t.Fatalf("the gate granted %d after a correction reading one wake with %d credits out, want 0", got, gateRate)
	}
	credits[1].Release()
	credits[2].Release()
	g.Correct(1)
	if got := admissions(t, g, gateRate+1); got != 2 {
		t.Fatalf("the gate granted %d after a second correction reading one wake with %d credits out, want 2", got, gateRate-2)
	}
}

func TestACreditWhoseTurnIsRunningStaysCountedThroughACorrection(t *testing.T) {
	t.Parallel()
	g := NewRefreshGate(gateRate)
	running := admit(t, g)
	g.Correct(0)
	if got := admissions(t, g, gateRate+1); got != gateRate-1 {
		t.Fatalf("the gate granted %d with one credit's turn running and no wake of it waiting, want %d", got, gateRate-1)
	}
	running.Release()
}

func TestACreditReleasedTwiceComesBackOnce(t *testing.T) {
	t.Parallel()
	g := NewRefreshGate(gateRate)
	kept := admit(t, g)
	c := admit(t, g)
	c.Release()
	c.Release()
	if g.held != 1 || len(g.out) != 1 {
		t.Fatalf("the gate holds %d with %d out after one credit released twice and one kept, want 1 and 1", g.held, len(g.out))
	}
	g.Correct(0)
	if g.held != 1 || len(g.out) != 1 {
		t.Fatalf("the gate holds %d with %d out after a correction, with one credit released twice and one kept, want 1 and 1", g.held, len(g.out))
	}
	kept.Release()
	if got := admissions(t, g, gateRate+1); got != gateRate {
		t.Fatalf("the gate granted %d once both credits were back, want %d", got, gateRate)
	}
}

func TestACreditStillInItsPostIsKeptByEveryCorrection(t *testing.T) {
	t.Parallel()
	g := NewRefreshGate(gateRate)
	posted := admit(t, g)
	for sweep := 1; sweep <= 3; sweep++ {
		g.Correct(0)
		if g.held != 1 || len(g.out) != 1 {
			t.Fatalf("the gate holds %d with %d out after correction %d over a credit still in its post, want 1 and 1",
				g.held, len(g.out), sweep)
		}
	}
	posted.Release()
	if got := admissions(t, g, gateRate+1); got != gateRate {
		t.Fatalf("the gate granted %d once the post's credit was back, want %d", got, gateRate)
	}
}
