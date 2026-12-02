package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// acceptedMintersFileEnvVar names the accepted list TestHoldReadsTheRenderedAcceptedList reads in
// place of its committed fixture: the private run's real list (the deployment's golden or the live
// ConfigMap's accepted.json), given at run time, which no commit carries.
const acceptedMintersFileEnvVar = "WRITERHOLD_ACCEPTED_MINTERS_FILE"

// stranger is a principal no accepted list of the rows names.
const stranger = "serviceAccount:stranger@acme-example.iam.gserviceaccount.com"

// renderedAcceptedList is the accepted list the row reads, the file acceptedMintersFileEnvVar names
// when it is set, else testdata/envoy-operator-accepted-minters.json, a fixture in the rendered
// list's shape with this repository's placeholders in every value; and its entries as JSON objects.
func renderedAcceptedList(t *testing.T) ([]byte, []map[string]any) {
	t.Helper()
	path := os.Getenv(acceptedMintersFileEnvVar)
	if path == "" {
		path = filepath.Join("testdata", "envoy-operator-accepted-minters.json")
	}
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var entries []map[string]any
	require.NoError(t, json.Unmarshal(data, &entries), "the accepted list is a JSON array of objects")
	require.NotEmpty(t, entries, "the accepted list holds no entry; the row would prove nothing")
	return data, entries
}

// acceptedListText is ConfigMap envoy-operator-accepted-minters holding text, the list as it is
// rendered, under AcceptedMintersKey.
func acceptedListText(text string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: AcceptedMintersConfigMap, Namespace: AcceptedMintersNamespace},
		Data:       map[string]string{AcceptedMintersKey: text},
	}
}

// acceptedListOf is the ConfigMap holding entries, any JSON values, in their order.
func acceptedListOf(t *testing.T, entries []any) *corev1.ConfigMap {
	t.Helper()
	data, err := json.Marshal(entries)
	require.NoError(t, err)
	return acceptedListText(string(data))
}

// entriesAnd is entries with each of more after them, as JSON values.
func entriesAnd(entries []map[string]any, more ...any) []any {
	out := make([]any, 0, len(entries)+len(more))
	for _, e := range entries {
		out = append(out, e)
	}
	return append(out, more...)
}

// withEntry is entries with entry i replaced by e.
func withEntry(entries []map[string]any, i int, e map[string]any) []any {
	out := entriesAnd(entries)
	out[i] = e
	return out
}

// readErr is readAcceptedMinters' error alone, reading cm.
func readErr(ctx context.Context, cm *corev1.ConfigMap) error {
	_, err := readAcceptedMinters(ctx, fake.NewClientset(cm))
	return err
}

// TestHoldReadsTheRenderedAcceptedList shows that readAcceptedMinters reads the accepted list in
// the shape the deployment's cluster-grants/ renders it (its golden
// cluster-grants/testdata/envoy-operator-accepted-minters.json): each entry a principal, a right, a
// clause and an answer, with an optional cluster and an optional reason. The list is read through
// a fake ConfigMap from testdata/envoy-operator-accepted-minters.json, in that shape with this
// repository's placeholders in every value, or, when WRITERHOLD_ACCEPTED_MINTERS_FILE is set, from
// that file: the private run gives it the real list, whose entries its output names. Each subtest
// is one rule, with its control, and each takes its entries from the list it reads:
//   - both optional fields read, each entry as the list holds it;
//   - a reason is text alone: with it, without it or with another, the same findings are accepted
//     and the same refused;
//   - "*", every right, is accepted only on an entry with a cluster;
//   - a cluster entry accepts a finding of its principal whose resource is exactly "cluster:" and
//     its cluster, in both label forms the minter script prints (the operator's cluster by its bare
//     name, every other as <project>/<location>/<name>), and no finding on another cluster, on the
//     bare cluster name, on a fleet membership, or of another principal;
//   - an entry that does not read is UNKNOWN naming its place in the list;
//   - a field other than the two optional ones is still refused, naming the entry.
//
// The control, red first: the reader as it stood, which decoded each entry into four fields with
// no unknown field and matched principal and right alone, refuses the rendered list
// (`json: unknown field "reason"`), so every subtest fails there.
func TestHoldReadsTheRenderedAcceptedList(t *testing.T) {
	ctx := t.Context()
	data, entries := renderedAcceptedList(t)
	list := acceptedListText(string(data))
	now := func() time.Time { return minterNow }
	fresh := minterNow.Add(-10 * time.Minute)
	report := func(t *testing.T, f map[string]any) string {
		return minterReportFile(t, reportAt(fresh, []map[string]any{f}, nil))
	}
	hasField := func(e map[string]any, field string) bool { _, ok := e[field]; return ok }
	str := func(e map[string]any, field string) string { s, _ := e[field].(string); return s }

	// rights and clusters are every right and every cluster the list names, so a finding's role or
	// cluster can be chosen that no entry names.
	rights := map[string]bool{}
	clusters := map[string]bool{}
	for _, e := range entries {
		rights[str(e, "right")] = true
		if hasField(e, "cluster") {
			clusters[str(e, "cluster")] = true
		}
	}
	// clusterRole is a finding's role on a cluster, an RBAC right's label as the minter script
	// prints one, which no entry of the list names as its right.
	const clusterRole = "create pods in example-namespace, guarding example-namespace/example-workload"
	require.False(t, rights[clusterRole], "the list names the row's cluster role as a right")

	t.Run("both optional fields read", func(t *testing.T) {
		accepted, err := readAcceptedMinters(ctx, fake.NewClientset(list))
		require.NoError(t, err, "the rendered list reads")
		round, err := json.Marshal(accepted)
		require.NoError(t, err)
		var read []map[string]any
		require.NoError(t, json.Unmarshal(round, &read))
		require.Equal(t, entries, read, "each entry reads as the list holds it, its cluster and its reason included")
		// The control: the list holds both optional fields, so the comparison above reads them.
		var withCluster, withReason int
		for _, e := range entries {
			if hasField(e, "cluster") {
				withCluster++
			}
			if hasField(e, "reason") {
				withReason++
			}
		}
		require.NotZero(t, withCluster, "the list holds no entry with a cluster")
		require.NotZero(t, withReason, "the list holds no entry with a reason")
	})

	t.Run("a reason changes no match", func(t *testing.T) {
		// One entry with a reason of each kind the list holds, one with a cluster and one without,
		// and for each a finding it accepts and one it does not.
		seen := map[bool]bool{}
		for i, e := range entries {
			if !hasField(e, "reason") || seen[hasField(e, "cluster")] {
				continue
			}
			seen[hasField(e, "cluster")] = true
			principal := str(e, "principal")
			var accepted, refused map[string]any
			if hasField(e, "cluster") {
				other := str(e, "cluster") + "-elsewhere"
				require.False(t, clusters[other], "the list names the row's other cluster")
				accepted = finding(principal, clusterRole, "cluster:"+str(e, "cluster"), "create pods")
				refused = finding(principal, clusterRole, "cluster:"+other, "create pods")
			} else {
				role := str(e, "right") + ".another"
				require.False(t, rights[role], "the list names the row's other role")
				accepted = finding(principal, str(e, "right"), "projects/acme-example", createToken)
				refused = finding(principal, role, "projects/acme-example", createToken)
			}
			without := maps.Clone(e)
			delete(without, "reason")
			another := maps.Clone(e)
			another["reason"] = "another reason, which accepts nothing more"
			for _, variant := range []struct {
				name  string
				entry map[string]any
			}{{"its reason", e}, {"no reason", without}, {"another reason", another}} {
				t.Run(fmt.Sprintf("entry %d with %s", i, variant.name), func(t *testing.T) {
					client := fake.NewClientset(acceptedListOf(t, withEntry(entries, i, variant.entry)))
					require.NoError(t, preflightErr(ctx, client, report(t, accepted), now), "the entry accepts its own finding")
					requireRefusal(t, preflightErr(ctx, client, report(t, refused), now), StepPreflight,
						fmt.Sprintf("%q (role %q on %q)", principal, refused["role"].(string), refused["resource"].(string)))
				})
			}
		}
		require.NotEmpty(t, seen, "the list holds no entry with a reason")
	})

	t.Run(`"*" without a cluster is refused`, func(t *testing.T) {
		for i, e := range entries {
			if str(e, "right") != "*" {
				continue
			}
			stripped := maps.Clone(e)
			delete(stripped, "cluster")
			unknown := requireUnknown(t, readErr(ctx, acceptedListOf(t, withEntry(entries, i, stripped))), StepPreflight,
				fmt.Sprintf("%s entry %d", AcceptedMintersKey, i), `"*"`)
			t.Logf("entry %d without its cluster: %v", i, unknown)
			// The control: the same entry with its cluster, the list as rendered, reads.
			require.NoError(t, readErr(ctx, list), "the entry with its cluster reads")
			return
		}
		t.Fatal(`the list holds no entry of right "*"`)
	})

	t.Run("a cluster entry matches only its principal, cluster: and its cluster", func(t *testing.T) {
		client := fake.NewClientset(list)
		// One entry of each label form: the operator's cluster by its bare name, every other as
		// <project>/<location>/<name>.
		forms := map[string]bool{}
		for _, e := range entries {
			if !hasField(e, "cluster") {
				continue
			}
			cluster := str(e, "cluster")
			form := "bare"
			if strings.Count(cluster, "/") == 2 {
				form = "<project>/<location>/<name>"
			}
			if forms[form] {
				continue
			}
			forms[form] = true
			principal := str(e, "principal")
			other := cluster + "-elsewhere"
			require.False(t, clusters[other], "the list names the row's other cluster")
			t.Run(form, func(t *testing.T) {
				require.NoError(t, preflightErr(ctx, client, report(t, finding(principal, clusterRole, "cluster:"+cluster, "create pods")), now),
					"%s on cluster:%s is accepted", principal, cluster)
				for _, refused := range []map[string]any{
					finding(principal, clusterRole, "cluster:"+other, "create pods"),
					finding(principal, clusterRole, cluster, "create pods"),
					finding(principal, clusterRole, "membership:"+cluster, "create pods"),
					finding(stranger, clusterRole, "cluster:"+cluster, "create pods"),
				} {
					requireRefusal(t, preflightErr(ctx, client, report(t, refused), now), StepPreflight,
						fmt.Sprintf("%q (role %q on %q)", refused["principal"].(string), clusterRole, refused["resource"].(string)))
				}
			})
		}
		// The control: the list holds both label forms, so each is read.
		require.Len(t, forms, 2, "the list holds a cluster entry of each label form the minter script prints")
	})

	t.Run("an unreadable entry is an error naming it", func(t *testing.T) {
		whole := func(more map[string]any) map[string]any {
			e := map[string]any{"principal": stranger, "right": "roles/viewer", "clause": "8(d)", "answer": "https://example.invalid/answers/1"}
			maps.Copy(e, more)
			return e
		}
		at := len(entries)
		for _, c := range []struct {
			name  string
			entry any
			what  string
		}{
			{"a cluster that is not text", whole(map[string]any{"cluster": 5.0}), "does not read"},
			{"a reason that is not text", whole(map[string]any{"reason": []any{"x"}}), "does not read"},
			{"an entry that is not an object", "an entry", "does not read"},
			{"an empty cluster", whole(map[string]any{"cluster": ""}), "lacks its cluster"},
			{"an empty reason", whole(map[string]any{"reason": ""}), "lacks its reason"},
		} {
			t.Run(c.name, func(t *testing.T) {
				requireUnknown(t, readErr(ctx, acceptedListOf(t, entriesAnd(entries, c.entry))), StepPreflight,
					fmt.Sprintf("%s entry %d %s", AcceptedMintersKey, at, c.what))
			})
		}
		// The control: the same list with the entry whole reads.
		require.NoError(t, readErr(ctx, acceptedListOf(t, entriesAnd(entries, whole(nil)))), "the list with a whole entry after it reads")
	})

	t.Run("an unknown field other than the two is still refused", func(t *testing.T) {
		e := maps.Clone(entries[0])
		e["scope"] = "the whole project"
		requireUnknown(t, readErr(ctx, acceptedListOf(t, withEntry(entries, 0, e))), StepPreflight,
			fmt.Sprintf("%s entry 0 does not read", AcceptedMintersKey), `unknown field "scope"`)
		// The control: the same entry with a cluster and a reason, the two optional fields, reads.
		e = maps.Clone(entries[0])
		if !hasField(e, "cluster") {
			e["cluster"] = "acme-example/us-east1/example-cluster"
		}
		e["reason"] = "the two optional fields beside the four"
		require.NoError(t, readErr(ctx, acceptedListOf(t, withEntry(entries, 0, e))), "an entry with the two optional fields beside the four reads")
	})
}
