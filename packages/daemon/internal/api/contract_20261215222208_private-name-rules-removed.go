package api

// 20261215222208 private-name-rules-removed: the daemon names no private-name rule file any more,
// so `GET /legion/v1/state`'s `settings` carries no `private_name_rules_file`, and no launch carries
// the launch secret LEGION_PRIVATE_NAME_RULES or tells a role LEGION_PRIVATE_NAME_RULES_FILE. The
// key was optional, absent where the deployment named no file, so a caller of any earlier entry
// reads a state without it as it read a deployment that named none, and a worker of an earlier
// release launched by this daemon runs no private-name rule, as under a deployment that named none.
// `POST /legion/v1/repositories/visibility` is removed too: the leak guard's keep of visibility
// answers, which read the daemon's, was its one caller, and the guard keeps none now, since it
// reads no destination's visibility to decide a write; the shared check's own visibility read goes
// to GitHub through the `legion gh` that runs it. The route answers every call 410 ROUTE_REMOVED
// (removedRepositoryVisibility), which an older guard reads as no shared answer and then reads
// GitHub itself, so DaemonAPIFloor does not move.
const privateNameRulesRemovedContract = 20261215222208

func init() {
	registerEntry(contractEntry{
		id: privateNameRulesRemovedContract, slug: "private-name-rules-removed",
		removedRoutes: map[string]int{"POST /legion/v1/repositories/visibility": privateNameRulesRemovedContract},
	})
}
