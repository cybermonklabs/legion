//go:build testhooks

package testserver

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/reference-reads": {
		Target: "/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fissues%2F$issue%2Fsummary" +
			"&read=%2Fapi%2Fv1%2Fasks%2F$ask" +
			"&read=%2Fapi%2Fv1%2Fcomments%2F$comment" +
			"&read=%2Fapi%2Fv1%2Freferences%2Fquestions%3Fkind%3Dartifact%26id%3D$spec",
		Statement:     apitest.StatementOf(`\bselect\s+key,\s*project_key,\s*title,\s*status\s+from\s+issues\b`),
		AlsoStatement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`),
	},
	"GET /api/v2/lens-kinds": {Target: "/api/v2/lens-kinds", Statement: apitest.StatementOf(`\bfrom\s+graph_nodes\s+catalogued\b`)},
	"GET /api/v2/reference-rows": {
		Target:    "/api/v2/reference-rows?to=$issueRef&surface=header&kind=mentions,child_of,attached_to&node_kind=artifact,block,issue,comment&session=$session",
		Statement: apitest.StatementOf(`\)\s+as\s+c\s+\(kind,\s*from_kind,\s*from_id,\s*created_at,\s*ref_key\)`),
	},
	"GET /api/v1/reference-rows": {
		Target:    "/api/v1/reference-rows?to=$issueRef&surface=header&kind=mentions,child_of,attached_to&node_kind=artifact,block,issue,comment&session=$session",
		Statement: apitest.StatementOf(`\)\s+as\s+c\s+\(kind,\s*from_kind,\s*from_id,\s*created_at,\s*ref_key\)`),
	},
	"GET /api/v2/reference-row-count": {
		Target:    "/api/v2/reference-row-count?to=$issueRef&surface=header&kind=mentions,child_of,attached_to&node_kind=artifact,block,issue,comment&session=$session",
		Statement: apitest.StatementOf(`\bselect\s+count\(\*\)\s+from\s+\(.*\bfrom\s+graph_edges\s+g\b.*\)\s+as\s+e\s+where\b`),
	},
	"GET /api/v1/reference-row-count": {
		Target:    "/api/v1/reference-row-count?to=$issueRef&surface=header&kind=mentions,child_of,attached_to&node_kind=artifact,block,issue,comment&session=$session",
		Statement: apitest.StatementOf(`\bselect\s+count\(\*\)\s+from\s+\(.*\bfrom\s+graph_edges\s+g\b.*\)\s+as\s+e\s+where\b`),
	},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/block-links":               {From: "GET /api/v1/block-links"},
	"GET /api/v2/issues/{key}/coverage":     {From: "GET /api/v1/issues/{key}/coverage"},
	"GET /api/v2/reference-reads":           {From: "GET /api/v1/reference-reads"},
	"GET /api/v2/issues/{key}/decisions":    {From: "GET /api/v1/issues/{key}/decisions"},
	"GET /api/v2/issues/{key}/references":   {From: "GET /api/v1/issues/{key}/references"},
	"GET /api/v2/lenses":                    {From: "GET /api/v1/lenses"},
	"GET /api/v2/reference-targets":         {From: "GET /api/v1/reference-targets"},
	"GET /api/v2/artifacts/{id}/references": {From: "GET /api/v1/artifacts/{id}/references", Target: "/api/v2/artifacts/$spec/references?direction=out"},
	"GET /api/v2/nodes":                     {From: "GET /api/v1/people/{login}/nodes", Target: "/api/v2/nodes?person=$person"},
	"GET /api/v2/references":                {From: "GET /api/v1/references", Target: "/api/v2/references?to=$issueRef&after=0"},
})
