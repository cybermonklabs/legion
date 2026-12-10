package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
// names several variants is one entry for each. The rows the model judge's separate process
// posts (requests.Machine.CommitVerdict), the request's frozen scope and judge facts in
// request.created, the scope digest and policy revision a decision binds, a release's policy
// revision and the policy revisions' policy.changed rows joined it with the merge of the judge's
// split. It is the oracle TestEveryKindTheBrokerWritesIsInTheEventList holds the broker's source
// to, through the calls that write each site (everyAuditCall), so it is written out here and never
// read from the code.
var everyAuditRow = []auditRow{
	// A token login's row names its issuer where a Kubernetes ServiceAccount's token made it; the
	// two variants without it are a row that names none, an OAuth machine's or sign-in's.
	{"launcher_credential.token_login", "enroll.Service.IssueTokenLoginTx", "with pod_uid/operator"},
	{"launcher_credential.token_login", "enroll.Service.IssueTokenLoginTx", "without pod_uid/operator"},
	{"launcher_credential.token_login", "enroll.Service.IssueTokenLoginTx", "with operator, without pod_uid"},
	{"launcher_credential.token_login", "enroll.Service.IssueTokenLoginTx", "with issuer, with pod_uid/operator"},
	{"launcher_credential.token_login", "enroll.Service.IssueTokenLoginTx", "with issuer, without pod_uid/operator"},
	{"enrollment.created", "enroll.Service.createAttempt", "with slot/claim"},
	{"enrollment.created", "enroll.Service.createAttempt", "without slot/claim"},
	{"enrollment.created", "enroll.Service.createAttempt", "with slot, without claim"},
	{"enrollment.created", "enroll.Service.createAttempt", "with claim, without slot"},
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
	{"request.cancelled", "requests.endPendingRequests via requests.Machine.Cancel", "{}"},
	{"request.cancelled", "requests.endPendingRequests via requests.brokerMovedEnd", "{reason: BrokerMovedDetail}"},
	{"request.cancelled", "requests.endPendingRequests via enroll.endEnrollment", "{reason: the requesting enrollment ended: …}"},
	{"request.expired", "requests.endPendingRequests via requests.Machine.expirePending", "{}"},
	// The fenced sign-in-off denial always records its policy revision (requests/machine_state.go, denyUndecidable).
	{"request.denied", "requests.endPendingRequests via requests.Machine.denyUndecidable", "{policy_revision}, actor broker:signin-off"},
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
	{"request.created", "requests.Machine.insertRequest", "with projects"},
	{"request.created", "requests.Machine.insertRequest", "without projects ([])"},
	{"request.created", "requests.Machine.insertRequest", "with target"},
	{"request.created", "requests.Machine.insertRequest", `without target ("")`},
	{"request.created", "requests.Machine.insertRequest", "with target_locations"},
	{"request.created", "requests.Machine.insertRequest", "without target_locations ([])"},
	{"request.created", "requests.Machine.insertRequest", "with github_narrowing"},
	{"request.created", "requests.Machine.insertRequest", "without github_narrowing (null)"},
	{"request.created", "requests.Machine.insertRequest", "with policy_revision"},
	// No row without policy_revision: every broker commits one at boot (cmd/cipherd/main.go, loader.Revisions = st), and the fence refuses revision 0 (requests/policy_fence.go).
	{"request.created", "requests.Machine.insertRequest", "with pending_expires_at"},
	{"request.created", "requests.Machine.insertRequest", "without pending_expires_at"},
	{"request.judged", "requests.Machine.LogJudged", "applied absent"},
	{"request.judged", "requests.Machine.LogJudged", "applied false"},
	{"request.judged", "requests.Machine.LogJudged", `applied "unknown"`},
	{"request.judged", "requests.Machine.LogJudged", "with applied_unknown"},
	{"request.judged", "requests.Machine.LogJudged", "with not_applied"},
	// No row with not_pending: only the in-process judge set audit.Judged.NotPending.
	{"request.judged", "requests.Machine.LogJudged", "with error"},
	{"request.judged", "requests.Machine.LogJudged", "with raw_answer"},
	{"request.judged", "requests.Machine.CommitVerdict via logJudged", "hand-over, with policy_revision/prompt_digest/scope_digest"},
	{"request.judged", "requests.Machine.CommitVerdict via logJudged", "hand-over at a bound, checks [bound]"},
	{"request.judged", "requests.Machine.CommitVerdict via logJudged", "with calls, a call verdict person"},
	{"request.judged", "requests.Machine.CommitVerdict via logJudged", "applied false, with not_applied"},
	{"request.judged", "requests.Machine.CommitVerdict via logJudged", `applied "unknown", with applied_unknown`},
	{"request.judged", "requests.Machine.handOverPosted", "scope changed: applied false, not_applied, verdict handed over"},
	{"request.judged", "requests.Machine.handOverPosted", "issue mismatch: checks + issue, applied false, not_applied"},
	// No decision of {detail, record_id} alone: every decision binds scope_digest and names its policy_revision.
	{"request.granted", "requests.Machine.applyDecisionAttempt", "{detail, policy_revision, record_id, scope_digest}, actor human"},
	{"request.granted", "requests.Machine.applyDecisionAttempt", "{detail, judge_evidence, policy_revision, record_id, scope_digest}, actor judge"},
	{"request.granted", "requests.Machine.applyDecisionAttempt", "with scope_digest and policy_revision"},
	// No decision without policy_revision: the fence refuses revision 0 (requests/policy_fence.go; cmd/cipherd/main.go, loader.Revisions = st).
	// No decision of {detail, record_id} alone: every decision binds scope_digest and names its policy_revision.
	{"request.denied", "requests.Machine.applyDecisionAttempt", "{detail, policy_revision, record_id, scope_digest}, actor human"},
	{"request.denied", "requests.Machine.applyDecisionAttempt", "{detail, policy_revision, record_id, scope_digest}, actor judge"},
	{"request.denied", "requests.Machine.applyDecisionAttempt", "{detail, policy_revision, record_id, scope_digest}, actor broker:policy"},
	{"request.denied", "requests.Machine.applyDecisionAttempt", "with scope_digest and policy_revision"},
	// No decision without policy_revision: the fence refuses revision 0 (requests/policy_fence.go; cmd/cipherd/main.go, loader.Revisions = st).
	{"request.judged", "requests.Machine.applyDecisionAttempt", "applied true, verdict granted"},
	{"request.judged", "requests.Machine.applyDecisionAttempt", "applied false, verdict refused"},
	{"request.judged", "requests.Machine.applyDecisionAttempt", "a posted verdict's, with policy_revision/prompt_digest/scope_digest"},
	{"grant.revoked", "requests.Machine.RevokeGrant", "{}"},
	// A release of stored values names their versions; a placeholder-only release has no values.
	{"grant.used", "requests.Machine.auditGrantUsed", "session {names, reason, command, policy_revision}"},
	{"grant.used", "requests.Machine.auditGrantUsed", "session {names, reason, command, policy_revision, values}"},
	{"grant.used", "requests.Machine.auditGrantUsed", "session with call_reason"},
	// Every serving airlock process names its incarnation as well as its policy revision.
	{"grant.used", "requests.Machine.auditGrantUsed", "airlock {names, reason, airlock:true, policy_revision, incarnation}"},
	{"grant.used", "requests.Machine.auditGrantUsed", "with policy_revision"},
	// No release without policy_revision: every broker commits one at boot (cmd/cipherd/main.go, loader.Revisions = st), and the fence refuses revision 0 (requests/policy_fence.go).
	{"grant.revoked", "requests.Machine.revokeJudged", "{}"},
	{"grant.revoked", "requests.Machine.revokeJudged", "{member_kind_unchecked}"},
	{"grant.revoked", "requests.Machine.revokeJudged", "{withheld}"},
	{"grant.revoked", "requests.Machine.revokeJudged", "{withheld, withheld_on}"},
	{"grant.withheld", "requests.Machine.revokeJudged", "{withheld}"},
	{"grant.withheld", "requests.Machine.revokeJudged", "{withheld, withheld_on}"},
	{"policy.changed", "store.writePolicyChanges", "a name served in both revisions, the fields that changed"},
	{"policy.changed", "store.writePolicyChanges", "a name added: every field, old null"},
	{"policy.changed", "store.writePolicyChanges", "a name removed: every field, new null"},
}

// everyAuditKind is the 19 kinds the broker writes, each of which everyAuditRow names.
var everyAuditKind = []string{
	"launcher_credential.token_login", "launcher_credential.retired", "launcher_credential.revoked",
	"enrollment.created", "enrollment.adopted", "enrollment.revoked", "enrollment.expired", "enrollment.carry_expired",
	"grant.moved", "grant.revoked", "grant.withheld", "grant.used",
	"request.created", "request.judged", "request.granted", "request.denied", "request.cancelled", "request.expired",
	"policy.changed",
}

// appendWriter is the function of package store that writes audit rows: AppendAudit, the broker's
// one writer. A pending request's end appends its row through it too (requests'
// endPendingRequests), once its statement has ended the request.
const appendWriter = "AppendAudit"

// auditCall is one call of the audit writer (appendWriter) in the broker's source: the function
// that makes it, as package.Function or package.Type.Method; the writer it calls; the audit.Event
// types of the rows it writes, which that function makes; and the sites of everyAuditRow those
// rows are.
type auditCall struct {
	caller, writer string
	events, sites  []string
}

// everyAuditCall is every call of an audit writer in the broker's source, written out here like
// everyAuditRow and never read from the code: it places each site of the inventory at the calls
// that write its rows. A function that calls a writer twice has two entries, so a call added to a
// producer, a copy of one it already makes included, changes the count its source is held to.
var everyAuditCall = []auditCall{
	{"enroll.Service.IssueTokenLoginTx", appendWriter, []string{"TokenLogin"}, []string{"enroll.Service.IssueTokenLoginTx"}},
	{"enroll.Service.createAttempt", appendWriter, []string{"EnrollmentCreated"}, []string{"enroll.Service.createAttempt"}},
	{"enroll.Service.adopt", appendWriter, []string{"EnrollmentAdopted"}, []string{"enroll.auditAdoption"}},
	{"enroll.moveHeld", appendWriter, []string{"GrantMoved"}, []string{"enroll.moveHeld"}},
	{"enroll.Service.endEnrollment", appendWriter, []string{"EnrollmentEnded"}, []string{"enroll.endEnrollment, dormant branch"}},
	{"enroll.Service.endEnrollment", appendWriter, []string{"EnrollmentEnded"}, []string{"enroll.endEnrollment, terminal branch"}},
	{"enroll.handOver", appendWriter, []string{"EnrollmentAdopted", "EnrollmentEnded"}, []string{"enroll.auditAdoption", "enroll.handOver"}},
	{"enroll.Service.RetireCredential", appendWriter, []string{"CredentialRetired"}, []string{"enroll.Service.RetireCredential"}},
	{"enroll.Service.endCredential", appendWriter, []string{"CredentialRevoked"}, []string{"enroll.endCredential"}},
	{"requests.withhold", appendWriter, []string{"GrantEnded"}, []string{"requests.withhold"}},
	{"requests.endPendingRequests", appendWriter, []string{"RequestEnded"}, []string{
		"requests.endPendingRequests via requests.Machine.Cancel", "requests.endPendingRequests via requests.brokerMovedEnd",
		"requests.endPendingRequests via enroll.endEnrollment", "requests.endPendingRequests via requests.Machine.expirePending",
		"requests.endPendingRequests via requests.Machine.denyUndecidable",
	}},
	{"requests.Machine.endGrant", appendWriter, []string{"GrantEnded"}, []string{"requests.Machine.endGrant"}},
	{"requests.Machine.insertRequest", appendWriter, []string{"RequestCreated"}, []string{"requests.Machine.insertRequest"}},
	{"requests.Machine.logJudged", appendWriter, []string{"RequestJudged"}, []string{
		"requests.Machine.LogJudged", "requests.Machine.CommitVerdict via logJudged",
	}},
	{"requests.Machine.handOverPosted", appendWriter, []string{"RequestJudged"}, []string{"requests.Machine.handOverPosted"}},
	{"requests.Machine.applyDecisionAttempt", appendWriter, []string{"RequestDecided", "RequestJudged"}, []string{"requests.Machine.applyDecisionAttempt"}},
	{"requests.Machine.RevokeGrant", appendWriter, []string{"GrantEnded"}, []string{"requests.Machine.RevokeGrant"}},
	{"requests.Machine.auditGrantUsed", appendWriter, []string{"GrantUsed"}, []string{"requests.Machine.auditGrantUsed"}},
	{"requests.Machine.revokeJudged", appendWriter, []string{"GrantEnded"}, []string{"requests.Machine.revokeJudged"}},
	{"store.writePolicyChanges", appendWriter, []string{"PolicyChanged"}, []string{"store.writePolicyChanges"}},
}

// auditEventSamples is one value of every audit.Event type, with the rule an adoption moves by:
// a copy of each, given a row's kind and an actor, says by its own Row whether its type writes
// rows of that kind (writesKind).
var auditEventSamples = []audit.Event{
	audit.TokenLogin{}, audit.CredentialRetired{}, audit.CredentialRevoked{},
	audit.EnrollmentCreated{}, audit.EnrollmentAdopted{Rule: audit.RuleSession}, audit.EnrollmentEnded{},
	audit.GrantMoved{}, audit.GrantEnded{}, audit.GrantUsed{},
	audit.RequestCreated{}, audit.RequestEnded{}, audit.RequestDecided{}, audit.RequestJudged{},
	audit.PolicyChanged{},
}

// TestEveryKindTheBrokerWritesIsInTheEventList holds the broker's source to the inventory of rows
// it writes (everyAuditRow) through the calls that write them (everyAuditCall). It reads the
// syntax of every function of the envoy module's non-test Go source that calls store.AppendAudit
// (auditSourceOf): how many times it calls it, and the audit.Event values it makes. Each such
// function, and each one everyAuditCall names, is a subtest that fails by the function's name when
// either differs from the inventory's calls, so a call added to a producer (a copy of one it
// already makes included), a call removed and a function writing rows the inventory does not know
// each fail by the producer's name. Each inventory row is a subtest that fails by its name when no
// call writes its site, or when no Event type those calls make writes its kind, as that type's own
// Row answers. It also holds the inventory to the 19 kinds, each site everyAuditCall places to a
// row of the inventory, and every Event type package audit's source seals to a call that writes
// it. A row's detail-shape variant is no syntax of the source: the compatibility corpus holds
// those, not this test.
func TestEveryKindTheBrokerWritesIsInTheEventList(t *testing.T) {
	events := eventTypesOf(t, filepath.Join("..", "audit"))
	samples := map[string]audit.Event{}
	for _, e := range auditEventSamples {
		samples[reflect.TypeOf(e).Name()] = e
	}
	if got := slices.Sorted(maps.Keys(samples)); !slices.Equal(got, slices.Sorted(slices.Values(events))) {
		t.Errorf("auditEventSamples holds values of %q; want one of each Event type package audit's source seals, %q", got, events)
	}

	carriers := map[string][]auditCall{}
	written := map[string]bool{}
	for _, call := range everyAuditCall {
		for _, site := range call.sites {
			carriers[site] = append(carriers[site], call)
		}
		for _, event := range call.events {
			written[event] = true
		}
	}
	for _, event := range events {
		if !written[event] {
			t.Errorf("audit.%s is an Event type, but no call of the inventory (everyAuditCall) writes it", event)
		}
	}

	kinds, sites := map[string]bool{}, map[string]bool{}
	for _, row := range everyAuditRow {
		kinds[row.kind], sites[row.site] = true, true
		t.Run("inventory/"+row.kind+"/"+row.site+"/"+row.variant, func(t *testing.T) {
			calls := carriers[row.site]
			if len(calls) == 0 {
				t.Fatalf("no call of everyAuditCall writes the rows of %s", row.site)
			}
			for _, call := range calls {
				for _, event := range call.events {
					if writesKind(samples[event], row.kind) {
						return
					}
				}
			}
			t.Errorf("no Event type the calls that write %s make writes a %s row", row.site, row.kind)
		})
	}
	if got := slices.Sorted(maps.Keys(kinds)); !slices.Equal(got, slices.Sorted(slices.Values(everyAuditKind))) {
		t.Errorf("the inventory names the kinds %q; want the broker's 19, %q", got, everyAuditKind)
	}
	for _, site := range slices.Sorted(maps.Keys(carriers)) {
		if !sites[site] {
			t.Errorf("everyAuditCall places %s, which no row of the inventory names", site)
		}
	}

	source := auditSourceOf(t, filepath.Join("..", "..", ".."), events)
	if len(source.writes) == 0 {
		t.Fatal("no function of the module's source names an audit writer: the scan read nothing")
	}
	want := auditSource{writes: map[string]map[string]int{}, makes: map[string][]string{}}
	for _, call := range everyAuditCall {
		want.write(call.caller, call.writer)
		want.makes[call.caller] = append(want.makes[call.caller], call.events...)
	}
	producers := map[string]bool{}
	for producer := range source.writes {
		producers[producer] = true
	}
	for producer := range want.writes {
		producers[producer] = true
	}
	for _, producer := range slices.Sorted(maps.Keys(producers)) {
		t.Run("producer/"+producer, func(t *testing.T) {
			if got, held := source.writes[producer][appendWriter], want.writes[producer][appendWriter]; got != held {
				t.Errorf("%s calls store.%s %d times; the inventory of rows the broker writes (everyAuditCall) holds %d", producer, appendWriter, got, held)
			}
			got, held := slices.Sorted(slices.Values(source.makes[producer])), slices.Sorted(slices.Values(want.makes[producer]))
			if !slices.Equal(got, held) {
				t.Errorf("%s makes the audit events %q; the inventory of rows the broker writes (everyAuditCall) holds %q", producer, got, held)
			}
		})
	}
}

// writesKind reports whether sample's type writes rows of kind, as its own Row answers for a copy
// of sample given that kind and an actor: Row refuses a kind outside its type's family, and a type
// with no Kind field writes its one kind.
func writesKind(sample audit.Event, kind string) bool {
	if sample == nil {
		return false
	}
	event := reflect.New(reflect.TypeOf(sample)).Elem()
	event.Set(reflect.ValueOf(sample))
	if field := event.FieldByName("Kind"); field.IsValid() {
		field.SetString(kind)
	}
	if field := event.FieldByName("Actor"); field.IsValid() {
		field.SetString("broker")
	}
	row, err := event.Interface().(audit.Event).Row()
	return err == nil && string(row.Kind) == kind
}

// The envoy module's import path, and the directories below it of package store, which holds the
// audit writers, and of package audit, which holds the Event types.
const (
	envoyModule = "github.com/sjawhar/envoy/"
	storeDir    = "internal/cipher/store"
	auditDir    = "internal/cipher/audit"
)

// auditFixturePackages are the test-support packages, below the envoy module's directory, that
// append audit rows through the one writer to build a test's fixture. They are no producer of the
// broker, so the producer inventory leaves them out; a new package that appends audit rows is in
// the scan until it is named here.
var auditFixturePackages = []string{
	// TokenLogin rows that the partition conversion's checks read back (appendTokenLogin).
	"internal/cipher/store/auditpartitiontest",
}

// auditSource is what Go source does with audit rows, by the function that does it: how many
// times it names each audit writer of package store (writes), a call and a function value alike,
// and the audit.Event types of the values it makes (makes), one for each literal of an Event type
// and one for each call of a function that answers one, such as enroll.auditAdoption. A function
// is package.Function, package.Type.Method, or package.(declarations) for what a package's
// declarations outside its functions do.
type auditSource struct {
	writes map[string]map[string]int
	makes  map[string][]string
}

// write counts one naming of writer by caller.
func (s auditSource) write(caller, writer string) {
	if s.writes[caller] == nil {
		s.writes[caller] = map[string]int{}
	}
	s.writes[caller][writer]++
}

// sourceFile is one Go file auditSourceOf reads: the directory of its package below the module's,
// its syntax, and, by the name the file gives it, each package it imports: its directory below the
// module's, or its import path for a package outside the module.
type sourceFile struct {
	dir     string
	parsed  *ast.File
	imports map[string]string
}

// event is the Event type expr names as audit.T, or "" when it names none of events.
func (f sourceFile) event(expr ast.Expr, events []string) string {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || f.imports[pkg.Name] != auditDir || !slices.Contains(events, sel.Sel.Name) {
		return ""
	}
	return sel.Sel.Name
}

// answered is the Event types a call of fun answers: the one of the function of that name in its
// package, or those of the methods of that name in any package, that answer one.
func (f sourceFile) answered(fun ast.Expr, funcs map[string]string, methods map[string][]string) []string {
	switch fun := fun.(type) {
	case *ast.Ident:
		if event, ok := funcs[f.dir+"."+fun.Name]; ok {
			return []string{event}
		}
	case *ast.SelectorExpr:
		if pkg, ok := fun.X.(*ast.Ident); ok {
			if dir, imported := f.imports[pkg.Name]; imported {
				if event, ok := funcs[dir+"."+fun.Sel.Name]; ok {
					return []string{event}
				}
				return nil
			}
		}
		return methods[fun.Sel.Name]
	}
	return nil
}

// auditSourceOf reads what auditSource holds from every non-test Go file under root, the envoy
// module's directory, that is package store's or imports package store or package audit; a
// testdata or vendor directory and the auditFixturePackages hold no producer. events are the
// Event types package audit's source seals. A function or method whose one result is an Event
// type answers one; a call names such a function by its package, and such a method by its name
// alone, since the scan reads syntax and no types.
func auditSourceOf(t *testing.T, root string, events []string) auditSource {
	t.Helper()
	fset := token.NewFileSet()
	var files []sourceFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			if dir, err := filepath.Rel(root, path); err == nil && slices.Contains(auditFixturePackages, filepath.ToSlash(dir)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		head, err := parser.ParseFile(fset, path, src, parser.ImportsOnly|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		f := sourceFile{dir: filepath.ToSlash(dir), imports: map[string]string{}}
		relevant := f.dir == storeDir
		for _, spec := range head.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			local := imported[strings.LastIndex(imported, "/")+1:]
			if spec.Name != nil {
				local = spec.Name.Name
			}
			f.imports[local] = strings.TrimPrefix(imported, envoyModule)
			relevant = relevant || f.imports[local] == storeDir || f.imports[local] == auditDir
		}
		if !relevant {
			return nil
		}
		if f.parsed, err = parser.ParseFile(fset, path, src, parser.SkipObjectResolution); err != nil {
			return err
		}
		files = append(files, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	funcs := map[string]string{}     // a function's package directory and name: the Event type it answers
	methods := map[string][]string{} // a method's name: the Event types the methods of that name answer
	for _, f := range files {
		for _, decl := range f.parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 || len(fn.Type.Results.List[0].Names) > 1 {
				continue
			}
			switch event := f.event(fn.Type.Results.List[0].Type, events); {
			case event == "":
			case fn.Recv == nil:
				funcs[f.dir+"."+fn.Name.Name] = event
			default:
				methods[fn.Name.Name] = append(methods[fn.Name.Name], event)
			}
		}
	}

	source := auditSource{writes: map[string]map[string]int{}, makes: map[string][]string{}}
	for _, f := range files {
		pkg := f.parsed.Name.Name
		for _, decl := range f.parsed.Decls {
			var node ast.Node = decl
			name := pkg + ".(declarations)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				node, name = fn.Body, funcName(pkg, fn)
			}
			var visit func(ast.Node) bool
			visit = func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if pkg, ok := n.X.(*ast.Ident); ok && f.imports[pkg.Name] == storeDir && n.Sel.Name == appendWriter {
						source.write(name, n.Sel.Name)
					}
					ast.Inspect(n.X, visit)
					return false
				case *ast.Ident:
					if f.dir == storeDir && n.Name == appendWriter {
						source.write(name, n.Name)
					}
				case *ast.CompositeLit:
					if event := f.event(n.Type, events); event != "" {
						source.makes[name] = append(source.makes[name], event)
					}
				case *ast.CallExpr:
					if answered := f.answered(n.Fun, funcs, methods); len(answered) > 0 {
						source.makes[name] = append(source.makes[name], answered...)
					}
				}
				return true
			}
			ast.Inspect(node, visit)
		}
	}
	return source
}

// funcName is fn's name as everyAuditCall writes it: package.Function or package.Type.Method.
func funcName(pkg string, fn *ast.FuncDecl) string {
	if recv := receiverOf(fn); recv != "" {
		return pkg + "." + recv + "." + fn.Name.Name
	}
	return pkg + "." + fn.Name.Name
}

// receiverOf is the name of the type fn is a method of, "" for a function.
func receiverOf(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	switch generic := recv.(type) {
	case *ast.IndexExpr:
		recv = generic.X
	case *ast.IndexListExpr:
		recv = generic.X
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

// eventTypesOf is every type the non-test Go files of dir give an isEvent method, the method that
// seals the list of audit.Event types.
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
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "isEvent" && receiverOf(fn) != "" {
				types = append(types, receiverOf(fn))
			}
		}
	}
	if len(types) == 0 {
		t.Fatalf("no type in %s has an isEvent method; the scan read nothing", dir)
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
// withhold's write is compared with (requests/grant_readers_test.go), the previous release's
// own writer, whose rows take the expansion's defaults and no facts (store/audit_facts_test.go),
// the rows of past, current and future months the partition conversion keeps and routes,
// which AppendAudit, whose rows take the clock's time, cannot date (insertAuditAt in the shared
// test-only store/auditpartitiontest/partition.go, which the store's partition tests call), the
// rows a restore copies from another history with that history's transaction ids
// (auditexport/export_test.go's copyRows, and store/audit_export_test.go's copyAuditRows, whose
// transaction ids cross decimal widths for the xid phase's order), the
// rows the projection source reads of shapes no writer produces, a root string detail, JSON null
// facts and deep and huge values (store/audit_projection_test.go), the 32-MiB scalar the resumed
// native-FETCH cancellation proof needs to prove cleanup before the Store closes
// (store/audit_projection_resources_test.go), and the backfill's fixtures: more rows with no
// facts than one batch reads (store/audit_backfill_test.go), and one id in two generations on the
// partitioned form (store/audit_backfill_partition_test.go).
var auditTestFixtures = []string{
	"api/grantlog_test.go",
	"api/redact_record_test.go",
	"auditexport/export_test.go",
	"requests/grant_readers_test.go",
	"store/audit_append_only_test.go",
	"store/audit_backfill_partition_test.go",
	"store/audit_backfill_test.go",
	"store/audit_export_test.go",
	"store/audit_facts_test.go",
	"store/audit_projection_resources_test.go",
	"store/audit_projection_test.go",
	"store/auditpartitiontest/partition.go",
	"store/grantlog_test.go",
}

// TestOnlyTheAuditWriterInsertsIntoAudit scans every Go file of internal/cipher for an INSERT
// into the audit table: of the production files only store/audit.go, AppendAudit's, may hold
// one, and must; of the test files and the test-only partition fixture
// (store/auditpartitiontest/partition.go) exactly those auditTestFixtures lists. The migrations
// are SQL, not Go, and their historical inserts stay as written.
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
		if strings.HasSuffix(rel, "_test.go") || rel == "store/auditpartitiontest/partition.go" {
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
