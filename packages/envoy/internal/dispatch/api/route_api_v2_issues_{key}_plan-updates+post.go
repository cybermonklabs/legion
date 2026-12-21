package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/plan-updates", Auth: authAny, Versions: onlyV2,
		Resource: "plan-updates", Kind: kindCollection, Key: "{seq}",
		Description: "Write one quiet check-in with a note of at most 500 characters and one or more owner-item changes. Send an Idempotency-Key. Each change names the current revision and exactly one item_id or block_id. A new ask or issue wait must name a target the caller can read. A pull request wait needs a repository for which Dispatch has recorded a pull request head. A refused change writes none. The event does not notify anyone or move the document version.",
		Handler:     s.postPlanUpdate,
		Body:        requestBody{Kind: bodyJSON, Type: planUpdateInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: planUpdateResult{}},
		Scope:       scopeProject, ProjectOf: projectPathIssue,
		CLI: []cliBinding{{Path: "plan-update", Bind: []cliBind{
			{cliInput: cliInput{partPath, "key"}, Flag: "--issue"},
			{cliInput: cliInput{partBody, "note"}, Flag: "--note"},
			{cliInput: cliInput{partBody, "changes"}, Flag: "--changes-json"},
		}, Examples: []string{
			`plan-update --issue ACME-1 --note "Design started" --changes-json '[{"block_id":"design","revision":1,"state":"open"}]'`,
			`plan-update --issue ACME-2 --note "Review finished" --changes-json '[{"block_id":"review","revision":2,"state":"done","evidence_url":"https://example.com/review"}]'`,
		}}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal,
			{Condition: apicode.PlanUpdateFactsInvalid, Code: apicode.PlanUpdateInput},
			{Condition: apicode.PlanItemRunsInLegion, Code: apicode.PlanItemLegion},
			{Condition: apicode.PlanItemMoved, Code: apicode.PlanItemRevision},
			{Condition: apicode.PlanItemNotHeld, Code: apicode.PlanItemWriter},
		},
	}
})
