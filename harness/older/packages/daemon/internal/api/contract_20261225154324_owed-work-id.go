package api

// 20261225154324 owed-work-id: the answer of `POST /legion/v1/claims/owed` (`api.OwedResponse`)
// gains `workId`, a nonempty string that names the work the claim owes now. The daemon takes it
// from the same selection that sets `owes` and `work` (owedOf, `api/owed.go`), so one answer never
// pairs one work with another work's id. Every answer for the same work carries the same id, and
// work that replaces it under the same `work` text carries another id. An answer that owes nothing
// carries no `workId`. `packages/contracts/src/legion-api.ts` mirrors the key as
// `LegionOwedResponse.workId` and refuses it beside `owes: false`. Older callers receive no new key:
// the owed answer stays an identity answer of the repository-correction entry, and shapeAnswer's
// owed case, which it reads before the identity answers, takes `workId` off a caller below this
// entry. No existing field or value is removed, and no route or request moves.
const owedWorkIdContract = 20261225154324

func init() {
	registerEntry(contractEntry{id: owedWorkIdContract, slug: "owed-work-id"})
}
