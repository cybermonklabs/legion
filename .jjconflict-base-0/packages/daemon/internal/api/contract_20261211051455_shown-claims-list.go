package api

// 20261211051455 shown-claims-list: an unfiltered or paged operator claim list
// includes live claims and retired claims of open or lingering trees, not ended
// trees, so its cost follows the work the daemon still shows.
const shownClaimsListContract = 20261211051455

func init() {
	registerEntry(contractEntry{id: shownClaimsListContract, slug: "shown-claims-list"})
}
