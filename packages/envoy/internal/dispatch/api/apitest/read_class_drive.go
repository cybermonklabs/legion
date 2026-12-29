//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type RowDrive struct {
	Target           string
	StepReportTarget string
	Statement        *regexp.Regexp
	AlsoStatement    *regexp.Regexp
	FromMemory       string
	Status           int
	PersonalRefusal  apicode.Code
	ReadOnlyRefused  bool
	Volatile         []VolatileMember
	Credential       *CredentialAnswer
	ProvenSession    bool
	ProvenDaemon     bool
	ExpiredLink      bool
	Stored           string
}

func StatementOf(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?is)` + pattern)
}

const NoBroker = "it relays the secrets broker, which this rig does not configure, and answers its no-broker answer from memory"

const TestHookRead = "a test hook, it reads this process's memory and no row"

const DocumentHookRead = "a document test hook on a document service built without its hooks, it answers TEST_HOOKS_OFF from memory"

const ReadTime = "the moment the read was answered, which each read takes from its own clock"

const SearchTook = "how long the search ran, which each read times on its own clock"

const SearchRecorded = "the id of the search's own record, which each search makes afresh"

const PostHistoryStatement = `\bleft\s+join\s+lateral\s*\(\s*select\s+id,\s*body,\s*edited_by,\s*edited_at\s+from\s+post_body_history\b`

var ProjectControllerReadStatement = StatementOf(`\bfrom\s+projects\s+p\s+left\s+join\s+project_controllers\b`)

var IssueMapReadStatement = StatementOf(`\bwith\s+recursive\s+map_subtree\s+as\b`)

func AccessorVersionRead(last, number string) *regexp.Regexp {
	return StatementOf(`\bselect\s+v\.number,\s*` + regexp.QuoteMeta(versions.TextOf("v")) + `,.*\b` + last +
		`\s+from\s+artifact_versions\s+v\s+where\s+v\.artifact_id\s*=\s*\$1::uuid\s+and\s+v\.number\s*=\s*` + number)
}

var VersionRead = AccessorVersionRead(`v\.sha256`, `\$2\b`)

var InboxCountsStatement = StatementOf(`\bselect\s+coalesce\(a\.author->>'kind',\s*''\)`)

var AskRewriteDraftRead = StatementOf(`\bfrom\s+ask_rewrites\s+r,\s*lateral\b`)

const (
	TaskLaunchReadRow        = "GET /api/v2/issues/{key}/runs/{run}/launches/{number}"
	RunReportReadRow         = LatestReportReadRow
	ReceiptReadRow           = ReceiptReportReadRow
	OutsideTaskGrantsReadRow = "GET /api/v2/projects/{key}/outside-task-grants"
)

var TaskSlotReadStatement = StatementOf(`\bfrom\s+workflow_task_slots\s+s\s+left\s+join\s+carried\s+on\s+carried\.task_key\s*=\s*s\.task_key\s+where\s+s\.issue_key\s*=\s*\$1\b`)

const ReportReadIssueScope = `\bfrom\s+workflow_run_reports\s+r\b.*\bwhere\s+r\.issue_key\s*=\s*\$1\s+and\s+r\.run_id\s*=\s*\$2\b`

var CommentMentionsAtCutRead = StatementOf(`\bfrom\s+comment_mentions\s+where\s+comment_id\s*=\s*any\(\$1::uuid\[\]\)\s+and\s+` +
	regexp.QuoteMeta(inboxsql.CommentMentionAtCut) + `\s+union\s+all\s+select\s+ids\.id::text\b`)

var GetWriteDrives = map[string]RowDrive{
	"GET /api/v1/agents/pods": {
		Target:    "/api/v1/agents/pods?id=" + DriveSession,
		Statement: StatementOf(`\binsert\s+into\s+podview_metric_cache\b`),
		Stored:    "select count(*) from podview_metric_cache where session_id = '" + DriveSession + "'",
	},
	"GET /api/v2/going-requests/{id}/stream": {
		Target: "/api/v2/going-requests/$going/stream",
		Stored: "select count(*) from going_events where request_id = '$going'::uuid",
	},
}

func HoldsReadAndNotApprove(answer map[string]any) string {
	scopes, _ := answer["scopes"].([]any)
	if !slices.Contains(scopes, any(model.ScopeRead)) || slices.Contains(scopes, any(model.ScopeApprove)) {
		return fmt.Sprintf("its scopes are %v, want read among them and never approve", scopes)
	}
	return ""
}

func SendsItsRow(rows *http.ServeMux, pattern, target string) bool {
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	_, matched := rows.Handler(request)
	return matched == http.MethodGet+" "+pattern
}

type DriveSend struct {
	Who      string
	Personal bool
	ReadOnly bool
	Request  func(t *testing.T, target string) *http.Request
}

func DrivenRequest(request *http.Request) *http.Request {
	request = request.WithContext(context.WithValue(request.Context(), CountedRead{}, true))
	request.Header.Set(texttrees.Header, "1")
	return request
}

func PersonalSend(who, token string) DriveSend {
	return DriveSend{Who: who, Personal: true, Request: func(t *testing.T, target string) *http.Request {
		return DrivenRequest(BrokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, ""))
	}}
}

type DriveTally struct {
	Rows, Windows, Statements int
	Writes                    map[string]int
	TreesStored               []string
}

var ProofInsert = StatementOf(`^\s*insert\s+into\s+dpop_proofs\b`)

var (
	RefreshClaim  = StatementOf(`^\s*update\s+github_connections\s+set\s+refresh_claimant\s*=\s*\$\d+::uuid`)
	RefreshedPair = StatementOf(`^\s*update\s+github_connections\s+set\s+access_token\s*=\s*\$\d+\s*,\s*refresh_token\s*=`)
)

func StatementList(statements []DrivenStatement) string {
	lines := make([]string, 0, len(statements))
	for _, statement := range statements {
		context := "server"
		if statement.Marked {
			context = "request"
		}
		lines = append(lines, "  ["+context+"] "+oneLine(statement.Sql))
	}
	return strings.Join(lines, "\n")
}
