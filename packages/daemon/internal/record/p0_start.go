package record

func (r SlotRule) StartsOutsideCap(issue Issue) bool {
	return r.OrMain().StartsNow && issue.StartsNow()
}

func (r SlotRule) CapCounted(held SlotHolders) int {
	if r.OrMain().StartsNow {
		return held.Capped
	}
	return held.Total()
}
