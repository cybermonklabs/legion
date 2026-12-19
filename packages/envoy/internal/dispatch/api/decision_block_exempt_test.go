package api

// decisionBlockExempt names every keyed write (keyedMethod) whose request carries a person's prose
// that the decision-block rule leaves unrefused, with the reason it is left. A route here is held
// to two things by TestEveryRouteThatTakesABodyRefusesADecisionBlock
// (decision_block_route_guard_test.go): it is a route the server serves, so a renamed row cannot
// leave a reason behind pointing at nothing, and it still runs no check, so an exemption that has
// stopped being true is deleted rather than left to describe the opposite of what the handler
// does. It is declared outside that guard's file, which the race build leaves out, because the
// module files that add to it build in both.
//
// Everything that takes a `body` string is held to the check itself
// (TestEveryRouteThatTakesABodyRefusesADecisionBlock), so a writer added later is held to it
// without being named anywhere. A route whose person-facing prose rides in a member of its own
// is read by no walk, so this map is a hand-kept list there: it names the routes known to carry
// such prose unrefused, and nothing derives that list or fails when a later route joins it.
var decisionBlockExempt = map[string]string{}

// AddDecisionBlockExempt adds entries to decisionBlockExempt, each from the module file of its
// route (addToMap).
func AddDecisionBlockExempt(entries map[string]string) struct{} {
	return addToMap("decisionBlockExempt", decisionBlockExempt, entries, servedAsKeyed)
}

// reviewRouteExemption is why decisionBlockExempt leaves both review routes unrefused.
const reviewRouteExemption = "while an approval request is open this route answers it, closing the ask with answerTransition, and the decision that leaves an ask's own wording alone leaves an answer's text alone too; the same reason text reaches artifact_reviews unchecked through POST /api/v1/asks/{id}/answer (ask_transitions.go), so refusing one side would be inconsistent rather than protective. An ask block written there still draws a card nobody can answer on the approval chip, which this issue does not close"

// handoffRouteExemption is why decisionBlockExempt leaves both handoff writes unrefused.
const handoffRouteExemption = "the body is one JSON object, held to contracts.DispatchHandoffBodyMax and stored as sent with each CR LF and lone CR of its whitespace written as a line feed (handoffs.go); every reader is given its fields as JSON and none of it as Markdown, so no decision card is ever drawn from it"
