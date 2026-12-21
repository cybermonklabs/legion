package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/items", Auth: authAny, Versions: onlyV2,
		Resource: "items", Kind: kindReport,
		Read: readEntry{Writes: readWritesState, AsOf: asOfNoHistory,
			WriteNote: "Assigns durable owner-item IDs to the issue's live plan if an older server saved it without owner items. Saves no document version or notification."},
		Description: "The issue's owner items (including removed items) and selected Legion tasks, the latest check-in, and counts of done and dropped owner items. legion_managed means the issue or a same-project ancestor carries the legion label.",
		Handler:     s.getIssueItems,
		Shape:       routeShape{Status: http.StatusOK, Response: issueItems{}},
		CLI: []cliBinding{{Path: "items", Bind: []cliBind{
			{cliInput: cliInput{partPath, "key"}, Flag: "--issue"},
		}, Examples: []string{"items --issue ACME-1", "items --issue ACME-2"}},
			{Path: "goal read", Bind: []cliBind{
				{cliInput: cliInput{partPath, "key"}, Flag: "--issue"},
			}, Examples: []string{"goal read --issue DSP-1", "goal read --issue DSP-2"}},
		},
		Refusals: listRefusals(issueMissingRefusal),
	}
})
