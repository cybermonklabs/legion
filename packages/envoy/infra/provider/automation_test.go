//go:build censusautomation

package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/events"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optdestroy"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optpreview"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func TestMain(m *testing.M) { os.Exit(pulumitest.Main(m)) }

func censusAutomationStack(t *testing.T, pluginEnv string, env []string, program pulumi.RunFunc) auto.Stack {
	t.Helper()
	path := os.Getenv(pluginEnv)
	require.NotEmpty(t, path, "declare the prebuilt %s fixture; this test never builds or downloads it", pluginEnv)
	plugin := pulumitest.PluginAt(t, path)
	project := "census-automation"
	values := map[string]string{
		"PULUMI_BACKEND_URL": "file://" + t.TempDir(), "PULUMI_CONFIG_PASSPHRASE": "fixture",
		"PULUMI_SKIP_UPDATE_CHECK": "true", "PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION": "true",
		"PULUMI_DISABLE_REGISTRY_RESOLVE": "true", "PULUMI_IGNORE_AMBIENT_PLUGINS": "true",
	}
	for _, value := range env {
		key, text, found := strings.Cut(value, "=")
		if found {
			values[key] = text
		}
	}
	stack, err := auto.NewStackInlineSource(t.Context(), "test", project, program,
		auto.WorkDir(t.TempDir()), auto.PulumiHome(pulumitest.Home(t)), auto.EnvVars(values),
		auto.Project(workspace.Project{
			Name: tokens.PackageName(project), Runtime: workspace.NewProjectRuntimeInfo("go", nil),
			Plugins: &workspace.Plugins{Providers: []workspace.PluginOptions{{Name: "envoy-infra", Version: "0.0.1", Path: filepath.Dir(plugin)}}},
		}))
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		_, err := stack.Destroy(ctx, optdestroy.Parallel(1))
		require.NoError(t, err)
		require.NoError(t, stack.Workspace().RemoveStack(ctx, stack.Name()))
	})
	return stack
}

func TestLayoutStepReadsItsOwnPriorStackOutputThroughASecretKubeconfig(t *testing.T) {
	var mutex sync.Mutex
	var reads []string
	var configMap map[string]string
	api := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mutex.Lock()
		reads = append(reads, request.Method+" "+request.URL.Path)
		data := configMap
		mutex.Unlock()
		writer.Header().Set("Content-Type", "application/json")
		if data != nil && request.URL.Path == "/api/v1/namespaces/hub/configmaps/envoy-layout-step" {
			_ = json.NewEncoder(writer).Encode(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "envoy-layout-step", "resourceVersion": "1"}, "data": data})
			return
		}
		writer.WriteHeader(http.StatusNotFound)
		fmt.Fprint(writer, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
	}))
	defer api.Close()
	takeReads := func() []string {
		mutex.Lock()
		defer mutex.Unlock()
		taken := reads
		reads = nil
		return taken
	}
	read := []string{"GET /api/v1/namespaces/hub/configmaps/envoy-layout-step", "GET /apis/apps/v1/namespaces/hub/statefulsets/hub"}
	const canary = "layout-kubeconfig-canary"
	kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: " + api.URL + "\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    token: " + canary + "\n"
	stack := censusAutomationStack(t, "ENVOY_CENSUS_UNTAGGED_PLUGIN", nil, func(ctx *pulumi.Context) error {
		ctx.Export("step", pulumi.String("containment"))
		ctx.Export("referenceName", pulumi.String(ctx.Organization()+"/"+ctx.Project()+"/"+ctx.Stack()))
		return nil
	})
	first, err := stack.Up(t.Context(), optup.Parallel(1))
	require.NoError(t, err)
	referenceName, ok := first.Outputs["referenceName"].Value.(string)
	require.True(t, ok)
	require.NotEmpty(t, referenceName)
	require.Empty(t, takeReads())
	stack.Workspace().SetProgram(func(ctx *pulumi.Context) error {
		prior, err := pulumi.NewStackReference(ctx, referenceName, nil)
		if err != nil {
			return err
		}
		answer := ctx.InvokeOutput("envoy-infra:index:readLayoutStep", pulumi.Map{
			"kubeconfig": pulumi.ToSecret(pulumi.String(kubeconfig)), "namespace": pulumi.String("hub"), "statefulSetName": pulumi.String("hub"),
			"lastAppliedStep": prior.GetStringOutput(pulumi.String("step")),
		}, pulumi.StringMapOutput{}, pulumi.InvokeOutputOptions{InvokeOptions: []pulumi.InvokeOption{pulumi.Version("0.0.1")}}).(pulumi.StringMapOutput)
		step := answer.MapIndex(pulumi.String("step"))
		ctx.Export("step", pulumi.Unsecret(step))
		ctx.Export("stepAnswer", step)
		ctx.Export("referenceName", pulumi.String(referenceName))
		return nil
	})
	previewStep := func() any {
		previewEvents := make(chan events.EngineEvent)
		previewedStep := make(chan any, 1)
		go func() {
			var step any
			for event := range previewEvents {
				if outputs := event.ResOutputsEvent; outputs != nil && outputs.Metadata.Type == "pulumi:pulumi:Stack" && outputs.Metadata.New != nil {
					step = outputs.Metadata.New.Outputs["step"]
				}
			}
			previewedStep <- step
		}()
		_, err := stack.Preview(t.Context(), optpreview.EventStreams(previewEvents), optpreview.Parallel(1))
		require.NoError(t, err)
		require.Equal(t, read, takeReads(), "the preview reads the ConfigMap and the StatefulSet live")
		return <-previewedStep
	}
	require.Equal(t, "containment", previewStep())
	second, err := stack.Up(t.Context(), optup.Parallel(1))
	require.NoError(t, err)
	require.Equal(t, read, takeReads(), "the update reads the ConfigMap and the StatefulSet live")
	require.Equal(t, "containment", second.Outputs["step"].Value)
	require.Equal(t, auto.OutputValue{Value: "containment", Secret: true}, second.Outputs["stepAnswer"], "the kubeconfig reaches the invoke as a secret Output, so its answer is secret")
	require.Equal(t, referenceName, second.Outputs["referenceName"].Value)
	requireStoredNowhere(t, &stack, kubeconfig, canary)
	deployment, err := stack.Export(t.Context())
	require.NoError(t, err)
	var state struct {
		Resources []struct {
			URN     string         `json:"urn"`
			Type    string         `json:"type"`
			Outputs map[string]any `json:"outputs"`
		} `json:"resources"`
	}
	require.NoError(t, json.Unmarshal(deployment.Deployment, &state))
	var referenced []map[string]any
	for _, recorded := range state.Resources {
		if recorded.Type == "pulumi:pulumi:StackReference" {
			require.True(t, strings.HasSuffix(recorded.URN, "::"+referenceName), recorded.URN)
			outputs, _ := recorded.Outputs["outputs"].(map[string]any)
			referenced = append(referenced, outputs)
		}
	}
	require.Len(t, referenced, 1, "the second update reads its own stack through one stack reference")
	require.Equal(t, "containment", referenced[0]["step"])
	t.Logf("DIY backend self-reference name: %s", referenceName)

	mutex.Lock()
	configMap = map[string]string{"step": "first-hold", "hold": "backup", "held": "true"}
	mutex.Unlock()
	require.Equal(t, "first-hold", previewStep(), "a preview reads the step while a hold is set")
	held, err := stack.Up(t.Context(), optup.Parallel(1))
	require.NoError(t, err)
	require.Equal(t, read, takeReads(), "the update reads the ConfigMap and the StatefulSet live")
	require.Equal(t, "first-hold", held.Outputs["step"].Value, "an update reads the step while a hold is set")
}

func censusAutomationProperties(fixture *censusfixturetest.Fixture, source, output string) pulumi.Map {
	inputs := pulumi.Map{"source": pulumi.String(source), "dropUsers": pulumi.StringArray{pulumi.String("members")}}
	if source == "output" {
		inputs["censusOutput"] = pulumi.String(output)
		inputs["runId"] = pulumi.String("9007199254740993")
		inputs["attempt"] = pulumi.String("2")
		inputs["commit"] = pulumi.String(censusCommit)
		return inputs
	}
	inputs["live"] = pulumi.Map{
		"kubeconfig": pulumi.ToSecret(pulumi.String(fixture.Kubeconfig)), "hubNamespace": pulumi.String("hub"),
		"censusNamespace": pulumi.String("census"), "statefulSetName": pulumi.String("hub"),
		"brokerUrl": pulumi.String(fixture.BrokerURL), "credentialsFile": pulumi.String(fixture.CredentialsFile),
		"readerServiceAccount": pulumi.String(fixture.ReaderServiceAccount), "brokerAudience": pulumi.String(fixture.BrokerAudience),
	}
	return inputs
}

func censusAutomationProgram(inputs pulumi.Map) pulumi.RunFunc {
	return func(ctx *pulumi.Context) error {
		var gate pulumi.CustomResourceState
		if err := ctx.RegisterResource(censusGateToken, "drop-members", inputs, &gate, pulumi.Version("0.0.1")); err != nil {
			return err
		}
		var dependent pulumi.ProviderResourceState
		return ctx.RegisterResource("pulumi:providers:envoy-infra", "dependent-drop", pulumi.Map{}, &dependent,
			pulumi.Version("0.0.1"), pulumi.DependsOn([]pulumi.Resource{&gate}))
	}
}

func censusAutomationPlan(t *testing.T, path string) apitype.DeploymentPlanV1 {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var plan apitype.DeploymentPlanV1
	require.NoError(t, json.Unmarshal(data, &plan))
	require.NotEmpty(t, plan.ResourcePlans, "%s holds no resource plans", path)
	return plan
}

func censusCheckpoint(t *testing.T, stack *auto.Stack) []byte {
	t.Helper()
	backend := strings.TrimPrefix(stack.Workspace().GetEnvVars()["PULUMI_BACKEND_URL"], "file://")
	files, err := filepath.Glob(filepath.Join(backend, ".pulumi", "stacks", "*", stack.Name()+".json"))
	require.NoError(t, err)
	require.Len(t, files, 1, "the file backend %s holds one checkpoint of %s", backend, stack.Name())
	stored, err := os.ReadFile(files[0])
	require.NoError(t, err)
	return stored
}

func censusStoredValueLocations(t *testing.T, stack *auto.Stack, values ...string) []string {
	t.Helper()
	require.NotEmpty(t, values)
	for index, value := range values {
		require.NotEmpty(t, value, "fixture value %d is empty", index)
	}
	deployment, err := stack.Export(t.Context())
	if err != nil {
		t.Fatal("could not export the stack for the stored-value scan")
	}
	outputs, err := stack.Outputs(t.Context())
	if err != nil {
		t.Fatal("could not read stack outputs for the stored-value scan")
	}
	printed, err := json.Marshal(outputs)
	require.NoError(t, err)
	var locations []string
	for _, surface := range []struct {
		name string
		data []byte
	}{
		{"raw checkpoint", censusCheckpoint(t, stack)},
		{"decrypted deployment", deployment.Deployment},
		{"stack outputs", printed},
	} {
		for index, value := range values {
			if bytes.Contains(surface.data, []byte(value)) {
				locations = append(locations, fmt.Sprintf("%s holds fixture value %d", surface.name, index))
			}
		}
	}
	return locations
}

func requireStoredNowhere(t *testing.T, stack *auto.Stack, values ...string) {
	t.Helper()
	require.Empty(t, censusStoredValueLocations(t, stack, values...), "fixture values must not be stored")
}

func censusPreviewOp(t *testing.T, stack *auto.Stack) apitype.OpType {
	t.Helper()
	stream := make(chan events.EngineEvent)
	op := make(chan apitype.OpType, 1)
	go func() {
		var seen apitype.OpType
		for event := range stream {
			if pre := event.ResourcePreEvent; pre != nil && pre.Metadata.Type == censusGateToken {
				seen = pre.Metadata.Op
			}
		}
		op <- seen
	}()
	_, err := stack.Preview(t.Context(), optpreview.EventStreams(stream), optpreview.Parallel(1))
	require.NoError(t, err)
	return <-op
}

func assertCensusCheckpoint(t *testing.T, stack *auto.Stack, source string) {
	t.Helper()
	stored := censusCheckpoint(t, stack)
	var checkpoint struct {
		Checkpoint struct {
			Latest struct {
				Resources []struct {
					Type, ID        string
					Inputs, Outputs map[string]json.RawMessage
					Dependencies    []string
				}
			}
		}
	}
	require.NoError(t, json.Unmarshal(stored, &checkpoint))
	found := false
	for _, item := range checkpoint.Checkpoint.Latest.Resources {
		if item.Type != censusGateToken {
			continue
		}
		found = true
		require.Equal(t, "drop-members", item.ID)
		for _, key := range []string{"reading", "censusOutput"} {
			require.NotContains(t, item.Outputs, key)
		}
		if source == "output" {
			require.Contains(t, item.Inputs, "censusOutput")
			continue
		}
		require.NotContains(t, item.Inputs, "censusOutput")
		require.NotContains(t, item.Inputs, "reading")
		for _, values := range []map[string]json.RawMessage{item.Inputs, item.Outputs} {
			var live map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(values["live"], &live))
			secret := live
			if _, wholeLiveSecret := live["4dabf18193072939515e22adb298388d"]; !wholeLiveSecret {
				secret = nil
				require.NoError(t, json.Unmarshal(live["kubeconfig"], &secret))
			}
			require.Contains(t, secret, "4dabf18193072939515e22adb298388d", "kubeconfig must be encoded as a Pulumi secret")
			require.Contains(t, secret, "ciphertext")
		}
	}
	require.True(t, found, "checkpoint contains no gate")
}

func TestCensusGateEnginePreviewsWithoutReadingAndRepeatsUpdate(t *testing.T) {
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	stack := censusAutomationStack(t, "ENVOY_CENSUS_TAGGED_PLUGIN", fixture.Env(), censusAutomationProgram(censusAutomationProperties(fixture, "output", "")))
	for _, source := range []string{"output", "live"} {
		stack.Workspace().SetProgram(censusAutomationProgram(censusAutomationProperties(fixture, source, "")))
		path := filepath.Join(t.TempDir(), "preview.json")
		_, err := stack.Preview(t.Context(), optpreview.Plan(path), optpreview.Parallel(1))
		require.NoError(t, err)
		require.Equal(t, censusfixturetest.Effects{}, fixture.Effects())
		plan := censusAutomationPlan(t, path)
		gateURN := resource.URN("urn:pulumi:test::census-automation::" + censusGateToken + "::drop-members")
		dependentURN := resource.URN("urn:pulumi:test::census-automation::pulumi:providers:envoy-infra::dependent-drop")
		require.Contains(t, plan.ResourcePlans, gateURN)
		require.Contains(t, plan.ResourcePlans, dependentURN)
		require.Equal(t, tokens.Type(censusGateToken), plan.ResourcePlans[gateURN].Goal.Type)
		require.Contains(t, plan.ResourcePlans[dependentURN].Goal.Dependencies, gateURN)
		t.Logf("saved %s preview: gate %s; dependent %s", source, gateURN, dependentURN)
		if source == "output" {
			_, err := stack.Up(t.Context(), optup.Plan(path), optup.ContinueOnError(), optup.Parallel(1))
			require.ErrorContains(t, err, "censusOutput")
			require.Equal(t, censusfixturetest.Effects{}, fixture.Effects())
			require.NotContains(t, string(censusCheckpoint(t, &stack)), "::dependent-drop", "a refused gate's dependent is in the checkpoint")
			t.Logf("saved-plan update without reading refused: %v", err)
		}
	}
	for iteration := range 2 {
		_, err := stack.Up(t.Context(), optup.Parallel(1))
		require.NoError(t, err)
		require.Equal(t, (iteration + 1), fixture.Effects().Jobs)
		require.Equal(t, 2*(iteration+1), fixture.Effects().Mints)
		assertCensusCheckpoint(t, &stack, "live")
		require.Contains(t, string(censusCheckpoint(t, &stack)), "::dependent-drop", "a passed gate's dependent is absent from the checkpoint")
		requireStoredNowhere(t, &stack, fixture.MintedTokens()...)
	}
	before := fixture.Effects()
	require.Equal(t, apitype.OpUpdate, censusPreviewOp(t, &stack), "a preview of the existing live gate updates it in place")
	require.Equal(t, before, fixture.Effects(), "a preview of the existing live gate reads nothing")
	stack.Workspace().SetProgram(censusAutomationProgram(censusAutomationProperties(fixture, "output", "")))
	_, err = stack.Up(t.Context(), optup.ContinueOnError(), optup.Parallel(1))
	require.ErrorContains(t, err, "census_output: censusOutput is required for source=output")
	require.Equal(t, before, fixture.Effects())
	good := censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit)
	stack.Workspace().SetProgram(censusAutomationProgram(censusAutomationProperties(fixture, "output", good)))
	_, err = stack.Up(t.Context(), optup.Parallel(1))
	require.NoError(t, err)
	require.Equal(t, before, fixture.Effects())
	assertCensusCheckpoint(t, &stack, "output")
	requireStoredNowhere(t, &stack, fixture.MintedTokens()...)
	stack.Workspace().SetProgram(censusAutomationProgram(censusAutomationProperties(fixture, "output", "")))
	require.Equal(t, apitype.OpUpdate, censusPreviewOp(t, &stack), "a preview of the existing given gate with no output updates it in place and judges nothing")
	require.Equal(t, before, fixture.Effects())
}

func TestCensusGateEngineTokenScanFindsSecretResourceProperties(t *testing.T) {
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	stack := censusAutomationStack(t, "ENVOY_CENSUS_TAGGED_PLUGIN", fixture.Env(),
		censusAutomationProgram(censusAutomationProperties(fixture, "live", "")))
	_, err = stack.Up(t.Context(), optup.Parallel(1))
	require.NoError(t, err)
	minted := fixture.MintedTokens()
	require.NotEmpty(t, minted)
	requireStoredNowhere(t, &stack, minted...)
	benign := make([]string, len(minted))
	var want []string
	for index := range minted {
		benign[index] = "fixture-value-not-minted"
		want = append(want, fmt.Sprintf("decrypted deployment holds fixture value %d", index))
	}
	good := censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit)
	for _, row := range []struct {
		name   string
		values []string
		leaked bool
	}{
		{"valid twin", benign, false},
		{"minted values in a secret resource property", minted, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stack.Workspace().SetProgram(func(ctx *pulumi.Context) error {
				if err := censusAutomationProgram(censusAutomationProperties(nil, "output", good))(ctx); err != nil {
					return err
				}
				var control pulumi.ResourceState
				if err := ctx.RegisterComponentResource("census-fixture:index:SecretProperty", "secret-property-control", &control); err != nil {
					return err
				}
				values := make(pulumi.Array, len(row.values))
				for index, value := range row.values {
					values[index] = pulumi.String(value)
				}
				return ctx.RegisterResourceOutputs(&control, pulumi.Map{"unlistedProperty": pulumi.ToSecret(values)})
			})
			_, err := stack.Up(t.Context(), optup.Parallel(1))
			require.NoError(t, err)
			assertCensusCheckpoint(t, &stack, "output")
			if row.leaked {
				require.Equal(t, want, censusStoredValueLocations(t, &stack, minted...),
					"the scan must find every minted value despite encryption, an unlisted property name and absent stack outputs")
			} else {
				requireStoredNowhere(t, &stack, minted...)
			}
		})
	}
}

func TestCensusGateEngineRefusesOutputThatIsNotJSONOnlyAtTheUpdate(t *testing.T) {
	good := censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit)
	stack := censusAutomationStack(t, "ENVOY_CENSUS_TAGGED_PLUGIN", []string{"ENVOY_TEST_HUB_RULE=" + censusTestRule},
		censusAutomationProgram(censusAutomationProperties(nil, "output", good)))
	_, err := stack.Up(t.Context(), optup.Parallel(1))
	require.NoError(t, err)
	stack.Workspace().SetProgram(censusAutomationProgram(censusAutomationProperties(nil, "output", "not JSON")))
	require.Equal(t, apitype.OpUpdate, censusPreviewOp(t, &stack), "a preview of the existing given gate with output that is not JSON judges nothing")
	_, err = stack.Up(t.Context(), optup.Parallel(1))
	require.ErrorContains(t, err, "census_output: censusOutput is not a valid census envelope")
}

func TestCensusGateEngineChecksEachInputRuleOnANewAndAnExistingGate(t *testing.T) {
	good := censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit)
	given := func() pulumi.Map { return censusAutomationProperties(nil, "output", good) }
	live := func() pulumi.Map {
		return pulumi.Map{"source": pulumi.String("live"), "dropUsers": pulumi.StringArray{pulumi.String("members")}, "live": pulumi.Map{
			"kubeconfig": pulumi.ToSecret(pulumi.String("not read by a check")), "hubNamespace": pulumi.String("hub"),
			"censusNamespace": pulumi.String("census"), "statefulSetName": pulumi.String("hub"),
			"brokerUrl": pulumi.String("https://broker.example"), "credentialsFile": pulumi.String("/not-opened/credentials.json"),
			"readerServiceAccount": pulumi.String("reader@example.iam.gserviceaccount.com"), "brokerAudience": pulumi.String("example-broker"),
		}}
	}
	with := func(inputs pulumi.Map, change func(pulumi.Map)) func() pulumi.Map {
		return func() pulumi.Map { change(inputs); return inputs }
	}
	rows := []struct {
		name, field, refusal string
		inputs               func() pulumi.Map
	}{
		{"its own inputs", "", "", given},
		{"live inputs", "", "", live},
		{"source neither live nor output", "source", "must be live or output", with(given(), func(m pulumi.Map) { m["source"] = pulumi.String("given") })},
		{"blank drop user", "dropUsers", "nonempty identities", with(given(), func(m pulumi.Map) { m["dropUsers"] = pulumi.StringArray{pulumi.String(" ")} })},
		{"no drop identity", "dropKinds or dropUsers", "at least one identity", with(given(), func(m pulumi.Map) { delete(m, "dropUsers") })},
		{"run that is not decimal text", "runId", "decimal text", with(given(), func(m pulumi.Map) { m["runId"] = pulumi.String("1x") })},
		{"attempt that is not positive decimal text", "attempt", "positive decimal text", with(given(), func(m pulumi.Map) { m["attempt"] = pulumi.String("0") })},
		{"commit that is not lowercase", "commit", "40-character lowercase hexadecimal", with(given(), func(m pulumi.Map) { m["commit"] = pulumi.String(strings.Repeat("A", 40)) })},
		{"given gate with a live object", "live", "belongs only to source=live", with(given(), func(m pulumi.Map) { m["live"] = live()["live"] })},
		{"live gate without a live object", "live", "requires live", with(live(), func(m pulumi.Map) { delete(m, "live") })},
		{"live gate with an output field", "runId", "belongs only to source=output", with(live(), func(m pulumi.Map) { m["runId"] = pulumi.String("9007199254740993") })},
		{"live gate with a blank field", "live.brokerUrl", "is required", with(live(), func(m pulumi.Map) { m["live"].(pulumi.Map)["brokerUrl"] = pulumi.String(" ") })},
	}
	stack := censusAutomationStack(t, "ENVOY_CENSUS_TAGGED_PLUGIN", []string{"ENVOY_TEST_HUB_RULE=" + censusTestRule}, censusAutomationProgram(given()))
	preview := func(t *testing.T, inputs pulumi.Map, field, refusal string) {
		t.Helper()
		stack.Workspace().SetProgram(censusAutomationProgram(inputs))
		_, err := stack.Preview(t.Context(), optpreview.Parallel(1))
		if refusal == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, field)
			require.ErrorContains(t, err, refusal)
		}
	}
	for _, row := range rows {
		t.Run("new gate with "+row.name, func(t *testing.T) {
			preview(t, row.inputs(), row.field, row.refusal)
		})
	}
	stack.Workspace().SetProgram(censusAutomationProgram(given()))
	_, err := stack.Up(t.Context(), optup.Parallel(1))
	require.NoError(t, err)
	for _, row := range rows {
		t.Run("existing gate with "+row.name, func(t *testing.T) {
			preview(t, row.inputs(), row.field, row.refusal)
		})
	}
}

func TestUntaggedCensusPluginIgnoresFixtureBuildRule(t *testing.T) {
	output := censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit)
	stack := censusAutomationStack(t, "ENVOY_CENSUS_UNTAGGED_PLUGIN", []string{"ENVOY_TEST_HUB_RULE=" + censusTestRule},
		censusAutomationProgram(censusAutomationProperties(nil, "output", output)))
	_, err := stack.Up(t.Context(), optup.Parallel(1))
	require.ErrorContains(t, err, "server_build")
}
