package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
)

// minterNow is the preflight's clock in the minter rows.
var minterNow = time.Date(2026, 11, 21, 1, 30, 0, 0, time.UTC)

// The principals of the minter rows. legionCI and applier hold project-level roles/container.admin
// on the projects rootProject and infraProject. None is a person: the
// minter script's report names no person.
const (
	legionCI     = "serviceAccount:legion-ci@example-root.iam.gserviceaccount.com"
	applier      = "serviceAccount:infra-applier@example-infra.iam.gserviceaccount.com"
	adminRole    = "roles/container.admin"
	rootProject  = "projects/example-root"
	infraProject = "projects/example-infra"
	createToken  = "container.serviceAccounts.createToken"
)

// acceptedMinters is ConfigMap envoy-operator-accepted-minters holding entries, in the form
// PreflightMinters reads (AcceptedMintersKey, a JSON array of principal, right, clause and answer):
// a []AcceptedMinter, or a []map[string]string for an entry that leaves a field out.
func acceptedMinters(t *testing.T, entries any) *corev1.ConfigMap {
	t.Helper()
	data, err := json.Marshal(entries)
	require.NoError(t, err)
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: AcceptedMintersConfigMap, Namespace: AcceptedMintersNamespace},
		Data:       map[string]string{AcceptedMintersKey: string(data)},
	}
}

// minterReportFile writes report, the JSON operator-token-minters.sh --report writes, and returns
// its path.
func minterReportFile(t *testing.T, report any) string {
	t.Helper()
	data, err := json.Marshal(report)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "minters.json")
	require.NoError(t, os.WriteFile(file, data, 0o600))
	return file
}

// finding is one finding as the minter script's --report writes it
// (scripts/testdata/operator-token-minters-report.json): its principal, the sentence right, role,
// resource, permissions and granted_at (the resource the binding is made on), as JSON fields, so a
// case can leave one out or empty it.
func finding(principal, role, resource string, permissions ...string) map[string]any {
	return map[string]any{
		"principal": principal, "role": role, "resource": resource, "permissions": permissions,
		"right":      strings.Join(permissions, ", ") + " on " + resource + " through " + role + ", granted at " + resource,
		"granted_at": resource,
	}
}

// reportAt is a report run at runAt naming findings, with unknown steps.
func reportAt(runAt time.Time, findings []map[string]any, unknown []MinterUnknown) map[string]any {
	if findings == nil {
		findings = []map[string]any{}
	}
	if unknown == nil {
		unknown = []MinterUnknown{}
	}
	return map[string]any{"run_at": runAt.Format(time.RFC3339), "findings": findings, "credited": []any{}, "residuals": []any{},
		"unknown": unknown, "allowances": []any{}, "renders": testRenders()}
}

// testRenders are the renders the auditor's entrypoint adds to a report: one object's, with
// placeholder values.
func testRenders() []map[string]string {
	return []map[string]string{{"object": "rbac/cluster-grants", "commit": "0123456789abcdef0123456789abcdef01234567",
		"run_id": "1234567890", "generation": "1764000000000000"}}
}

// preflightErr is PreflightMinters' error alone, for the rows that check its refusal or its pass.
func preflightErr(ctx context.Context, client kubernetes.Interface, reportPath string, now func() time.Time) error {
	_, err := preflightReport(ctx, client, reportPath, now)
	return err
}

// preflightReport runs PreflightMinters with the accepted list in client and the minter auditor on
// holdtest's fake API server, whose run pod's log is the file at reportPath, read at the log's get
// (a file that is not there answers the get 500). An empty reportPath gives no --minters-job.
func preflightReport(ctx context.Context, client kubernetes.Interface, reportPath string, now func() time.Time) (MinterReading, error) {
	auditor := holdtest.NewMintersAuditor(func() ([]byte, error) { return os.ReadFile(reportPath) })
	defer auditor.Close()
	job := ""
	if reportPath != "" {
		job = "minters-run"
	}
	op := &Operator{Hub: KubeHub{Client: client}, Auditor: auditor.Client()}
	return PreflightMinters(ctx, op, job, now)
}

// TestHoldPreflightTheMinterReport shows the preflight's minter check of who can mint the
// operator's token, on the report's structured findings
// (principal, role, resource, permissions, granted_at). A report whose every finding matches
// an accepted entry, principal for principal and role for right, run 10 minutes before, passes.
// Each of these stops the preflight, naming its cause: a principal not in
// envoy-operator-accepted-minters (named with its role and resource), a hold writer not in it (one
// stubbed holder of each of the four rights that write the hold), the same principal with another
// role, an UNKNOWN
// step, a report an hour old or more, one dated after now, a report that does not decode whole, a
// report in the old shape (principal and right), a finding that leaves out or empties any of its
// five fields (UNKNOWN, naming the finding's index and the fields), an accepted list that cannot be
// read, an accepted entry that leaves out or empties any of its principal, right, clause and answer
// (the accepted list's form), and no report. No principal of the rows is a person, because the
// report names none. Control: the report itself names legion-ci@ as a holder, the danger a
// preflight that skips the report passes (shown red by a go test -overlay copy of minters.go that
// reads no report).
// Production change that would fail it: a check that compares principals alone, takes the old
// shape, takes a finding without its resource, permissions or grant time, ignores unknown steps,
// reads an age from the file's time rather than run_at, takes an entry without its clause or its
// answer, or passes when no report is given.
func TestHoldPreflightTheMinterReport(t *testing.T) {
	ctx := t.Context()
	now := func() time.Time { return minterNow }
	accepted := []AcceptedMinter{{Principal: applier, Right: adminRole, Clause: "8(d)", Answer: "https://example.invalid/answers/1"}}
	client := func(objects ...runtime.Object) *fake.Clientset { return fake.NewClientset(objects...) }
	list := acceptedMinters(t, accepted)
	fresh := minterNow.Add(-10 * time.Minute)

	passing := minterReportFile(t, reportAt(fresh, []map[string]any{finding(applier, adminRole, infraProject, createToken)}, nil))
	t.Run("a match passes", func(t *testing.T) {
		require.NoError(t, preflightErr(ctx, client(list), passing, now), "a report whose one finding is accepted, 10 minutes old")
	})

	withCI := minterReportFile(t, reportAt(fresh, []map[string]any{
		finding(applier, adminRole, infraProject, createToken), finding(legionCI, adminRole, rootProject, createToken),
	}, nil))
	t.Run("a principal not in the accepted list", func(t *testing.T) {
		requireRefusal(t, preflightErr(ctx, client(list), withCI, now), StepPreflight,
			fmt.Sprintf("names holders that envoy-operator/envoy-operator-accepted-minters does not accept: %q (role %q on %q)", legionCI, adminRole, rootProject))
	})
	t.Run("the control: the report names legion-ci@ as a holder", func(t *testing.T) {
		_, findings, _, _, err := readReportFile(t, withCI)
		require.NoError(t, err)
		var principals []string
		for _, f := range findings {
			principals = append(principals, f.Principal)
		}
		require.Contains(t, principals, legionCI, "the danger: the report names legion-ci@ as a holder")
	})

	for _, writer := range []struct{ principal, role, resource, permission string }{
		{"serviceAccount:dba@example-infra.iam.gserviceaccount.com", "roles/cloudsql.admin", infraProject + "/instances/example-sql", "cloudsql.users.update"},
		{"serviceAccount:reader@example-infra.iam.gserviceaccount.com", "Role dispatch/secret-reader", "namespaces/dispatch/secrets/envoy-broker-db", "get"},
		{"serviceAccount:state@example-infra.iam.gserviceaccount.com", "roles/storage.objectViewer", "buckets/example-state/objects/broker", "storage.objects.get"},
		{"serviceAccount:box@example-infra.iam.gserviceaccount.com", "roles/secretmanager.secretAccessor", infraProject + "/secrets/operator-only-envoy-hold-signing", "secretmanager.versions.access"},
	} {
		t.Run("a hold writer: "+writer.permission, func(t *testing.T) {
			report := minterReportFile(t, reportAt(fresh, []map[string]any{finding(writer.principal, writer.role, writer.resource, writer.permission)}, nil))
			requireRefusal(t, preflightErr(ctx, client(list), report, now), StepPreflight, fmt.Sprintf("%q (role %q on %q)", writer.principal, writer.role, writer.resource))
		})
	}
	t.Run("the same principal with another role", func(t *testing.T) {
		report := minterReportFile(t, reportAt(fresh, []map[string]any{finding(applier, "roles/container.developer", infraProject, createToken)}, nil))
		requireRefusal(t, preflightErr(ctx, client(list), report, now), StepPreflight, fmt.Sprintf("%q (role %q on %q)", applier, "roles/container.developer", infraProject))
	})
	t.Run("a report in the sentence form alone", func(t *testing.T) {
		// The accepted list accepts the finding's principal and right, so only the shape stops it:
		// a principal and the sentence right, with none of the structured fields.
		old := minterReportFile(t, reportAt(fresh, []map[string]any{{"principal": applier, "right": adminRole}}, nil))
		requireUnknown(t, preflightErr(ctx, client(list), old, now), StepPreflight, "findings[0] lacks its role, resource, permissions and granted_at")
	})
	t.Run("an UNKNOWN step", func(t *testing.T) {
		// The check exits 2 on an unknown step with no finding, so its report is never read.
		unknown := []MinterUnknown{{Step: "project IAM policy", Reason: "legion-reader lacks resourcemanager.projects.getIamPolicy"}}
		requireUnknown(t, preflightErr(ctx, client(list), minterReportFile(t, reportAt(fresh, nil, unknown)), now), StepPreflight, "exited 2 (Error)")
		// Beside a finding it exits 1, and the report's unknown step stops the hold.
		report := minterReportFile(t, reportAt(fresh, []map[string]any{finding(applier, adminRole, infraProject, createToken)}, unknown))
		requireUnknown(t, preflightErr(ctx, client(list), report, now), StepPreflight, `could not read: "project IAM policy" ("legion-reader lacks resourcemanager.projects.getIamPolicy")`)
	})
	for _, c := range []struct {
		name  string
		runAt time.Time
		age   string
	}{
		{"a report an hour old", minterNow.Add(-time.Hour), "1h0m0s before now"},
		{"a report over an hour old", minterNow.Add(-61 * time.Minute), "1h1m0s before now"},
		{"a report dated after now", minterNow.Add(time.Minute), "-1m0s before now"},
	} {
		t.Run(c.name, func(t *testing.T) {
			report := minterReportFile(t, reportAt(c.runAt, nil, nil))
			requireRefusal(t, preflightErr(ctx, client(list), report, now), StepPreflight, c.age, "the hold takes a report under 1h0m0s old")
		})
	}
	t.Run("no report", func(t *testing.T) {
		requireRefusal(t, preflightErr(ctx, client(list), "", now), StepPreflight, "no minter report")
	})
	t.Run("a report that cannot be read", func(t *testing.T) {
		requireUnknown(t, preflightErr(ctx, client(list), filepath.Join(t.TempDir(), "absent.json"), now), StepPreflight, "read the minter report")
	})
	for _, c := range []struct {
		name   string
		report any
		what   string
	}{
		{"a report with no unknown list", map[string]any{"run_at": fresh.Format(time.RFC3339), "findings": []any{}, "allowances": []any{}}, "lacks its findings, its unknown list or its allowances"},
		{"a report with no run_at", map[string]any{"findings": []any{}, "unknown": []MinterUnknown{}, "allowances": []any{}}, "has no run_at"},
		{"a report with a field the hold does not read", map[string]any{"run_at": fresh.Format(time.RFC3339), "findings": []any{}, "unknown": []MinterUnknown{}, "allowances": []any{}, "skipped": []string{"iam"}}, "decode the minter report"},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireUnknown(t, preflightErr(ctx, client(list), minterReportFile(t, c.report), now), StepPreflight, c.what)
		})
	}
	// requireLacks requires err to be UNKNOWN whose finding ends with what, naming the finding's
	// index and exactly the fields it lacks, so a message that names every field passes none.
	requireLacks := func(t *testing.T, err error, what string) {
		t.Helper()
		unknown := requireUnknown(t, err, StepPreflight, "the minter report")
		require.True(t, strings.HasSuffix(unknown.What, what), "the finding ends %q: %q", what, unknown.What)
	}
	for _, field := range []string{"principal", "role", "resource", "permissions", "granted_at"} {
		// The report's first finding is whole and accepted, so the second must be named by its index.
		empty := map[string]any{"principal": "", "role": "", "resource": "", "permissions": []string{}, "granted_at": ""}[field]
		t.Run("a finding with no "+field, func(t *testing.T) {
			other := finding(legionCI, adminRole, rootProject, createToken)
			delete(other, field)
			report := minterReportFile(t, reportAt(fresh, []map[string]any{finding(applier, adminRole, infraProject, createToken), other}, nil))
			requireLacks(t, preflightErr(ctx, client(list), report, now), "findings[1] lacks its "+field)
		})
		t.Run("a finding with an empty "+field, func(t *testing.T) {
			other := finding(legionCI, adminRole, rootProject, createToken)
			other[field] = empty
			report := minterReportFile(t, reportAt(fresh, []map[string]any{finding(applier, adminRole, infraProject, createToken), other}, nil))
			requireLacks(t, preflightErr(ctx, client(list), report, now), "findings[1] lacks its "+field)
		})
	}
	t.Run("a finding with no field at all", func(t *testing.T) {
		report := minterReportFile(t, reportAt(fresh, []map[string]any{{}}, nil))
		requireLacks(t, preflightErr(ctx, client(list), report, now), "findings[0] lacks its principal, role, resource, permissions and granted_at")
	})
	t.Run("a finding whose permissions hold an empty entry", func(t *testing.T) {
		report := minterReportFile(t, reportAt(fresh, []map[string]any{finding(legionCI, adminRole, rootProject, createToken, "")}, nil))
		requireLacks(t, preflightErr(ctx, client(list), report, now), "findings[0] lacks its permissions")
	})
	t.Run("no accepted list", func(t *testing.T) {
		requireUnknown(t, preflightErr(ctx, client(), passing, now), StepPreflight, "read ConfigMap envoy-operator/envoy-operator-accepted-minters")
	})
	// requireEntryFinding requires err to be UNKNOWN whose finding ends naming entry i and exactly
	// the fields it lacks, so a message that names every field at once does not pass.
	requireEntryFinding := func(t *testing.T, err error, i int, lacks string) {
		t.Helper()
		unknown := requireUnknown(t, err, StepPreflight, AcceptedMintersKey)
		require.True(t, strings.HasSuffix(unknown.What, fmt.Sprintf("%s entry %d lacks its %s", AcceptedMintersKey, i, lacks)),
			"the finding names entry %d and lacks its %s alone: %q", i, lacks, unknown.What)
	}
	for _, field := range []string{"principal", "right", "clause", "answer"} {
		// The list's first entry is whole, so the finding must name the second by its place.
		whole := map[string]string{"principal": applier, "right": adminRole, "clause": "8(d)", "answer": accepted[0].Answer}
		other := map[string]string{"principal": legionCI, "right": adminRole, "clause": "8(d)", "answer": accepted[0].Answer}
		t.Run("an accepted entry with no "+field, func(t *testing.T) {
			delete(other, field)
			list := acceptedMinters(t, []map[string]string{whole, other})
			requireEntryFinding(t, preflightErr(ctx, client(list), passing, now), 1, field)
		})
		t.Run("an accepted entry with an empty "+field, func(t *testing.T) {
			other[field] = ""
			list := acceptedMinters(t, []map[string]string{whole, other})
			requireEntryFinding(t, preflightErr(ctx, client(list), passing, now), 1, field)
		})
	}
	t.Run("an accepted entry with no field at all", func(t *testing.T) {
		list := acceptedMinters(t, []map[string]string{{}})
		requireEntryFinding(t, preflightErr(ctx, client(list), passing, now), 0, "principal, right, clause and answer")
	})
	t.Run("the empty list Sami has not yet answered", func(t *testing.T) {
		empty := acceptedMinters(t, []AcceptedMinter{})
		requireRefusal(t, preflightErr(ctx, client(empty), passing, now), StepPreflight, applier)
		none := minterReportFile(t, reportAt(fresh, nil, nil))
		require.NoError(t, preflightErr(ctx, client(empty), none, now), "a report with no finding")
	})
}

// scriptReport is the report operator-token-minters.sh --report writes, as its own test harness
// regenerates it (scripts/testdata/operator-token-minters-report.json, the script's row (z)), with
// run_at set to at and, unless keepUnknown, its unknown list emptied, as a run that could read
// every step writes it. Its findings are the script's, field for field.
func scriptReport(t *testing.T, at time.Time, keepUnknown bool) (string, []map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "scripts", "testdata", "operator-token-minters-report.json"))
	require.NoError(t, err)
	var report map[string]any
	require.NoError(t, json.Unmarshal(raw, &report))
	report["run_at"] = at.UTC().Format(time.RFC3339)
	// The auditor's entrypoint adds the renders it read to the check's report.
	report["renders"] = testRenders()
	if !keepUnknown {
		report["unknown"] = []any{}
	}
	var findings []map[string]any
	for _, f := range report["findings"].([]any) {
		findings = append(findings, f.(map[string]any))
	}
	return minterReportFile(t, report), findings
}

// readReportFile is readMinterReport of the report file at path.
func readReportFile(t *testing.T, path string) (time.Time, []MinterFinding, []MinterUnknown, MinterReading, error) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return readMinterReport(path, data)
}

// The minter check against the script's own report, not one written by hand: every finding the
// script writes is accepted by an entry with its principal and a right equal to its role, and the
// report passes; the same report with one finding's principal accepted for another role is refused
// naming that principal and role; the script's report with its unknown step kept is UNKNOWN. A
// report in the sentence form alone, each finding a principal and a right with no structured
// field, is UNKNOWN and refused. It fails when the check's reading of a finding does not match the
// script's output (a field it requires that the script never writes, or one it writes in another
// form), so a format drift between the two is seen here.
//
// The script's credits and residuals are read whole, in its shape, and decide nothing: its
// header says "a CREDIT or ALLOWANCE line is neither" a finding nor an UNKNOWN, and its run exits 0
// with them, and each residual's own text says the hold's preflight reads the hold's writers apart
// from that check. So the passing report returns each credit and residual as the script wrote it,
// for the hold to print, and a report with no credited list or no residuals, a credit or a residual
// that lacks a field, or one with a field the script does not write, is UNKNOWN naming it. The
// control, red first, is a reader that refuses the script's report whole
// (`json: unknown field "credited"`).
func TestHoldPreflightTheScriptsOwnMinterReport(t *testing.T) {
	ctx := t.Context()
	now := func() time.Time { return minterNow }
	client := func(objects ...runtime.Object) *fake.Clientset { return fake.NewClientset(objects...) }
	report, findings := scriptReport(t, minterNow.Add(-5*time.Minute), false)
	require.NotEmpty(t, findings, "the script's report names no finding")
	var accepted []AcceptedMinter
	for i, f := range findings {
		accepted = append(accepted, AcceptedMinter{Principal: f["principal"].(string), Right: f["role"].(string),
			Clause: "8(d)", Answer: fmt.Sprintf("https://example.invalid/answers/%d", i)})
	}
	reading, err := preflightReport(ctx, client(acceptedMinters(t, accepted)), report, now)
	require.NoError(t, err, "the script's report with every finding accepted")

	// The credits and residuals, as the script wrote them, are what the check hands its caller.
	raw, err := os.ReadFile(report)
	require.NoError(t, err)
	var written struct {
		Credited  []MinterCredit   `json:"credited"`
		Residuals []MinterResidual `json:"residuals"`
	}
	require.NoError(t, json.Unmarshal(raw, &written))
	require.NotEmpty(t, written.Credited, "the script's report credits nothing; the rows below would prove nothing")
	require.NotEmpty(t, written.Residuals, "the script's report names no residual; the rows below would prove nothing")
	require.Equal(t, written.Credited, reading.Credited)
	require.Equal(t, written.Residuals, reading.Residuals)
	var printed bytes.Buffer
	printMinterReading(&printed, reading)
	require.Contains(t, printed.String(), fmt.Sprintf("the minter report credits %q's %q", written.Credited[0].Principal, written.Credited[0].Right))
	require.Contains(t, printed.String(), fmt.Sprintf("(tracked by %q)", written.Residuals[0].TrackedBy))

	// changed is the script's report, its run_at fresh, with change made to it.
	changed := func(t *testing.T, change func(report map[string]any)) string {
		var r map[string]any
		require.NoError(t, json.Unmarshal(raw, &r))
		change(r)
		return minterReportFile(t, r)
	}
	for _, c := range []struct {
		name   string
		change func(map[string]any)
		what   string
	}{
		{"no credited list", func(r map[string]any) { delete(r, "credited") }, "lacks its credited list or its residuals"},
		{"no residuals", func(r map[string]any) { delete(r, "residuals") }, "lacks its credited list or its residuals"},
		{"a credit with no policy", func(r map[string]any) { delete(r["credited"].([]any)[1].(map[string]any), "policy") }, "credited[1] lacks its policy"},
		{"a credit with an empty live digest", func(r map[string]any) { r["credited"].([]any)[0].(map[string]any)["live"] = "" }, "credited[0] lacks its live"},
		{"a residual with no issue", func(r map[string]any) { delete(r["residuals"].([]any)[0].(map[string]any), "tracked_by") }, "residuals[0] lacks its tracked_by"},
		{"a residual with a field the script does not write", func(r map[string]any) { r["residuals"].([]any)[0].(map[string]any)["scope"] = "x" }, `unknown field "scope"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireUnknown(t, preflightErr(ctx, client(acceptedMinters(t, accepted)), changed(t, c.change), now), StepPreflight, c.what)
		})
	}

	// Every entry of findings[0]'s principal and role accepts it for another role.
	other := append([]AcceptedMinter(nil), accepted...)
	for i := range other {
		if other[i].Principal == accepted[0].Principal && other[i].Right == accepted[0].Right {
			other[i].Right = "roles/another.role"
		}
	}
	requireRefusal(t, preflightErr(ctx, client(acceptedMinters(t, other)), report, now), StepPreflight,
		fmt.Sprintf("%q (role %q", findings[0]["principal"].(string), findings[0]["role"].(string)))

	withUnknown, _ := scriptReport(t, minterNow.Add(-5*time.Minute), true)
	requireUnknown(t, preflightErr(ctx, client(acceptedMinters(t, accepted)), withUnknown, now), StepPreflight)

	sentences := make([]map[string]any, len(findings))
	for i, f := range findings {
		sentences[i] = map[string]any{"principal": f["principal"], "right": f["right"]}
	}
	sentenceReport := minterReportFile(t, map[string]any{"run_at": minterNow.Add(-5 * time.Minute).UTC().Format(time.RFC3339), "findings": sentences,
		"credited": []any{}, "residuals": []any{}, "unknown": []any{}, "allowances": []any{}, "renders": testRenders()})
	requireUnknown(t, preflightErr(ctx, client(acceptedMinters(t, accepted)), sentenceReport, now), StepPreflight, "findings[0] lacks its role")
}

// TestHoldMinterOutputQuotesUntrustedFields shows that principals, rights, residuals, policies,
// allowances, renders and unknown steps with their reasons from the auditor's log are printed
// quoted (%q) so control characters cannot inject terminal escapes or forge lines in the
// operator's output.
func TestHoldMinterOutputQuotesUntrustedFields(t *testing.T) {
	ctx := t.Context()
	now := func() time.Time { return minterNow }
	fresh := minterNow.Add(-5 * time.Minute)
	client := fake.NewClientset(acceptedMinters(t, []AcceptedMinter{}))

	evil := "sa\x1b[31m\nfake-line"
	report := minterReportFile(t, reportAt(fresh, []map[string]any{
		finding(evil, "role\x1b[0m", "res\ninjected", createToken),
	}, nil))
	err := preflightErr(ctx, client, report, now)
	requireRefusal(t, err, StepPreflight, fmt.Sprintf("%q (role %q on %q)", evil, "role\x1b[0m", "res\ninjected"))
	require.NotContains(t, err.Error(), "\x1b")
	require.NotContains(t, err.Error(), "\n")

	// An unknown step beside a finding, as the check exits 1 with one: the step and its reason are
	// the auditor's text too.
	step, reason := "live: RBAC\x1b[2J", "refused\nenvoy-infra hold set: forged"
	report = minterReportFile(t, reportAt(fresh, []map[string]any{finding(evil, "role", "res", createToken)}, []MinterUnknown{{Step: step, Reason: reason}}))
	err = preflightErr(ctx, client, report, now)
	requireUnknown(t, err, StepPreflight, fmt.Sprintf("could not read: %q (%q)", step, reason))
	require.NotContains(t, err.Error(), "\x1b")
	require.NotContains(t, err.Error(), "\n")

	var printed bytes.Buffer
	printMinterReading(&printed, MinterReading{
		Allowances: []MinterAllowance{{Flag: "--fleet", Value: evil}},
		Credited: []MinterCredit{{
			Principal: evil, Right: "right\x1b[31m", Resource: "res\n1", GrantedAt: "rb\x1b[0m",
			Policy: "pol\n2", Declared: "dec\x1b[1m", Live: "live\n3",
		}},
		Residuals: []MinterResidual{{
			Principal: evil, Right: "right\x1b[31m", Resource: "res\n1", GrantedAt: "rb\x1b[0m",
			Residual: "resid\x1b[31m\nforged", TrackedBy: "issue\x1b[0m",
		}},
		Renders: []MinterRender{{Object: evil, Generation: "1", Commit: "abc", RunID: "2"}},
	})
	out := printed.String()
	require.NotContains(t, out, "\x1b")
	require.Equal(t, 4, strings.Count(out, "\n"), "each reading entry prints as one line: %q", out)
	require.Contains(t, out, fmt.Sprintf("was given %q\n", "--fleet "+evil))
	require.Contains(t, out, fmt.Sprintf("credits %q's %q on %q (%q) to the broker's pod fence: %q refuses its use on the broker's pods (declared %q; live %q)\n",
		evil, "right\x1b[31m", "res\n1", "rb\x1b[0m", "pol\n2", "dec\x1b[1m", "live\n3"))
	require.Contains(t, out, fmt.Sprintf("residual of %q's %q on %q (%q): %q (tracked by %q)\n",
		evil, "right\x1b[31m", "res\n1", "rb\x1b[0m", "resid\x1b[31m\nforged", "issue\x1b[0m"))
	require.Contains(t, out, fmt.Sprintf("read the render %q\n", MinterRender{Object: evil, Generation: "1", Commit: "abc", RunID: "2"}.String()))
}
