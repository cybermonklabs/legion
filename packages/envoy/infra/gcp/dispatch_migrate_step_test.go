package gcp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	dispatchMigrateJobType = "kubernetes:batch/v1:Job"
	dispatchMigrateJobName = "migrate-example-dispatch"
)

func TestDispatchWithoutTheMigrateStepRendersNoMigrationJob(t *testing.T) {
	t.Parallel()
	type rendered struct {
		inputs         any
		dependencies   []string
		create, update string
	}
	for _, shape := range []struct {
		name string
		args func() *gcp.DispatchArgs
	}{
		{"one app Deployment", dispatchArgs},
		{"roles", rolloutArgs},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			render := func(step *bool) map[string]rendered {
				t.Helper()
				args := shape.args()
				args.MigrateStep = step
				m, err := runDispatchNamed(t, args.Hostname, args, true)
				require.NoError(t, err)
				objects := map[string]rendered{}
				for _, r := range m.Registrations() {
					timeouts := r.RPC.GetCustomTimeouts()
					objects[r.Type+"::"+r.Name] = rendered{
						normalizedProperty(resource.NewProperty(r.Inputs)),
						slices.Sorted(slices.Values(r.RPC.GetDependencies())), timeouts.GetCreate(), timeouts.GetUpdate(),
					}
				}
				return objects
			}
			unset, on, off := render(nil), render(pulumi.BoolRef(true)), render(pulumi.BoolRef(false))
			require.Equal(t, on, unset, "unset renders what true renders")

			hostname := shape.args().Hostname
			job := dispatchMigrateJobType + "::migrate-" + hostname
			policy := "kubernetes:networking.k8s.io/v1:NetworkPolicy::migrate-" + hostname
			for _, key := range []string{job, policy} {
				require.Contains(t, on, key)
				delete(on, key)
			}
			for key, object := range on {
				object.dependencies = slices.DeleteFunc(object.dependencies, func(urn string) bool { return strings.HasSuffix(urn, job) })
				on[key] = object
			}
			require.Equal(t, on, off, "false renders the same without the Job, its policy and every wait for it")
		})
	}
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

func runDispatchWithMigrateStep(t *testing.T, edit func(*gcp.DispatchArgs)) *pulumitest.Mocks {
	t.Helper()
	args := dispatchArgs()
	args.MigrateStep = pulumi.BoolRef(true)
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

func TestTheMigrateStepRendersAJobOfTheAppPod(t *testing.T) {
	t.Parallel()
	m := runDispatchWithMigrateStep(t, nil)
	job := m.One(t, dispatchMigrateJobType)
	require.Equal(t, dispatchMigrateJobName, job.Name)
	got, err := json.MarshalIndent(normalizedProperty(resource.NewProperty(job.Inputs)), "", "  ")
	require.NoError(t, err)
	require.Equal(t, readGolden(t, "dispatch-migrate-job.golden"), string(got)+"\n")
	timeouts := job.RPC.GetCustomTimeouts()
	require.Equal(t, "30m", timeouts.GetCreate())
	require.Equal(t, "30m", timeouts.GetUpdate())
	require.Empty(t, timeouts.GetDelete())
	require.Equal(t, []string{"*"}, job.RPC.GetReplaceOnChanges())
	require.False(t, job.RPC.GetDeleteBeforeReplace())
}

func TestTheMigrateDeadlineSetsTheJobsDeadlineAndItsWait(t *testing.T) {
	t.Parallel()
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
	const ceiling = 9223372036
	require.Equal(t, unset, render(runDispatchWithMigrateStep(t, deadline(ceiling)), ceiling, ceiling*time.Second))

	for _, row := range []struct {
		name    string
		step    *bool
		seconds int
		want    string
	}{
		{"119 seconds", nil, 119, "migrateDeadlineSeconds 119 is below 120: the migrate Job's deadline counts its pod's start, the wait for a node, " +
			"the image pull and the proxy sidecar's start, so a shorter one can end the Job before envoy-dispatch migrate runs; leave it unset for 1800"},
		{"a second past the longest wait", pulumi.BoolRef(true), ceiling + 1, "migrateDeadlineSeconds 9223372037 is above 9223372036, the longest wait Pulumi's " +
			"engine reads as a duration, so the apply would refuse the Job's wait; leave it unset for 1800"},
		{"migrateStep false", pulumi.BoolRef(false), 300, "migrateDeadlineSeconds is set beside migrateStep false: it bounds the migrate Job, which " +
			"migrateStep false leaves out, so it would change nothing; unset one of them"},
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

	for _, seconds := range []int{119, 120} {
		t.Run(fmt.Sprintf("preview at %d seconds", seconds), func(t *testing.T) {
			args := dispatchArgs()
			args.MigrateStep = pulumi.BoolRef(true)
			deadline(seconds)(args)
			m := newMocks()
			m.Preview = true
			err := runDispatchOnMocks(t, m, args.Hostname, args, newGCPProvider, newRandomProvider, newTailscaleProvider)
			if seconds == 119 {
				require.ErrorContains(t, err, "migrateDeadlineSeconds 119 is below 120")
				require.ElementsMatch(t, dispatchProvidersOnly, m.Types())
				return
			}
			require.NoError(t, err)
			spec := m.One(t, dispatchMigrateJobType).Inputs["spec"].ObjectValue()
			require.InDelta(t, 120, spec["activeDeadlineSeconds"].NumberValue(), 0)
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
	args.MigrateStep = pulumi.BoolRef(true)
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

func TestTheMigrateStepSetsTheStepSettingAndTheProbes(t *testing.T) {
	t.Parallel()
	m := runDispatchWithMigrateStep(t, nil)
	require.Equal(t, "on", appEnv(t, m)["DISPATCH_MIGRATE_STEP"])
	requirePodGolden(t, m, "example-dispatch", "dispatch-pod.golden")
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
			args.MigrateStep = pulumi.BoolRef(true)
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
