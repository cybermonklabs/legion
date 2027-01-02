package gcp_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts/conflictstest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const dispatchMergeWindowImage = "example.invalid/envoy-merge-window@sha256:89abcdef0123456789abcdef0123456789abcdef0123456789abcdef01234567"

// If this test fails because it is brittle, delete it.
func TestConstructMergeWindow(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		name := "absent"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if enabled {
				inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			found := map[string]bool{}
			for _, r := range m.Registrations() {
				if strings.Contains(r.Name, "merge-window") {
					found[r.Type] = true
				}
			}
			if !enabled {
				require.Empty(t, found)
				require.NotContains(t, appEnv(t, m), "DISPATCH_MERGE_WINDOW_WORKER_URL")
				return
			}
			require.Equal(t, map[string]bool{
				"kubernetes:apps/v1:Deployment":                 true,
				"kubernetes:core/v1:Service":                    true,
				"kubernetes:networking.k8s.io/v1:NetworkPolicy": true,
			}, found)
			require.Equal(t, "http://example-dispatch-merge-window.dispatch.svc.cluster.local:8780", appEnv(t, m)["DISPATCH_MERGE_WINDOW_WORKER_URL"])

			deployment := m.Named(t, "kubernetes:apps/v1:Deployment", "example-dispatch-merge-window").Inputs.Mappable()
			require.EqualValues(t, 1, deployment["spec"].(map[string]any)["replicas"])
			pod := deploymentPodTemplate(t, m, "example-dispatch-merge-window")
			require.Equal(t, map[string]any{"app": "example-dispatch-merge-window"}, pod["metadata"].(map[string]any)["labels"])
			spec := pod["spec"].(map[string]any)
			require.Equal(t, false, spec["automountServiceAccountToken"])
			worker := podContainer(t, pod, "merge-window")
			require.Equal(t, dispatchMergeWindowImage, worker["image"])
			require.NotContains(t, worker, "env", "the worker holds no Dispatch setting or secret")
			require.NotContains(t, worker, "envFrom", "the worker holds no Dispatch setting or secret")
			require.Equal(t, sizedResources("16", "32Gi", "1Gi"), worker["resources"])
			for _, probe := range []string{"livenessProbe", "readinessProbe"} {
				require.Equal(t, map[string]any{"path": "/livez", "port": 8780.0}, worker[probe].(map[string]any)["httpGet"], probe)
			}
			require.Equal(t, true, worker["securityContext"].(map[string]any)["readOnlyRootFilesystem"])
			require.Equal(t, []any{map[string]any{"name": "git", "mountPath": "/var/lib/merge-window"}}, worker["volumeMounts"])
			require.Equal(t, []any{map[string]any{"name": "git", "ephemeral": map[string]any{"volumeClaimTemplate": map[string]any{"spec": map[string]any{
				"accessModes": []any{"ReadWriteOnce"},
				"resources":   map[string]any{"requests": map[string]any{"storage": "20Gi"}},
			}}}}}, spec["volumes"])

			service := m.Named(t, "kubernetes:core/v1:Service", "example-dispatch-merge-window").Inputs.Mappable()["spec"].(map[string]any)
			require.Equal(t, map[string]any{"app": "example-dispatch-merge-window"}, service["selector"])
			require.Equal(t, []any{map[string]any{"port": 8780.0, "targetPort": 8780.0}}, service["ports"])

			policy := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "example-dispatch-merge-window").Inputs.Mappable()["spec"].(map[string]any)
			require.Equal(t, map[string]any{"matchLabels": map[string]any{"app": "example-dispatch-merge-window"}}, policy["podSelector"])
			require.Equal(t, []any{map[string]any{
				"from":  []any{map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"app": "example-dispatch"}}}},
				"ports": []any{map[string]any{"port": 8780.0}},
			}}, policy["ingress"])
		})
	}
}

func TestMergeWindowRepositoriesRender(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_MERGE_WINDOW_REPOS"
	for _, row := range []struct {
		name      string
		repos     []string
		withImage bool
		wantValue string
		wantError string
	}{
		{name: "unset"},
		{name: "empty", repos: []string{}, withImage: true},
		{
			name: "two repositories", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, withImage: true,
			wantValue: "owner-a/repo-a,owner-b/repo-b",
		},
		{
			name: "case-insensitive duplicates pass through", repos: []string{"owner-b/repo-b", "owner-a/repo-a", "Owner-B/Repo-B"}, withImage: true,
			wantValue: "owner-b/repo-b,owner-a/repo-a,Owner-B/Repo-B",
		},
		{
			name: "missing worker image", repos: []string{"owner-a/repo-a"},
			wantError: "mergeWindowRepos requires mergeWindowImage",
		},
		{
			name: "missing owner", repos: []string{"repo-a"}, withImage: true,
			wantError: `mergeWindowRepos[0] "repo-a": must be a GitHub owner/name (owner up to 39 characters, name up to 100)`,
		},
		{
			name: "invalid name after trimming .git", repos: []string{"owner-a/.GIT"}, withImage: true,
			wantError: `mergeWindowRepos[0] "owner-a/.GIT": must be a GitHub owner/name (owner up to 39 characters, name up to 100)`,
		},
		{
			name: "comma", repos: []string{"owner-a/repo-a,owner-b/repo-b"}, withImage: true,
			wantError: `mergeWindowRepos[0] "owner-a/repo-a,owner-b/repo-b": must be a GitHub owner/name (owner up to 39 characters, name up to 100)`,
		},
		{
			name: "whitespace", repos: []string{"owner-a/repo-a "}, withImage: true,
			wantError: `mergeWindowRepos[0] "owner-a/repo-a ": must be a GitHub owner/name (owner up to 39 characters, name up to 100)`,
		},
		{
			name: "managed user", repos: []string{"mona-cat_octo/widgets"}, withImage: true,
			wantValue: "mona-cat_octo/widgets",
		},
		{
			name: "leading dot", repos: []string{"acme/.github"}, withImage: true,
			wantError: `mergeWindowRepos[0] "acme/.github": must be a GitHub owner/name (owner up to 39 characters, name up to 100)`,
		},
		{
			name: "leading hyphen", repos: []string{"acme/-widgets"}, withImage: true,
			wantError: `mergeWindowRepos[0] "acme/-widgets": must be a GitHub owner/name (owner up to 39 characters, name up to 100)`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if row.repos != nil {
				inputs["mergeWindowRepos"] = stringArray(row.repos...)
			}
			if row.withImage {
				inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.wantError != "" {
				require.ErrorContains(t, err, row.wantError)
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}

// verificationRepos renders DISPATCH_VERIFICATION_REPOS, its items comma-joined in input order,
// and an unset or empty list renders nothing.
func TestDispatchRendersTheVerificationSettings(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_VERIFICATION_REPOS"
	for _, row := range []struct {
		name      string
		repos     []string
		wantValue string
	}{
		{name: "unset"},
		{name: "explicitly empty", repos: []string{}},
		{name: "configured in input order", repos: []string{"Owner-B/Repo-B=SECOND", "owner-a/repo-a=FIRST"},
			wantValue: "Owner-B/Repo-B=SECOND,owner-a/repo-a=FIRST"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowRepos"] = stringArray("owner-a/repo-a", "owner-b/repo-b")
			if row.repos != nil {
				inputs["verificationRepos"] = stringArray(row.repos...)
			}
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}

// A verificationRepos item whose repository the window does not serve is refused, naming the
// item, and so is any item with the window off.
func TestDispatchRefusesAVerificationRepoOutsideTheWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		window  []string
		entries []string
		refusal string
	}{
		{name: "outside another repository's window", window: []string{"owner-a/repo-a"}, entries: []string{"owner-a/repo-a=AAA", "owner-c/repo-c=CCC"},
			refusal: `verificationRepos[1]: entry "owner-c/repo-c=CCC": repository "owner-c/repo-c" is not in DISPATCH_MERGE_WINDOW_REPOS`},
		{name: "window off", entries: []string{"owner-a/repo-a=AAA"},
			refusal: `verificationRepos[0]: entry "owner-a/repo-a=AAA": repository "owner-a/repo-a" is not in DISPATCH_MERGE_WINDOW_REPOS`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			if row.window != nil {
				inputs["mergeWindowRepos"] = stringArray(row.window...)
			}
			inputs["verificationRepos"] = stringArray(row.entries...)
			m, _, err := constructDispatch(t, inputs, false)
			require.ErrorContains(t, err, row.refusal)
			require.Empty(t, m.Registrations())
		})
	}
}

// The component refuses, in preview, each verificationRepos item that Dispatch's boot would
// refuse, naming the item: an item that is blank or holds a comma (a list in one item, which the
// parser would read as several entries or, for a repeated repository, as one), a repository
// outside the window, a bad repository and a bad project key. A repository that a later item
// names again keeps its first item, as boot keeps it.
func TestDispatchRefusesEveryVerificationRepoEntryBootRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		entry   string
		refusal string
	}{
		{name: "blank", entry: " \t ", refusal: `verificationRepos[1] " \t " must be one owner/name=PROJECT entry`},
		{name: "packed-duplicate", entry: "owner-a/repo-a=AAA,owner-a/repo-a=AAA", refusal: "must be one owner/name=PROJECT entry"},
		{name: "packed-distinct", entry: "owner-a/repo-a=AAA,owner-b/repo-b=BBB", refusal: "must be one owner/name=PROJECT entry"},
		{name: "missing-project", entry: "owner-a/repo-a", refusal: `entry "owner-a/repo-a" must be owner/name=PROJECT`},
		{name: "empty-project", entry: "owner-a/repo-a=", refusal: `"" is not a Dispatch project key`},
		{name: "invalid-project", entry: "owner-a/repo-a=not-a-key", refusal: `"not-a-key" is not a Dispatch project key`},
		{name: "invalid-repo", entry: "owner-a/-repo-a=AAA", refusal: `repository "owner-a/-repo-a": must be a GitHub owner/name`},
		{name: "outside-window", entry: "owner-c/repo-c=CCC", refusal: `repository "owner-c/repo-c" is not in DISPATCH_MERGE_WINDOW_REPOS`},
		{name: "duplicate-keeps-first", entry: "Owner-A/Repo-A=ZZZ"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowRepos"] = stringArray("owner-a/repo-a", "owner-b/repo-b")
			inputs["verificationRepos"] = stringArray("owner-a/repo-a=AAA", row.entry)
			m, _, err := constructDispatch(t, inputs, true)
			if row.refusal != "" {
				require.ErrorContains(t, err, "verificationRepos[1]")
				require.ErrorContains(t, err, row.refusal)
				require.Empty(t, m.Registrations())
				return
			}
			require.NoError(t, err)
			require.Equal(t, "owner-a/repo-a=AAA,Owner-A/Repo-A=ZZZ", appEnv(t, m)["DISPATCH_VERIFICATION_REPOS"])
		})
	}
}

func TestMergeWindowQueueCapsRender(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_MERGE_WINDOW_QUEUE_CAPS"
	for _, row := range []struct {
		name      string
		repos     []string
		caps      map[string]float64
		wantValue string
		wantError string
	}{
		{name: "unset", repos: []string{"owner-a/repo-a"}},
		{name: "empty", repos: []string{"owner-a/repo-a"}, caps: map[string]float64{}},
		{
			name: "two caps", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, caps: map[string]float64{"owner-b/repo-b": 10, "owner-a/repo-a": 6},
			wantValue: "owner-a/repo-a=6,owner-b/repo-b=10",
		},
		{
			name: "one of two repositories", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, caps: map[string]float64{"owner-b/repo-b": 10},
			wantValue: "owner-b/repo-b=10",
		},
		{
			name: "a repository named in another case", repos: []string{"Owner-A/Repo-A"}, caps: map[string]float64{"owner-a/repo-a": 6},
			wantValue: "owner-a/repo-a=6",
		},
		{
			name: "a repository the window does not serve", repos: []string{"owner-a/repo-a"}, caps: map[string]float64{"owner-c/repo-c": 6},
			wantError: `mergeWindowQueueCaps["owner-c/repo-c"]: owner-c/repo-c is not a repository mergeWindowRepos names`,
		},
		{
			name: "a cap with no repository", caps: map[string]float64{"owner-a/repo-a": 6},
			wantError: `mergeWindowQueueCaps["owner-a/repo-a"]: owner-a/repo-a is not a repository mergeWindowRepos names`,
		},
		{
			name: "a cap of zero", repos: []string{"owner-a/repo-a"}, caps: map[string]float64{"owner-a/repo-a": 0},
			wantError: `mergeWindowQueueCaps["owner-a/repo-a"] 0 must be at least 1`,
		},
		{
			name: "one repository in two cases", repos: []string{"owner-a/repo-a"}, caps: map[string]float64{"owner-a/repo-a": 6, "Owner-A/Repo-A": 7},
			wantError: `mergeWindowQueueCaps names owner-a/repo-a twice`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			if row.repos != nil {
				inputs["mergeWindowRepos"] = stringArray(row.repos...)
			}
			if row.caps != nil {
				caps := map[string]property.Value{}
				for repo, limit := range row.caps {
					caps[repo] = property.New(limit)
				}
				inputs["mergeWindowQueueCaps"] = property.New(property.NewMap(caps))
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.wantError != "" {
				require.ErrorContains(t, err, row.wantError)
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}

func TestMergeWindowRunningHolderLimitsRender(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS"
	for _, row := range []struct {
		name      string
		repos     []string
		limits    map[string]string
		wantValue string
		wantError string
	}{
		{name: "unset", repos: []string{"owner-a/repo-a"}},
		{name: "empty", repos: []string{"owner-a/repo-a"}, limits: map[string]string{}},
		{
			name: "two limits", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, limits: map[string]string{"owner-b/repo-b": "2h", "owner-a/repo-a": "90m"},
			wantValue: "owner-a/repo-a=90m,owner-b/repo-b=2h",
		},
		{
			name: "a repository the window does not serve", repos: []string{"owner-a/repo-a"}, limits: map[string]string{"owner-c/repo-c": "90m"},
			wantError: `mergeWindowRunningHolderLimits["owner-c/repo-c"]: owner-c/repo-c is not a repository mergeWindowRepos names`,
		},
		{
			name: "a limit under a minute", repos: []string{"owner-a/repo-a"}, limits: map[string]string{"owner-a/repo-a": "30s"},
			wantError: `mergeWindowRunningHolderLimits["owner-a/repo-a"] must be a Go duration of at least 1m`,
		},
		{
			name: "one repository in two cases", repos: []string{"owner-a/repo-a"}, limits: map[string]string{"owner-a/repo-a": "90m", "Owner-A/Repo-A": "1h"},
			wantError: `mergeWindowRunningHolderLimits names owner-a/repo-a twice`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			if row.repos != nil {
				inputs["mergeWindowRepos"] = stringArray(row.repos...)
			}
			if row.limits != nil {
				limits := map[string]property.Value{}
				for repo, limit := range row.limits {
					limits[repo] = property.New(limit)
				}
				inputs["mergeWindowRunningHolderLimits"] = property.New(property.NewMap(limits))
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.wantError != "" {
				require.ErrorContains(t, err, row.wantError)
				for _, limit := range row.limits {
					require.NotContains(t, err.Error(), `"`+limit+`"`, "the refusal echoes a limit's value")
				}
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}
func TestMergeBotModesRender(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_MERGE_BOT_MODES"
	for _, row := range []struct {
		name      string
		repos     []string
		modes     map[string]string
		wantValue string
		wantError string
	}{
		{name: "stage", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-a/repo-a": "stage"}, wantValue: "owner-a/repo-a=stage"},
		{name: "land", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-a/repo-a": "land"}, wantValue: "owner-a/repo-a=land"},
		{name: "drain with its drain id", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-a/repo-a": "drain:rollback-1"}, wantValue: "owner-a/repo-a=drain:rollback-1"},
		{
			name: "drain with no drain id", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-a/repo-a": "drain"},
			wantError: `mergeBotModes["owner-a/repo-a"]`,
		},
		{
			name: "a drain id with a character outside its alphabet", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-a/repo-a": "drain:roll back"},
			wantError: `mergeBotModes["owner-a/repo-a"]`,
		},
		{name: "unset", repos: []string{"owner-a/repo-a"}},
		{name: "empty", repos: []string{"owner-a/repo-a"}, modes: map[string]string{}},
		{
			name: "a mode for each repository", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, modes: map[string]string{"owner-b/repo-b": "off", "owner-a/repo-a": "print"},
			wantValue: "owner-a/repo-a=print,owner-b/repo-b=off",
		},
		{
			name: "a repository named in another case", repos: []string{"Owner-A/Repo-A"}, modes: map[string]string{"owner-a/repo-a": "print"},
			wantValue: "owner-a/repo-a=print",
		},
		{
			name: "a repository the window does not serve", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-c/repo-c": "print"},
			wantError: `mergeBotModes["owner-c/repo-c"]: owner-c/repo-c is not a repository mergeWindowRepos names`,
		},
		{
			name: "a mode the bot does not have", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-a/repo-a": "act"},
			wantError: `mergeBotModes["owner-a/repo-a"]`,
		},
		{
			name: "one repository in two cases", repos: []string{"owner-a/repo-a"}, modes: map[string]string{"owner-a/repo-a": "print", "Owner-A/Repo-A": "off"},
			wantError: `mergeBotModes names owner-a/repo-a twice`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			if row.repos != nil {
				inputs["mergeWindowRepos"] = stringArray(row.repos...)
			}
			if row.modes != nil {
				modes := map[string]property.Value{}
				for repo, mode := range row.modes {
					modes[repo] = property.New(mode)
				}
				inputs["mergeBotModes"] = property.New(property.NewMap(modes))
				inputs["mergeBotGroupSizes"] = property.New(property.NewMap(map[string]property.Value{"owner-a/repo-a": property.New(float64(4))}))
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.wantError != "" {
				require.ErrorContains(t, err, row.wantError)
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}

func TestMergeBotStacksRender(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_MERGE_BOT_STACKS"
	for _, row := range []struct {
		name      string
		repos     []string
		stacks    []string
		wantValue string
		wantError string
	}{
		{name: "unset", repos: []string{"owner-a/repo-a"}},
		{name: "empty", repos: []string{"owner-a/repo-a"}, stacks: []string{}},
		{name: "one of two repositories", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, stacks: []string{"owner-b/repo-b"}, wantValue: "owner-b/repo-b"},
		{name: "in the order of the names", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, stacks: []string{"owner-b/repo-b", "owner-a/repo-a"}, wantValue: "owner-a/repo-a,owner-b/repo-b"},
		{name: "a repository named in another case", repos: []string{"Owner-A/Repo-A"}, stacks: []string{"owner-a/repo-a"}, wantValue: "owner-a/repo-a"},
		{
			name: "a repository the window does not serve", repos: []string{"owner-a/repo-a"}, stacks: []string{"owner-c/repo-c"},
			wantError: `mergeBotStacks[0] "owner-c/repo-c": owner-c/repo-c is not a repository mergeWindowRepos names`,
		},
		{
			name: "a repository with no merge window", stacks: []string{"owner-a/repo-a"},
			wantError: `mergeBotStacks[0] "owner-a/repo-a": owner-a/repo-a is not a repository mergeWindowRepos names`,
		},
		{
			name: "one repository in two cases", repos: []string{"owner-a/repo-a"}, stacks: []string{"owner-a/repo-a", "Owner-A/Repo-A"},
			wantError: `mergeBotStacks names owner-a/repo-a twice`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			if row.repos != nil {
				inputs["mergeWindowRepos"] = stringArray(row.repos...)
			}
			if row.stacks != nil {
				inputs["mergeBotStacks"] = stringArray(row.stacks...)
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.wantError != "" {
				require.ErrorContains(t, err, row.wantError)
				require.Empty(t, m.Types(), "no resource registers with an invalid mergeBotStacks")
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}

func TestMergeBotProfilesRender(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_MERGE_BOT_PROFILES"
	const prefixRule = `mergeBotProfiles["owner-a/repo-a"] must be capital letters and digits in words joined by single underscores, from a letter`
	seed, _ := testnats.User(t)
	long := strings.Repeat("LONG_", 20) + "PREFIX"
	for _, row := range []struct {
		name      string
		repos     []string
		profiles  map[string]string
		wantValue string
		wantError string
	}{
		{name: "unset", repos: []string{"owner-a/repo-a"}},
		{name: "empty", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{}},
		{
			name: "one of two repositories", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, profiles: map[string]string{"owner-b/repo-b": "GITHUB_MERGE_BOT_SCRATCH"},
			wantValue: "owner-b/repo-b=GITHUB_MERGE_BOT_SCRATCH",
		},
		{
			name: "in the order of the names", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, profiles: map[string]string{"owner-b/repo-b": "B_BOT", "owner-a/repo-a": "A_BOT"},
			wantValue: "owner-a/repo-a=A_BOT,owner-b/repo-b=B_BOT",
		},
		{name: "a repository named in another case", repos: []string{"Owner-A/Repo-A"}, profiles: map[string]string{"owner-a/repo-a": "A"}, wantValue: "owner-a/repo-a=A"},
		{name: "a prefix of any length", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": long}, wantValue: "owner-a/repo-a=" + long},
		{
			name: "a repository the window does not serve", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-c/repo-c": "C_BOT"},
			wantError: `mergeBotProfiles["owner-c/repo-c"]: owner-c/repo-c is not a repository mergeWindowRepos names`,
		},
		{
			name: "a repository with no merge window", profiles: map[string]string{"owner-a/repo-a": "A_BOT"},
			wantError: `mergeBotProfiles["owner-a/repo-a"]: owner-a/repo-a is not a repository mergeWindowRepos names`,
		},
		{
			name: "one repository in two cases", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": "A_BOT", "Owner-A/Repo-A": "B_BOT"},
			wantError: `mergeBotProfiles names owner-a/repo-a twice`,
		},
		{name: "two underscores in a row", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": "GITHUB__X"}, wantError: prefixRule},
		{name: "a prefix ending in an underscore", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": "GITHUB_"}, wantError: prefixRule},
		{name: "a lowercase prefix", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": "github_merge_bot"}, wantError: prefixRule},
		{name: "a dotted name", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": "github.scratch"}, wantError: prefixRule},
		{name: "a blank prefix", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": ""}, wantError: prefixRule},
		{name: "a seed as a prefix", repos: []string{"owner-a/repo-a"}, profiles: map[string]string{"owner-a/repo-a": seed}, wantError: "mergeBotProfiles holds an nkey seed (not echoed)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			if row.repos != nil {
				inputs["mergeWindowRepos"] = stringArray(row.repos...)
			}
			if row.profiles != nil {
				profiles := map[string]property.Value{}
				for repo, prefix := range row.profiles {
					profiles[repo] = property.New(prefix)
				}
				inputs["mergeBotProfiles"] = property.New(property.NewMap(profiles))
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.wantError != "" {
				require.ErrorContains(t, err, row.wantError)
				require.NotContains(t, strings.ToUpper(err.Error()), seed)
				require.Empty(t, m.Types(), "no resource registers with an invalid mergeBotProfiles")
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}

func TestMergeWindowRepositoryRule(t *testing.T) {
	t.Parallel()
	conflictstest.RepositoryRule(t, func(t *testing.T, repo, want string) {
		inputs := dispatchConstructBaseInputs()
		inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
		inputs["mergeWindowRepos"] = stringArray(repo)
		m, _, err := constructDispatch(t, inputs, false)
		if want == "" {
			require.ErrorContains(t, err, "mergeWindowRepos[0]")
			return
		}
		require.NoError(t, err)
		require.Equal(t, repo, appEnv(t, m)["DISPATCH_MERGE_WINDOW_REPOS"])
	})
}
