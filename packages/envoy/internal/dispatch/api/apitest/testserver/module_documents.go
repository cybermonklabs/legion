//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/artifacts/{id}/_test/compaction-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/compaction-pauses/after-fold?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/_test/room-faults": {Target: "/api/v1/artifacts/_test/room-faults",
		FromMemory: apitest.TestHookRead},
	"GET /api/v1/artifacts/_test/rooms": {Target: "/api/v1/artifacts/_test/rooms", FromMemory: apitest.TestHookRead},
	"GET /api/v1/artifacts/_test/schema-rechecks": {Target: "/api/v1/artifacts/_test/schema-rechecks",
		FromMemory: apitest.TestHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/ask-attributes": {Target: "/api/v1/artifacts/$spec/_test/ask-attributes",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/room-counters": {Target: "/api/v1/artifacts/$spec/_test/room-counters",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/hold-verdicts": {Target: "/api/v1/artifacts/$spec/_test/hold-verdicts",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/yjs-state": {Target: "/api/v1/artifacts/$spec/_test/yjs-state",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/live-write-pauses/after-commit?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/socket-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/socket-pauses/before-token?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/write-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/write-pauses/after-read?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/issues/_test/task-progress-worker": {Target: "/api/v1/issues/_test/task-progress-worker",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v2/agents/{session_id}/artifacts":        {Target: "/api/v2/agents/$session/artifacts", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/artifacts/{id}/versions":              {Target: "/api/v2/artifacts/$notes/versions", Statement: apitest.StatementOf(`\bfrom\s+artifact_versions\s+v\s+where\b`)},
	"GET /api/v2/issues/{key}/artifacts":               {Target: "/api/v2/issues/$issue/artifacts?include=text,blocks&limit=10", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/projects/{key}/artifacts":             {Target: "/api/v2/projects/$project/artifacts?include=text,blocks&limit=10", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/agents/{session_id}/listed-artifacts": {Target: "/api/v2/agents/$session/listed-artifacts", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/issues/{key}/listed-artifacts":        {Target: "/api/v2/issues/$issue/listed-artifacts?include=text,blocks&limit=10", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/listed-artifacts":                     {Target: "/api/v2/listed-artifacts?ids=$spec,$notes,$guide&include=text,blocks", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/projects/{key}/listed-artifacts":      {Target: "/api/v2/projects/$project/listed-artifacts?include=text,blocks&limit=10", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+where\b`)},
	"GET /api/v2/definitions/{id}":                     {Target: "/api/v2/definitions/$definition", Statement: apitest.StatementOf(`\bfrom\s+definitions\s+where\s+id\b`)},
	"GET /api/v2/definitions/{id}/stream":              {Target: "/api/v2/definitions/$definition/stream", Statement: apitest.StatementOf(`\bfrom\s+definitions\s+where\s+id\b`)},
	"GET /api/v2/me/definitions":                       {Target: "/api/v2/me/definitions", Statement: apitest.StatementOf(`\bfrom\s+definitions\s+where\s+person\b`)},
	"GET /api/v2/words":                                {Target: "/api/v2/words?reader=$person", Statement: apitest.StatementOf(`\bfrom\s+word_questions\s+q\b`)},
	"GET /api/v2/me/reviews":                           {Target: "/api/v2/me/reviews", Statement: apitest.StatementOf(`\bfrom\s+artifact_reviews\s+review\b`)},
	"GET /api/v2/block-schema":                         {Target: "/api/v2/block-schema", FromMemory: "the block schema is a constant of the document package"},
	"GET /api/v2/schema":                               {Target: "/api/v2/schema", Statement: apitest.StatementOf(`\bfrom\s+graph_nodes\s+catalogued\b`)},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/artifacts/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/artifacts/" + w.notes},
			{Target: "/api/v2/artifacts/" + w.spec + "?include=text,blocks"},
			{Target: "/api/v2/artifacts/" + w.handbook + "?include=blocks"},
			{Target: "/api/v2/artifacts/" + w.notes + "?version=2&include=text"},
			{Target: "/api/v2/artifacts/" + w.notes + "?version=2&include=blocks,task_identities"},
			{Target: "/api/v2/artifacts/" + w.notes + "?version=3", Missing: true},
			{Target: "/api/v2/artifacts/" + w.Removed, Removed: true},
		}
	}},
	{Route: "GET /api/v2/artifacts/{id}/versions", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/artifacts/" + w.notes + "/versions"},
			{Target: "/api/v2/artifacts/" + w.spec + "/versions?sort=-number"},
			{Target: "/api/v2/artifacts/" + w.Removed + "/versions", Removed: true},
		}
	}},
	{Route: "GET /api/v2/issues/{key}/artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/artifacts"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?include=blocks"}, {Target: list + "?include_deleted=true&slug=" + w.notesSlug}, {Target: list + "?limit=2&offset=1"}}
	}, Window: apitest.PageWindow},
	{Route: "GET /api/v2/projects/{key}/artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/projects/" + apitest.AsOfProject + "/artifacts"
		return []apitest.AsOfRead{
			{Target: list}, {Target: list + "?issue=none&include=blocks&slug=" + w.handbookSlug},
			{Target: list + "?include_deleted=true"}, {Target: list + "?limit=1&offset=1"},
		}
	}, Window: apitest.PageWindow},
	{Route: "GET /api/v2/issues/{key}/listed-artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/listed-artifacts"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?include=blocks"}}
	}, Window: apitest.WholeListWindow},
	{Route: "GET /api/v2/projects/{key}/listed-artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		const list = "/api/v2/projects/" + apitest.AsOfProject + "/listed-artifacts"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?issue_specs=false&include_deleted=true"}, {Target: list + "?issue=none&slug=" + w.handbookSlug}}
	}, Window: apitest.WholeListWindow},
	{Route: "GET /api/v2/agents/{session_id}/listed-artifacts", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v2/agents/" + apitest.AsOfAgentSession + "/listed-artifacts?slug=" + w.uploadSlug
	})},
	{Route: "GET /api/v2/listed-artifacts", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v2/listed-artifacts?ids=" + w.notes + "," + w.handbook + "," + w.Removed
	}), Window: apitest.WholeListWindow},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":               {From: "GET /api/v1/artifacts/{id}/blocks/{block_id}"},
	"GET /api/v2/artifacts/{id}/events":                          {From: "GET /api/v1/artifacts/{id}/events"},
	"GET /api/v2/artifacts/{id}/reviews":                         {From: "GET /api/v1/artifacts/{id}/reviews"},
	"GET /api/v2/artifacts/{id}/spec-form":                       {From: "GET /api/v1/artifacts/{id}/spec-form"},
	"GET /api/v2/artifacts/{id}/subscribers":                     {From: "GET /api/v1/artifacts/{id}/subscribers"},
	"GET /api/v2/artifacts/{id}/versions/{number}":               {From: "GET /api/v1/artifacts/{id}/versions/{number}"},
	"GET /api/v2/artifacts/{id}":                                 {From: "GET /api/v1/artifacts/{id}/text", Target: "/api/v2/artifacts/$notes?include=text,blocks"},
	"GET /api/v2/artifacts/{id}/changes":                         {From: "GET /api/v1/artifacts/{id}/changes", Target: "/api/v2/artifacts/$notes/changes?version_from=1&version_to=2"},
	"GET /api/v2/_test/artifacts/rooms":                          {From: "GET /api/v1/artifacts/_test/rooms", Target: "/api/v2/_test/artifacts/rooms"},
	"GET /api/v2/_test/artifacts/schema-rechecks":                {From: "GET /api/v1/artifacts/_test/schema-rechecks", Target: "/api/v2/_test/artifacts/schema-rechecks"},
	"GET /api/v2/_test/artifacts/{id}/ask-attributes":            {From: "GET /api/v1/artifacts/{id}/_test/ask-attributes", Target: "/api/v2/_test/artifacts/$spec/ask-attributes"},
	"GET /api/v2/_test/artifacts/{id}/room-counters":             {From: "GET /api/v1/artifacts/{id}/_test/room-counters", Target: "/api/v2/_test/artifacts/$spec/room-counters"},
	"GET /api/v2/_test/artifacts/{id}/hold-verdicts":             {From: "GET /api/v1/artifacts/{id}/_test/hold-verdicts", Target: "/api/v2/_test/artifacts/$spec/hold-verdicts"},
	"GET /api/v2/_test/artifacts/{id}/yjs-state":                 {From: "GET /api/v1/artifacts/{id}/_test/yjs-state", Target: "/api/v2/_test/artifacts/$spec/yjs-state"},
	"GET /api/v2/_test/artifacts/{id}/live-write-pauses/{point}": {From: "GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", Target: "/api/v2/_test/artifacts/$spec/live-write-pauses/after-commit?wait=100ms"},
	"GET /api/v2/_test/artifacts/{id}/socket-pauses/{point}":     {From: "GET /api/v1/artifacts/{id}/_test/socket-pauses/{point}", Target: "/api/v2/_test/artifacts/$spec/socket-pauses/before-token?wait=100ms"},
	"GET /api/v2/_test/artifacts/{id}/write-pauses/{point}":      {From: "GET /api/v1/artifacts/{id}/_test/write-pauses/{point}", Target: "/api/v2/_test/artifacts/$spec/write-pauses/after-read?wait=100ms"},
	"GET /api/v2/_test/artifacts/room-faults":                    {From: "GET /api/v1/artifacts/_test/room-faults", Target: "/api/v2/_test/artifacts/room-faults"},
	"GET /api/v2/_test/artifacts/{id}/compaction-pauses/{point}": {From: "GET /api/v1/artifacts/{id}/_test/compaction-pauses/{point}", Target: "/api/v2/_test/artifacts/$spec/compaction-pauses/after-fold?wait=100ms"},
	"GET /api/v2/_test/issues/task-progress-worker":              {From: "GET /api/v1/issues/_test/task-progress-worker", Target: "/api/v2/_test/issues/task-progress-worker"},
})
