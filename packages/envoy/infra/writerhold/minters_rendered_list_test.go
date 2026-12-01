package writerhold

// The minter check against the deployment's rendered accepted list and the script's own report,
// first written as a red test of that list's reading, with three adaptations for this public
// repository and CI: the two fixtures are read from testdata (first read from variables CI does not
// set), and in both the private project names are example-root and example-infra and the accepted
// list's answers example.invalid links (testdata/minters-accepted-cm.json is the rendered list at
// 9b2dfb0d23, as kind served it; testdata/minters-script-report-row-m.json is
// operator-token-minters.sh's row-m report at #4679's e171cc291a, as the script wrote it, for a
// project-level roles/container.admin holder).

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// brokerCIAccount is the CI account the rendered list accepts holding roles/container.admin.
const brokerCIAccount = "serviceAccount:broker-ci@example-root.iam.gserviceaccount.com"

// renderedListConfigMap is the deployment's rendered accepted list, as its ConfigMap.
func renderedListConfigMap(t *testing.T) *corev1.ConfigMap {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "minters-accepted-cm.json"))
	require.NoError(t, err)
	var cm corev1.ConfigMap
	require.NoError(t, json.Unmarshal(raw, &cm))
	return &cm
}

// rowMScriptReport is the script's row-m report as it wrote it, every field kept, with its CI account
// renamed to broker-ci@ and its project to example-infra, and run_at set to now.
func rowMScriptReport(t *testing.T, now time.Time) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "minters-script-report-row-m.json"))
	require.NoError(t, err)
	text := strings.ReplaceAll(string(raw), "serviceAccount:ci-runner@example-project.iam.gserviceaccount.com", brokerCIAccount)
	text = strings.ReplaceAll(text, "example-project", "example-infra")
	var report map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &report))
	require.NotEmpty(t, report["findings"], "the script's report named no finding; this row would prove nothing")
	report["run_at"] = now.Add(-time.Minute).Format(time.RFC3339)
	report["unknown"] = []any{}
	// The row-m report was recorded before the script wrote `allowances`, `credited` and
	// `residuals`, and before the auditor's entrypoint added `renders`; a run given no allowance
	// and crediting nothing writes [] for each, and the row reads no render.
	for _, list := range []string{"allowances", "credited", "residuals", "renders"} {
		if _, ok := report[list]; !ok {
			report[list] = []any{}
		}
	}
	return report
}

func TestMinterCheckReadsTheRenderedListWhole(t *testing.T) {
	accepted, err := readAcceptedMinters(context.Background(), fake.NewClientset(renderedListConfigMap(t)))
	require.NoError(t, err)
	require.Len(t, accepted, 17)
}

// The requirement: broker-ci@'s roles/container.admin is on the rendered list, so the report the
// script writes for exactly that holding is accepted.
func TestMinterCheckAcceptsTheScriptsReportOfAnAcceptedHolding(t *testing.T) {
	now := time.Now().UTC()
	err := preflightErr(context.Background(), fake.NewClientset(renderedListConfigMap(t)),
		minterReportFile(t, rowMScriptReport(t, now)), func() time.Time { return now })
	require.NoError(t, err, "broker-ci@ holding roles/container.admin is accepted by the rendered list")
}

// Control: the same findings in the reader's own shape (no right, granted_at a time) are accepted,
// so the list and the role match work, and a principal the list does not hold is refused.
func TestMinterCheckAcceptsTheReadersOwnShape(t *testing.T) {
	now := time.Now().UTC()
	report := rowMScriptReport(t, now)
	var findings []map[string]any
	for _, f := range report["findings"].([]any) {
		f := f.(map[string]any)
		delete(f, "right")
		f["granted_at"] = now.Add(-time.Hour).Format(time.RFC3339)
		findings = append(findings, f)
	}
	ok := preflightErr(context.Background(), fake.NewClientset(renderedListConfigMap(t)),
		minterReportFile(t, reportAt(now.Add(-time.Minute), findings, nil)), func() time.Time { return now })
	require.NoError(t, ok)
	findings[0]["principal"] = "serviceAccount:stranger@example-infra.iam.gserviceaccount.com"
	refused := preflightErr(context.Background(), fake.NewClientset(renderedListConfigMap(t)),
		minterReportFile(t, reportAt(now.Add(-time.Minute), findings, nil)), func() time.Time { return now })
	require.ErrorContains(t, refused, "stranger@")
}

// The second difference: the script's report with its right field dropped and its granted_at kept
// as the script writes it.
func TestMinterCheckTakesTheScriptsGrantedAtAlone(t *testing.T) {
	now := time.Now().UTC()
	report := rowMScriptReport(t, now)
	for _, f := range report["findings"].([]any) {
		delete(f.(map[string]any), "right")
	}
	err := preflightErr(context.Background(), fake.NewClientset(renderedListConfigMap(t)),
		minterReportFile(t, report), func() time.Time { return now })
	t.Logf("result: %v", err)
	require.NoError(t, err)
}

// Kept beside the rows above: a field the script does not write is still refused. The script's
// report with one extra field in a finding is UNKNOWN, naming the field, so the reading stays
// strict while it follows the script.
func TestMinterCheckRefusesAFieldTheScriptDoesNotWrite(t *testing.T) {
	now := time.Now().UTC()
	report := rowMScriptReport(t, now)
	report["findings"].([]any)[0].(map[string]any)["scope"] = "the whole project"
	requireUnknown(t, preflightErr(context.Background(), fake.NewClientset(renderedListConfigMap(t)),
		minterReportFile(t, report), func() time.Time { return now }), StepPreflight, `unknown field "scope"`)
}
