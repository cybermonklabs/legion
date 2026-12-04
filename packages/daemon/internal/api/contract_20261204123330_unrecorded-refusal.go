package api

// 20261204123330 unrecorded-refusal: INFRA-4112 -- a claim as the operator routes answer it
// (api.OperatorClaim: `GET /legion/v1/operator/claims` and every operator route that answers a
// claim) gains `unrecordedRefusal`, `{since, attempts, error}`, while a fact of a launch of the
// claim that its issue's pod refused (runtime.PodRefusal: the pod's launcher of the claim's slot
// was built before the credential wait or before role-init by the start's role) has not been taken
// by the daemon's store: the refusal's report, which tells the issue and the controller and queues
// the claim's start, or its re-check
// at the end of a start row (supervise.Claim.UnrecordedRefusal). `since` is when the oldest such
// fact's first try failed, `attempts` how many of its tries have failed, and `error` its last
// try's error; the key is absent while no such fact fails. `legion claims list` prints it as the
// cause word `refusal-unrecorded` where the claim carries no failure record. Why: the daemon tries
// such a fact again for as long as it fails and the refusal it names stands, and until one is
// taken the claim's start is not queued, and where the failing fact is the report, the issue and
// the controller are told nothing; the store never writes the mark, so the operator routes, which
// read the live machine, are the one surface that can say why such a claim stays suspended. No
// plugin parses an operator claim answer (answers.go's Answers), and no shape of the state, of the
// record or of a request moves, so the entry adds no row to any table.
//
// unrecordedRefusalContract is this entry's id, never a contract number: each build numbers the
// entry by its place in main's merge order (entryNumber).
const unrecordedRefusalContract = 20261204123330

func init() {
	registerEntry(contractEntry{id: unrecordedRefusalContract, slug: "unrecorded-refusal"})
}
