package gcp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	dispatchMigrateJobType   = "kubernetes:batch/v1:Job"
	dispatchMigrateJobName   = "migrate-example-dispatch"
	dispatchMigratePodGolden = "dispatch-pod-with-migrate-step.golden"
)

type dispatchPodFixture struct {
	golden, deployment string
	args               func() *gcp.DispatchArgs
	retiredEnvLines    int
}

func dispatchPodFixtures(t *testing.T) []dispatchPodFixture {
	t.Helper()
	return []dispatchPodFixture{
		{"dispatch-pod.golden", "example-dispatch", dispatchArgs, 0},
		{"dispatch-pod-with-broker-and-app.golden", "example-dispatch", func() *gcp.DispatchArgs { return dispatchBrokerAndAppArgs(t) }, 0},
		{"dispatch-pod-with-verdict-app.golden", "example-dispatch", func() *gcp.DispatchArgs { return dispatchVerdictAppArgs(t) }, 0},
		{dispatchGitHubLinkGolden, "example-dispatch", dispatchArgsWith(setGitHubLink), 0},
		{"dispatch-pod-with-azure-key.golden", "example-dispatch", dispatchArgsWith(setAzureKey), 0},
		{"dispatch-pod-with-azure-federation.golden", "example-dispatch", dispatchArgsWith(setAzureFederation), 0},
		{dispatchPublicOriginGolden, "example-dispatch", dispatchPublicOriginArgs, 0},
		{dispatchIAPGolden, "example-dispatch", dispatchIAPArgs, 0},
		{dispatchServiceIdentityGolden, "example-dispatch", dispatchServiceIdentityArgs, 0},
		{dispatchEventStoreGolden, "example-dispatch", dispatchArgsWith(setEventStore), 0},
		{"dispatch-listener-pod.golden", "example-dispatch-listener", dispatchArgs, 0},
		{"dispatch-listener-pod-with-service-identity.golden", "example-dispatch-listener", dispatchServiceIdentityArgs, 0},
		{"dispatch-tailnet-pod.golden", "example-dispatch-tailnet", dispatchArgs, 0},
		{"dispatch-tailnet-identity-pod.golden", "example-dispatch-tailnet", dispatchArgsWith(func(a *gcp.DispatchArgs) { useDispatchTailnetIdentity(a) }), 0},
		// These enabled renders retain the retired inputs from ab9c434a and the seed-stat
		// init container added on main; only the retired env entries may differ from step-off.
		{"dispatch-pod-before-outside-removal.golden", "example-dispatch", dispatchArgs, 2},
		{"dispatch-pod-before-passkey-removal.golden", "example-dispatch", dispatchArgs, 2},
	}
}

func requireDispatchStepOffPodGoldens(t *testing.T, edit func(*gcp.DispatchArgs)) {
	t.Helper()
	// The retired env entries are each a plain name/value object followed by a comma. Drop
	// only those bytes; parsing and re-encoding the historical goldens would hide other changes.
	retired := regexp.MustCompile(`(?m)^          \{\n            "name": "DISPATCH_(SIGNIN_OUTSIDE|SIGNIN_PASSKEY|OUTSIDE_ORIGIN)",\n            "value": "[^"\n]*"\n          \},\n`)
	covered := []string{filepath.Join("testdata", dispatchMigratePodGolden)}
	for _, row := range dispatchPodFixtures(t) {
		covered = append(covered, filepath.Join("testdata", row.golden))
		t.Run(row.golden, func(t *testing.T) {
			args := row.args()
			if edit != nil {
				edit(args)
			}
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.NotContains(t, m.Types(), dispatchMigrateJobType)
			if row.retiredEnvLines == 0 {
				requirePodGolden(t, m, row.deployment, row.golden)
				return
			}
			base := readGolden(t, row.golden)
			require.Len(t, retired.FindAllString(base, -1), row.retiredEnvLines)
			got, err := json.MarshalIndent(deploymentPodTemplate(t, m, row.deployment), "", "  ")
			require.NoError(t, err)
			require.Equal(t, retired.ReplaceAllString(base, ""), string(got)+"\n")
		})
	}
	for _, pattern := range []string{"dispatch-pod*.golden", "dispatch-listener-pod*.golden", "dispatch-tailnet*pod.golden"} {
		paths, err := filepath.Glob(filepath.Join("testdata", pattern))
		require.NoError(t, err)
		require.NotEmpty(t, paths)
		for _, path := range paths {
			require.Contains(t, covered, path, "each Dispatch pod golden has a fixture")
		}
	}
}

func TestDispatchWithoutTheMigrateStepRendersTodaysPods(t *testing.T) {
	t.Parallel()
	requireDispatchStepOffPodGoldens(t, nil)
}

func TestConstructRefusesTheRemovedSignInInputs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		value property.Value
	}{
		{"signInOutside", property.New(false)},
		{"signInOutside", property.New(true)},
		{"signInPasskey", property.New(false)},
		{"signInPasskey", property.New(true)},
		{"outsideOrigin", property.New("")},
		{"outsideOrigin", property.New("https://dispatch-outside.example.com")},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs[row.name] = row.value
			m, _, err := constructDispatch(t, inputs, true)
			require.ErrorContains(t, err, row.name+" was removed: the Dispatch server never read the setting")
			require.Empty(t, m.Registrations())
		})
	}
}

// dispatchServerSettingNames reads only the rows each feature declares through declareSettingGroup,
// not other constants or strings in the source that could mention a variable which no setting reads.
// A row names its variable with a string literal or with a string constant that one of the same
// settings_*.go files declares, the only Go files of cmd/dispatch in this test's Bazel data.
func dispatchServerSettingNames(t *testing.T) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob("../../cmd/dispatch/settings_*.go")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(gotoken.NewFileSet(), path, nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		files = append(files, f)
	}
	constants := map[string]string{}
	for _, f := range files {
		for _, declaration := range f.Decls {
			constDecl, ok := declaration.(*ast.GenDecl)
			if !ok || constDecl.Tok != gotoken.CONST {
				continue
			}
			for _, spec := range constDecl.Specs {
				decl := spec.(*ast.ValueSpec)
				for i, name := range decl.Names {
					if i >= len(decl.Values) {
						continue
					}
					if literal, ok := decl.Values[i].(*ast.BasicLit); ok && literal.Kind == gotoken.STRING {
						constants[name.Name], err = strconv.Unquote(literal.Value)
						require.NoError(t, err)
					}
				}
			}
		}
	}
	names := map[string]bool{}
	for _, f := range files {
		for _, declaration := range f.Decls {
			groupDecl, ok := declaration.(*ast.GenDecl)
			if !ok || groupDecl.Tok != gotoken.VAR {
				continue
			}
			for _, spec := range groupDecl.Specs {
				decl := spec.(*ast.ValueSpec)
				if len(decl.Values) == 0 {
					continue
				}
				call, ok := decl.Values[0].(*ast.CallExpr)
				if !ok {
					continue
				}
				function, ok := call.Fun.(*ast.Ident)
				if !ok || function.Name != "declareSettingGroup" {
					continue
				}
				require.Len(t, decl.Values, 1)
				require.Len(t, call.Args, 1)
				group := call.Args[0].(*ast.CompositeLit)
				require.Equal(t, "settingGroup", group.Type.(*ast.Ident).Name)
				var rows *ast.CompositeLit
				for _, field := range group.Elts {
					kv := field.(*ast.KeyValueExpr)
					if kv.Key.(*ast.Ident).Name == "Settings" {
						rows = kv.Value.(*ast.CompositeLit)
					}
				}
				require.NotNil(t, rows, "each declared setting group has a settings slice")
				require.Equal(t, "setting", rows.Type.(*ast.ArrayType).Elt.(*ast.Ident).Name)
				for _, element := range rows.Elts {
					var name string
					var file bool
					for _, field := range element.(*ast.CompositeLit).Elts {
						kv := field.(*ast.KeyValueExpr)
						switch kv.Key.(*ast.Ident).Name {
						case "Name":
							switch value := kv.Value.(type) {
							case *ast.BasicLit:
								name, err = strconv.Unquote(value.Value)
								require.NoError(t, err)
							case *ast.Ident:
								var declared bool
								name, declared = constants[value.Name]
								require.True(t, declared, "a settings row names its variable through %s, which no cmd/dispatch/settings_*.go file declares as a string constant: declare it beside its row, or write the name", value.Name)
							default:
								require.Failf(t, "a settings row names its variable in a form this inventory cannot read",
									"%T: write the name, or a string constant that a cmd/dispatch/settings_*.go file declares", kv.Value)
							}
						case "File":
							file, err = strconv.ParseBool(kv.Value.(*ast.Ident).Name)
							require.NoError(t, err)
						}
					}
					require.NotEmpty(t, name, "each server settings row names its variable")
					names[name] = true
					if file {
						names[name+"_FILE"] = true
					}
				}
			}
		}
	}
	require.NotEmpty(t, names, "the settings table was read")
	return names
}

func TestEveryDispatchVariableThePodRendersIsAServerSetting(t *testing.T) {
	t.Parallel()
	names := dispatchServerSettingNames(t)
	fixtures := append(dispatchPodFixtures(t), dispatchPodFixture{golden: "settings without pod goldens", args: dispatchArgsWith(func(a *gcp.DispatchArgs) {
		a.ServedOrigins = []string{dispatchServedOrigin}
		a.FormerOrigins = []string{dispatchFormerOrigin}
		a.TrustedProxyRanges = []string{"192.0.2.0/24"}
		a.ConversationFrameOrigins = []string{"https://evals.example"}
		a.ParentStatusRuleProjects = []string{"ACME"}
		a.ProjectOwnerFallback = "owner@example.com"
		a.PprofPort = pulumi.IntRef(6060)
		a.ApiV1End = dispatchAPIV1End
		a.MergeWindowImage = dispatchMergeWindowImage
		setMergeGroupCancel(a)
		a.SignInWorkspaceDomains = dispatchWorkspaceDomains
	})})
	for _, row := range fixtures {
		for _, step := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/step=%t", row.golden, step), func(t *testing.T) {
				args := row.args()
				args.MigrateStep = step
				m, err := runDispatch(t, args, true)
				require.NoError(t, err)
				seen := map[string]bool{}
				for _, r := range m.Registrations() {
					if r.Type != deploymentType && r.Type != dispatchMigrateJobType {
						continue
					}
					pod := renderedPodTemplate(r)["spec"].(map[string]any)
					for _, group := range []string{"containers", "initContainers"} {
						containers, _ := pod[group].([]any)
						for _, item := range containers {
							container := item.(map[string]any)
							env, _ := container["env"].([]any)
							for _, value := range env {
								name := value.(map[string]any)["name"].(string)
								if strings.HasPrefix(name, "DISPATCH_") {
									seen[name] = true
									require.Contains(t, names, name, "%s/%s renders an unread variable", r.Name, container["name"])
								}
							}
						}
					}
				}
				require.NotEmpty(t, seen, "the inventory found Dispatch settings in pods")
				require.Equal(t, args.MergeWindowImage != "", seen["DISPATCH_MERGE_WINDOW_WORKER_URL"])
				require.Equal(t, len(args.SignInWorkspaceDomains) > 0, seen["DISPATCH_SIGNIN_WORKSPACE_DOMAINS"])
				// The list renders only beside the cancel App, which it needs; the App's three
				// variables render whenever the App is set, list or no list.
				require.Equal(t, len(args.MergeGroupCancels) > 0, seen["DISPATCH_MERGE_GROUP_CANCELS"])
				for _, name := range []string{"DISPATCH_CANCEL_APP_CLIENT_ID", "DISPATCH_CANCEL_APP_ID", "DISPATCH_CANCEL_APP_PEM_B64"} {
					require.Equal(t, args.CancelAppClientId != "", seen[name], name)
				}
				if step {
					m.One(t, dispatchMigrateJobType)
				} else {
					require.NotContains(t, m.Types(), dispatchMigrateJobType)
				}
			})
		}
	}
}

func runDispatchWithMigrateStep(t *testing.T, edit func(*gcp.DispatchArgs)) *pulumitest.Mocks {
	t.Helper()
	args := dispatchArgs()
	args.MigrateStep = true
	if edit != nil {
		edit(args)
	}
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	return m
}

func renderedPodTemplate(r pulumitest.Registration) map[string]any {
	return normalizedProperty(r.Inputs["spec"].ObjectValue()["template"]).(map[string]any)
}

// A golden is rewritten with the code it records, so the Job's replacement, retries, deadline and
// proxy sidecar are held to their values here as well.
func TestTheMigrateStepRendersAJobOfTheAppPod(t *testing.T) {
	t.Parallel()
	m := runDispatchWithMigrateStep(t, nil)
	job := m.One(t, dispatchMigrateJobType)
	require.Equal(t, dispatchMigrateJobName, job.Name)
	rendered := normalizedProperty(resource.NewProperty(job.Inputs)).(map[string]any)
	got, err := json.MarshalIndent(rendered, "", "  ")
	require.NoError(t, err)
	require.Equal(t, readGolden(t, "dispatch-migrate-job.golden"), string(got)+"\n")
	annotations := rendered["metadata"].(map[string]any)["annotations"].(map[string]any)
	require.Equal(t, "true", annotations["pulumi.com/replaceUnready"], "the next apply replaces a Job that failed")
	spec := rendered["spec"].(map[string]any)
	require.Equal(t, 2.0, spec["backoffLimit"])
	require.Equal(t, 1800.0, spec["activeDeadlineSeconds"])
	requireProxySidecar(t, spec["template"].(map[string]any))
	timeouts := job.RPC.GetCustomTimeouts()
	require.Equal(t, "30m", timeouts.GetCreate())
	require.Equal(t, "30m", timeouts.GetUpdate())
	require.Empty(t, timeouts.GetDelete())
}

// requireProxySidecar requires the pod template's one cloud-sql-proxy as a native sidecar, which
// stops once the pod's containers have exited, so a Job's pod completes, and whose startup probe
// holds envoy-dispatch until the proxy listens.
func requireProxySidecar(t *testing.T, template map[string]any) {
	t.Helper()
	proxy := proxyContainer(t, template)
	require.Equal(t, "Always", proxy["restartPolicy"], "cloud-sql-proxy is a native sidecar")
	require.Equal(t, map[string]any{
		"httpGet":          map[string]any{"path": "/startup", "port": 9801.0},
		"periodSeconds":    1.0,
		"timeoutSeconds":   5.0,
		"failureThreshold": 60.0,
	}, proxy["startupProbe"])
}

// One input sets the migrate Job's deadline and the apply's wait on that Job. Unset, the Job holds
// its golden and its 30-minute wait (TestTheMigrateStepRendersAJobOfTheAppPod). At 300 the Job
// renders activeDeadlineSeconds 300 and waits 300 seconds to create and update, and every other
// resource, the rest of the Job and every other wait render as they do unset; so do 120, the
// floor, 150, which is no whole number of minutes, and the longest wait Pulumi reads. 119 and one
// second past that longest wait are refused, and so is the input without migrateStep, whose Job
// alone it bounds.
func TestTheMigrateDeadlineSetsTheJobsDeadlineAndItsWait(t *testing.T) {
	t.Parallel()
	// render is every registration of m by type and name, as its inputs and its custom timeouts,
	// with the migrate Job's deadline and waits taken out once they are held to deadline and wait.
	render := func(m *pulumitest.Mocks, deadline float64, wait time.Duration) map[string]string {
		t.Helper()
		rendered := map[string]string{}
		for _, r := range m.Registrations() {
			inputs := normalizedProperty(resource.NewProperty(r.Inputs)).(map[string]any)
			timeouts := r.RPC.GetCustomTimeouts()
			create, update := timeouts.GetCreate(), timeouts.GetUpdate()
			if r.Type == dispatchMigrateJobType {
				spec := inputs["spec"].(map[string]any)
				require.Equal(t, deadline, spec["activeDeadlineSeconds"])
				delete(spec, "activeDeadlineSeconds")
				for _, got := range []string{create, update} {
					parsed, err := time.ParseDuration(got)
					require.NoError(t, err)
					require.Equal(t, wait, parsed, "the Job's wait %q", got)
				}
				create, update = "", ""
			}
			encoded, err := json.Marshal(map[string]any{"inputs": inputs, "create": create, "update": update, "delete": timeouts.GetDelete()})
			require.NoError(t, err)
			key := r.Type + " " + r.Name
			require.NotContains(t, rendered, key)
			rendered[key] = string(encoded)
		}
		return rendered
	}
	deadline := func(seconds int) func(*gcp.DispatchArgs) {
		return func(a *gcp.DispatchArgs) { a.MigrateDeadlineSeconds = pulumi.IntRef(seconds) }
	}
	unset := render(runDispatchWithMigrateStep(t, nil), 1800, 30*time.Minute)
	require.Equal(t, unset, render(runDispatchWithMigrateStep(t, deadline(300)), 300, 300*time.Second))
	require.Equal(t, unset, render(runDispatchWithMigrateStep(t, deadline(120)), 120, 120*time.Second))
	require.Equal(t, unset, render(runDispatchWithMigrateStep(t, deadline(150)), 150, 150*time.Second))
	const ceiling = 9223372036 // math.MaxInt64 / int64(time.Second): the longest wait Pulumi reads
	require.Equal(t, unset, render(runDispatchWithMigrateStep(t, deadline(ceiling)), ceiling, ceiling*time.Second))

	for _, row := range []struct {
		name    string
		step    bool
		seconds int
		want    string
	}{
		{"119 seconds", true, 119, "migrateDeadlineSeconds 119 is below 120: the migrate Job's deadline counts its pod's start, the wait for a node, " +
			"the image pull and the proxy sidecar's start, so a shorter one can end the Job before envoy-dispatch migrate runs; leave it unset for 1800"},
		{"a second past the longest wait", true, ceiling + 1, "migrateDeadlineSeconds 9223372037 is above 9223372036, the longest wait Pulumi's " +
			"engine reads as a duration, so the apply would refuse the Job's wait; leave it unset for 1800"},
		{"without migrateStep", false, 300, "migrateDeadlineSeconds is set without migrateStep: it bounds the migrate Job, which only migrateStep " +
			"renders, so it would change nothing; set migrateStep or leave it unset"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			args.MigrateStep = row.step
			deadline(row.seconds)(args)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.want)
			requireInputError(t, err, "migrateDeadlineSeconds")
		})
	}
}

func TestTheMigrateJobsEnvironmentIsTheAppsEnvironment(t *testing.T) {
	t.Parallel()
	m := runDispatchWithMigrateStep(t, func(a *gcp.DispatchArgs) {
		a.PriorityClassName = pulumi.StringRef("example-priority")
		setAzureFederation(a)
	})
	job := renderedPodTemplate(m.One(t, dispatchMigrateJobType))
	app := deploymentPodTemplate(t, m, "example-dispatch")
	jobSpec, appSpec := job["spec"].(map[string]any), app["spec"].(map[string]any)
	require.Equal(t, "example-priority", jobSpec["priorityClassName"])
	for _, key := range []string{"initContainers", "volumes", "serviceAccountName", "priorityClassName"} {
		require.Equal(t, appSpec[key], jobSpec[key], key)
	}
	jobContainer, appContainer := podContainer(t, job, "envoy-dispatch"), podContainer(t, app, "envoy-dispatch")
	for _, key := range []string{"image", "env", "volumeMounts", "resources"} {
		require.Equal(t, appContainer[key], jobContainer[key], key)
	}
	for _, key := range []string{"startupProbe", "readinessProbe", "livenessProbe", "lifecycle"} {
		require.NotContains(t, jobContainer, key)
	}
	jobAnnotations := job["metadata"].(map[string]any)["annotations"].(map[string]any)
	appAnnotations := app["metadata"].(map[string]any)["annotations"].(map[string]any)
	require.Equal(t, appAnnotations, jobAnnotations)
	require.Contains(t, jobAnnotations, "checksum/example-dispatch-dispatch")
	require.Contains(t, jobAnnotations, "checksum/example-dispatch-listener")
}

func TestTheMigrateJobsPodIsOutsideTheAppSelectors(t *testing.T) {
	t.Parallel()
	m := runDispatchWithMigrateStep(t, func(a *gcp.DispatchArgs) { a.AppPdbMinAvailable = pulumi.IntRef(1) })
	job := renderedPodTemplate(m.One(t, dispatchMigrateJobType))
	metadata := job["metadata"].(map[string]any)
	labels := metadata["labels"].(map[string]any)
	require.Equal(t, "false", metadata["annotations"].(map[string]any)["cluster-autoscaler.kubernetes.io/safe-to-evict"])
	service := m.Named(t, "kubernetes:core/v1:Service", "example-dispatch").Inputs["spec"].ObjectValue()["selector"]
	budget := m.Named(t, "kubernetes:policy/v1:PodDisruptionBudget", "example-dispatch").Inputs["spec"].ObjectValue()["selector"].ObjectValue()["matchLabels"]
	for _, selector := range []resource.PropertyValue{service, budget} {
		wanted := normalizedProperty(selector).(map[string]any)
		require.NotEmpty(t, wanted)
		require.NotSubset(t, labels, wanted)
	}
	policy := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", dispatchMigrateJobName)
	spec := normalizedProperty(policy.Inputs["spec"]).(map[string]any)
	require.Equal(t, labels, spec["podSelector"].(map[string]any)["matchLabels"])
	require.Equal(t, []any{"Ingress"}, spec["policyTypes"])
	require.Empty(t, spec["ingress"])
}

func TestTheAppDeploymentDependsOnTheMigrateJob(t *testing.T) {
	t.Parallel()
	inputs := dispatchConstructBaseInputs()
	inputs["migrateStep"] = property.New(true)
	m, _, err := constructDispatch(t, inputs, false)
	require.NoError(t, err)
	job := m.Named(t, dispatchMigrateJobType, dispatchMigrateJobName)
	require.Subset(t, job.RPC.GetDependencies(), []string{
		dispatchConstructChildURN("gcp:sql/database:Database", "example-dispatch"),
		dispatchConstructChildURN("gcp:sql/user:User", "example-dispatch"),
		dispatchConstructChildURN("kubernetes:core/v1:ServiceAccount", "example-dispatch"),
		dispatchConstructChildURN("kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass", "example-dispatch-nats-seed"),
		dispatchConstructChildURN("kubernetes:networking.k8s.io/v1:NetworkPolicy", dispatchMigrateJobName),
	})
	jobURN := dispatchConstructChildURN(dispatchMigrateJobType, dispatchMigrateJobName)
	app := m.Named(t, deploymentType, "example-dispatch")
	require.Contains(t, app.RPC.GetDependencies(), jobURN)
	require.NotEmpty(t, job.RPC.GetProvider())
	require.Equal(t, app.RPC.GetProvider(), job.RPC.GetProvider())
	for _, name := range []string{"example-dispatch-listener", "example-dispatch-tailnet"} {
		require.NotContains(t, m.Named(t, deploymentType, name).RPC.GetDependencies(), jobURN)
	}
}

func TestAFailedMigrateJobRegistersNoAppDeployment(t *testing.T) {
	t.Parallel()
	m := newMocks()
	m.RegistrationError = func(args pulumi.MockResourceArgs) error {
		if args.TypeToken == dispatchMigrateJobType {
			return errors.New("migrate job failed")
		}
		return nil
	}
	args := dispatchArgs()
	args.MigrateStep = true
	err := runDispatchOnMocks(t, m, "example-dispatch", args, newGCPProvider, newRandomProvider, newTailscaleProvider)
	require.ErrorContains(t, err, "migrate job failed")
	m.One(t, dispatchMigrateJobType)
	var deployments []string
	for _, r := range m.Registrations() {
		if r.Type == deploymentType {
			deployments = append(deployments, r.Name)
		}
	}
	require.ElementsMatch(t, []string{"example-dispatch-tailnet", "example-dispatch-listener"}, deployments)
}

// The step pod's probes and proxy sidecar are held to their values beside its golden, which is
// rewritten with the code it records.
func TestTheMigrateStepSetsTheStepSettingAndTheProbes(t *testing.T) {
	t.Parallel()
	m := runDispatchWithMigrateStep(t, nil)
	require.Equal(t, "on", appEnv(t, m)["DISPATCH_MIGRATE_STEP"])
	requirePodGolden(t, m, "example-dispatch", dispatchMigratePodGolden)
	app := deploymentPodTemplate(t, m, "example-dispatch")
	container := podContainer(t, app, "envoy-dispatch")
	require.Equal(t, map[string]any{
		"exec":                map[string]any{"command": []any{"curl", "-fsS", "http://127.0.0.1:8766/readyz"}},
		"initialDelaySeconds": 2.0,
		"periodSeconds":       5.0,
		"timeoutSeconds":      2.0,
		"failureThreshold":    3.0,
	}, container["readinessProbe"])
	require.Equal(t, map[string]any{
		"exec":             map[string]any{"command": []any{"curl", "-fsS", "http://127.0.0.1:8766/livez"}},
		"periodSeconds":    2.0,
		"timeoutSeconds":   2.0,
		"failureThreshold": 30.0,
	}, container["startupProbe"])
	requireProxySidecar(t, app)
	requireAppAwaitCoversItsStart(t, m)
}

func TestARolloutChangeChangesTheMigrateJobsTemplate(t *testing.T) {
	t.Parallel()
	base := runDispatchWithMigrateStep(t, nil)
	baseJob := renderedPodTemplate(base.One(t, dispatchMigrateJobType))
	baseApp := deploymentPodTemplate(t, base, "example-dispatch")
	for _, name := range []string{"image", "env", "secret checksum", "unchanged"} {
		t.Run(name, func(t *testing.T) {
			args := dispatchArgs()
			args.MigrateStep = true
			m := newMocks()
			switch name {
			case "image":
				args.EnvoyImage = strings.Replace(args.EnvoyImage, "envoy@", "envoy-next@", 1)
			case "env":
				args.ParentStatusRuleProjects = []string{"ACME"}
			case "secret checksum":
				compute := m.Computed
				m.Computed = func(r pulumi.MockResourceArgs) (string, resource.PropertyMap) {
					id, out := compute(r)
					if r.TypeToken == "kubernetes:core/v1:Secret" && r.Name == "example-dispatch-dispatch" {
						out["metadata"] = resource.NewProperty(registeredMetadataWith(r, "resourceVersion", "new-resource-version"))
					}
					return id, out
				}
			}
			require.NoError(t, runDispatchOnMocks(t, m, "example-dispatch", args, newGCPProvider, newRandomProvider, newTailscaleProvider))
			job := renderedPodTemplate(m.Named(t, dispatchMigrateJobType, dispatchMigrateJobName))
			app := deploymentPodTemplate(t, m, "example-dispatch")
			if name == "unchanged" {
				require.Equal(t, baseApp, app)
				require.Equal(t, baseJob, job)
			} else {
				require.NotEqual(t, baseApp, app)
				require.NotEqual(t, baseJob, job)
			}
		})
	}
}
