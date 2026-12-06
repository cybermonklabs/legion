package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// auditRow is one row of the inventory of rows the broker writes: its kind, the producer that
// writes it and the shape of its detail.
type auditRow struct {
	kind, site, variant string
}

// everyAuditRow is the inventory of rows the broker writes, one entry for each kind, call site
// and detail-shape variant, copied from the inventory table of the audit writer's plan: a table
// row that names several kinds is one entry for each kind in each of its variants, and one that
// names several variants is one entry for each. It is the oracle
// TestEveryKindTheBrokerWritesIsInTheEventList holds package audit's declared forms to, so it is
// written out here and never read from that package. The decision rows differ from the plan's
// text, which named a launcher actor for request.granted and request.denied: no decision has one,
// and the model judge's actor, which the plan left out, decides both.
var everyAuditRow = []auditRow{
	{"launcher_credential.token_login", "enroll.Service.IssueTokenLoginTx", "with pod_uid/operator"},
	{"launcher_credential.token_login", "enroll.Service.IssueTokenLoginTx", "without pod_uid/operator"},
	{"enrollment.created", "enroll.Service.createAttempt", "with slot/claim"},
	{"enrollment.created", "enroll.Service.createAttempt", "without slot/claim"},
	{"grant.moved", "enroll.moveHeld", "{from,to}"},
	{"enrollment.adopted", "enroll.auditAdoption", "rule session"},
	{"enrollment.adopted", "enroll.auditAdoption", "rule claim"},
	{"enrollment.adopted", "enroll.auditAdoption", "dormant true"},
	{"enrollment.adopted", "enroll.auditAdoption", "dormant false"},
	{"enrollment.revoked", "enroll.endEnrollment, dormant branch", "{reason, dormant:true}"},
	{"enrollment.expired", "enroll.endEnrollment, dormant branch", "{reason, dormant:true}"},
	{"enrollment.revoked", "enroll.endEnrollment, terminal branch", "{reason}"},
	{"enrollment.expired", "enroll.endEnrollment, terminal branch", "{reason}"},
	{"enrollment.carry_expired", "enroll.endEnrollment, terminal branch", "{reason}"},
	{"enrollment.revoked", "enroll.handOver", "{reason, handed_to}"},
	{"enrollment.expired", "enroll.handOver", "{reason, handed_to}"},
	{"launcher_credential.retired", "enroll.Service.RetireCredential", "with service"},
	{"launcher_credential.retired", "enroll.Service.RetireCredential", "without service"},
	{"launcher_credential.revoked", "enroll.endCredential", "with service"},
	{"launcher_credential.revoked", "enroll.endCredential", "without service"},
	{"launcher_credential.revoked", "enroll.endCredential", "enrollments empty"},
	{"launcher_credential.revoked", "enroll.endCredential", "enrollments non-empty"},
	{"grant.revoked", "requests.withhold", "{withheld:[names]}"},
	{"request.cancelled", "store.EndPendingRequests via requests.Machine.Cancel", "{}"},
	{"request.cancelled", "store.EndPendingRequests via requests.brokerMovedEnd", "{reason: BrokerMovedDetail}"},
	{"request.cancelled", "store.EndPendingRequests via enroll.endEnrollment", "{reason: the requesting enrollment ended: …}"},
	{"request.expired", "store.EndPendingRequests via requests.Machine.expirePending", "{}"},
	{"request.denied", "store.EndPendingRequests via requests.Machine.denyUndecidable", "{}, actor broker:signin-off"},
	{"grant.revoked", "requests.Machine.endGrant", "{reason}, actor broker:release-recheck"},
	{"request.created", "requests.Machine.insertRequest", "state granted"},
	{"request.created", "requests.Machine.insertRequest", "state pending"},
	{"request.created", "requests.Machine.insertRequest", "state denied"},
	{"request.created", "requests.Machine.insertRequest", "with person"},
	{"request.created", "requests.Machine.insertRequest", "without person"},
	{"request.created", "requests.Machine.insertRequest", "with service"},
	{"request.created", "requests.Machine.insertRequest", "without service"},
	{"request.created", "requests.Machine.insertRequest", "with project_missing"},
	{"request.created", "requests.Machine.insertRequest", "without project_missing"},
	{"request.judged", "requests.Machine.LogJudged", "applied absent"},
	{"request.judged", "requests.Machine.LogJudged", "applied true"},
	{"request.judged", "requests.Machine.LogJudged", "applied false"},
	{"request.judged", "requests.Machine.LogJudged", `applied "unknown"`},
	{"request.judged", "requests.Machine.LogJudged", "with applied_unknown"},
	{"request.judged", "requests.Machine.LogJudged", "with not_applied"},
	{"request.judged", "requests.Machine.LogJudged", "with not_pending"},
	{"request.judged", "requests.Machine.LogJudged", "with error"},
	{"request.judged", "requests.Machine.LogJudged", "with raw_answer"},
	{"request.granted", "requests.Machine.applyDecisionAttempt", "{detail, record_id}, actor human"},
	{"request.granted", "requests.Machine.applyDecisionAttempt", "{detail, record_id}, actor judge"},
	{"request.denied", "requests.Machine.applyDecisionAttempt", "{detail, record_id}, actor human"},
	{"request.denied", "requests.Machine.applyDecisionAttempt", "{detail, record_id}, actor judge"},
	{"request.denied", "requests.Machine.applyDecisionAttempt", "{detail, record_id}, actor broker:policy"},
	{"request.judged", "requests.Machine.applyDecisionAttempt", "applied true, verdict granted"},
	{"request.judged", "requests.Machine.applyDecisionAttempt", "applied false, verdict refused"},
	{"grant.revoked", "requests.Machine.RevokeGrant", "{}"},
	{"grant.used", "requests.Machine.auditGrantUsed", "session {names, reason, command}"},
	{"grant.used", "requests.Machine.auditGrantUsed", "session with call_reason"},
	{"grant.used", "requests.Machine.auditGrantUsed", "airlock {names, reason, airlock:true}"},
	{"grant.revoked", "requests.Machine.revokeJudged", "{}"},
	{"grant.revoked", "requests.Machine.revokeJudged", "{member_kind_unchecked}"},
	{"grant.revoked", "requests.Machine.revokeJudged", "{withheld}"},
	{"grant.revoked", "requests.Machine.revokeJudged", "{withheld, withheld_on}"},
	{"grant.withheld", "requests.Machine.revokeJudged", "{withheld}"},
	{"grant.withheld", "requests.Machine.revokeJudged", "{withheld, withheld_on}"},
}

// everyAuditKind is the 18 kinds the broker writes, each of which everyAuditRow names.
var everyAuditKind = []string{
	"launcher_credential.token_login", "launcher_credential.retired", "launcher_credential.revoked",
	"enrollment.created", "enrollment.adopted", "enrollment.revoked", "enrollment.expired", "enrollment.carry_expired",
	"grant.moved", "grant.revoked", "grant.withheld", "grant.used",
	"request.created", "request.judged", "request.granted", "request.denied", "request.cancelled", "request.expired",
}

// TestEveryKindTheBrokerWritesIsInTheEventList holds the forms package audit declares
// (audit.Forms) to everyAuditRow: each inventory row is a subtest that fails by its name when no
// event type declares it, and each declared form the inventory lacks fails in a subtest of its
// own. It also holds the inventory to the 18 kinds, and every Event type in package audit's
// source to a place in audit.Forms, so a type that declares forms but is left out of the list
// fails by its name.
func TestEveryKindTheBrokerWritesIsInTheEventList(t *testing.T) {
	declared := map[auditRow]string{}
	for _, f := range audit.Forms() {
		row := auditRow{string(f.Kind), f.Site, f.Variant}
		if other, twice := declared[row]; twice {
			t.Errorf("%s and %s both declare %+v", other, f.Event, row)
		}
		declared[row] = f.Event
	}

	inventory := map[auditRow]bool{}
	kinds := map[string]bool{}
	for _, row := range everyAuditRow {
		inventory[row] = true
		kinds[row.kind] = true
		t.Run("inventory/"+row.kind+"/"+row.site+"/"+row.variant, func(t *testing.T) {
			if _, ok := declared[row]; !ok {
				t.Errorf("no event type of package audit declares %s at %s, %s", row.kind, row.site, row.variant)
			}
		})
	}
	for row, event := range declared {
		if inventory[row] {
			continue
		}
		t.Run("declared/"+row.kind+"/"+row.site+"/"+row.variant, func(t *testing.T) {
			t.Errorf("%s declares %s at %s, %s, which the inventory of rows the broker writes does not hold", event, row.kind, row.site, row.variant)
		})
	}

	if got := slices.Sorted(maps.Keys(kinds)); !slices.Equal(got, slices.Sorted(slices.Values(everyAuditKind))) {
		t.Errorf("the inventory names the kinds %q; want the broker's 18, %q", got, everyAuditKind)
	}

	listed := map[string]bool{}
	for _, event := range declared {
		listed[event] = true
	}
	for _, event := range eventTypesOf(t, filepath.Join("..", "audit")) {
		if !listed[event] {
			t.Errorf("audit.%s declares forms, but audit.Forms answers none of them: it is missing from the package's list of events", event)
		}
	}
}

// eventTypesOf is every type the non-test Go files of dir give a forms method, the method every
// audit.Event has and no other type needs.
func eventTypesOf(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var types []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "forms" {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			if ident, ok := recv.(*ast.Ident); ok {
				types = append(types, ident.Name)
			}
		}
	}
	if len(types) == 0 {
		t.Fatalf("no type in %s declares forms; the scan read nothing", dir)
	}
	return types
}

// insertIntoAudit is an INSERT into the audit table in any case and spacing; audit_ followed by a
// name is another table.
var insertIntoAudit = regexp.MustCompile(`(?i)\binsert\s+into\s+(?:\w+\.)?(?:"audit"|audit\b)`)

// auditTestFixtures are the test files that insert audit rows directly, each a fixture of its own
// test and no writer of the broker's: seeded rows for the grant-log route's period and paging
// (api/grantlog_test.go) and for ReadGrantLog (store/grantlog_test.go), a row of the shape an
// older broker wrote, with caller text in its detail, for the grant-log answer's redaction
// (api/redact_record_test.go), the append-only trigger's own appends
// (store/audit_append_only_test.go), the frozen statement of the default branch that
// withhold's write is compared with (requests/grant_readers_test.go), and the previous release's
// own writer, whose rows take the expansion's defaults and no facts (store/audit_facts_test.go).
var auditTestFixtures = []string{
	"api/grantlog_test.go",
	"api/redact_record_test.go",
	"requests/grant_readers_test.go",
	"store/audit_append_only_test.go",
	"store/audit_facts_test.go",
	"store/grantlog_test.go",
}

// TestOnlyTheAuditWriterInsertsIntoAudit scans every Go file of internal/cipher for an INSERT
// into the audit table: of the production files only store/audit.go, AppendAudit's, may hold
// one, and must; of the test files exactly those auditTestFixtures lists. The migrations are SQL,
// not Go, and their historical inserts stay as written.
func TestOnlyTheAuditWriterInsertsIntoAudit(t *testing.T) {
	root := ".."
	var production, fixtures []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !insertIntoAudit.Match(text) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(rel, "_test.go") {
			fixtures = append(fixtures, rel)
		} else {
			production = append(production, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(production, []string{"store/audit.go"}) {
		t.Errorf("the production files that write audit rows directly are %q; want store/audit.go alone, the broker's one writer (AppendAudit)", production)
	}
	slices.Sort(fixtures)
	if !slices.Equal(fixtures, auditTestFixtures) {
		t.Errorf("the test files that write audit rows directly are %q; want the listed fixtures %q", fixtures, auditTestFixtures)
	}
}
