package api

// 20261231151204 actor-delete: the operator's `POST /legion/v1/operator/actors/delete` (`{issue,
// rescued}`, the operator's bearer as every operator route takes; `legion actor delete --issue KEY
// --rescued`) deletes an issue's Agent Substrate actor and its volume on the operator's word that the
// issue's work is rescued. It answers 200 `{issue, deleted: true}` once the runtime deleted the
// actor; 400 `INVALID_ACTOR_DELETE` for a body that names no issue key, and 400
// `ACTOR_DELETE_NOT_RESCUED` for one whose `rescued` is false or missing; 404 `NO_ACTOR` for an issue
// of another project than the daemon's, or one with no actor and no volume (runtime.ErrNoActor), as
// for a key typed wrong; 409 `ACTOR_HELD`, naming
// the keys, while the actor holds a saved report with no final answer or a saved request it cannot
// read, or its list of them cannot be read (runtime.ActorHeldError), and the actor and its volume
// stay; 501 `ACTOR_DELETE_UNSUPPORTED` from a daemon whose runtime runs no actors
// (runtime.ActorDeleter); and 500 `ACTOR_DELETE_FAILED` when the delete itself fails. The route
// answers the `legion` command, which is built from the daemon's own commit, so its body is no row of
// answers.go's Answers, as the operator's other routes are none. No other route, request field or
// answer key moves; TestOperatorActorDeleteAnswers holds it.
const actorDeleteContract = 20261231151204

func init() {
	registerEntry(contractEntry{id: actorDeleteContract, slug: "actor-delete"})
}
