package api

// 20261225041832 private-name-rules-removed: the leak guard runs no private-name rules, so
// `GET /legion/v1/state` (both full and observed views) and new state stream boot events omit
// `settings.private_name_rules_file`, and `POST /legion/v1/repositories/visibility`, which only
// the guard's kept visibility read for those rules called, answers 410 ROUTE_REMOVED. It reads no
// body and has no success answer; an older guard that calls it reads the visibility itself, as it
// does when the daemon does not answer. The key was already optional, so no older contract
// restores it and the API floor does not change. Stored boot events are not rewritten. The loader
// takes `private_name_rules_file` as a key that changes nothing and warns of it, and of
// `LEGION_PRIVATE_NAME_RULES_FILE` in the daemon's environment.
const privateNameRulesRemovedContract = 20261225041832

func init() {
	registerEntry(contractEntry{
		id: privateNameRulesRemovedContract, slug: "private-name-rules-removed",
		removedRoutes: map[string]int{"POST /legion/v1/repositories/visibility": privateNameRulesRemovedContract},
	})
}
