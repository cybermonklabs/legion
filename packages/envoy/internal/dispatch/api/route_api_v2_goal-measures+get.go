package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/goal-measures", Auth: authAny, Versions: onlyV2,
		Resource: "goal-measures", Kind: kindReport, Read: readNoHistory, CrossProject: true,
		Description: "Lists removals, late waits, unconfirmed drops, hand-offs, early local ends and owner items open at a goal's end. " +
			"From (inclusive) and to (exclusive) are increasing RFC3339 UTC times. An optional issue key and repeatable project keys narrow the report. " +
			"The report leaves out issues the caller cannot read. A named issue or project the caller cannot read answers as missing. " +
			"A check wake is late once an hour elapses without a write by the item holder. Removals include their later disposition even when it falls after the window.",
		Handler: s.getGoalMeasures,
		Query:   goalMeasuresQuery{},
		Shape:   routeShape{Status: http.StatusOK, Response: goalMeasuresReport{}},
		CLI: []cliBinding{{Path: "goal-measures", Bind: []cliBind{
			{cliInput: cliInput{partQuery, "from"}, Flag: "--from"},
			{cliInput: cliInput{partQuery, "to"}, Flag: "--to"},
			{cliInput: cliInput{partQuery, "issue"}, Flag: "--issue"},
			{cliInput: cliInput{partQuery, "project"}, Flag: "--project"},
		}, Examples: []string{
			"goal-measures --from 2026-01-01T00:00:00Z --to 2026-01-02T00:00:00Z --issue DSP-1",
			"goal-measures --from 2026-01-01T00:00:00Z --to 2026-01-02T00:00:00Z --project DSP",
		}}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, projectMissingRefusal,
			{Condition: apicode.GoalMeasuresWindowInvalid, Code: apicode.InvalidQuery},
		},
	}
})
