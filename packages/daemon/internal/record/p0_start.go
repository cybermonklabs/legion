package record

// StartsOutsideCap says whether issue starts outside the admission cap under r, and holds its slot
// there: r starts a P0 issue outside the cap (StartsNow, MainRule's where r names no rule) and
// admission reads issue as P0 (Issue.StartsNow: the priority Dispatch resolves for it, else its own,
// and never its tree root's). Such an issue takes no slot of the cap: a P0 bound, where one is in
// force, limits how many of them hold a slot at once (SlotHolders.P0), and with none every one that
// waits only for a slot starts.
func (r SlotRule) StartsOutsideCap(issue Issue) bool {
	return r.OrMain().StartsNow && issue.StartsNow()
}

// CapCounted is how many of held the cap counts under r: the holders below P0 (SlotHolders.Capped)
// under a rule that starts a P0 issue outside the cap (StartsNow), and every holder
// (SlotHolders.Total) under one that starts none there, where a P0 holder took one of the cap's
// slots as any holder did.
func (r SlotRule) CapCounted(held SlotHolders) int {
	if r.OrMain().StartsNow {
		return held.Capped
	}
	return held.Total()
}
