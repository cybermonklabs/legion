package gcp_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/buckets"
	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const hubBucketsJobType = "kubernetes:batch/v1:Job"

func clusteredBucketInputs() map[string]property.Value {
	in := clusteredPlainInputs()
	in["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	in["clientNamespaces"] = stringArray("dispatch")
	in["natsReplicas"] = property.New(float64(3))
	in["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	in["bucketProvisioning"] = property.New(property.NewMap(map[string]property.Value{
		"seedSecretName": property.New("bucket-operator").WithDependencies([]resource.URN{upstream}),
		"seedSecretKey":  property.New("nats-seed"),
	}))
	return in
}

func accountsWithAListener(step natslayout.Step) func() *gcp.ClusteredNatsHubArgs {
	return func() *gcp.ClusteredNatsHubArgs {
		args := accountLayoutArgs()
		args.Tailnet = clusteredArgs().Tailnet
		standaloneListener(args)
		args.AccountLayout = string(step)
		args.Users = slices.DeleteFunc(args.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
		return args
	}
}

func TestClusteredHubBucketProvisioningChecksOperatorModes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		args    func() *gcp.ClusteredNatsHubArgs
		refusal []string
	}{
		{"held render", func() *gcp.ClusteredNatsHubArgs {
			args := heldRenderArgs()
			args.HeldRender = true
			return args
		}, []string{"heldRender"}},
		{"operator-made streams with a callout", func() *gcp.ClusteredNatsHubArgs {
			args := clusteredArgs()
			args.Users = append(args.Users, authServiceUser())
			args.AuthCallout, args.StreamsOperatorMade = authCallout(), pulumi.BoolRef(true)
			return args
		}, []string{"streamsOperatorMade", "authCallout"}},
		{"accounts at first-hold", accountsWithAListener(natslayout.StepFirstHold), []string{"accountLayout"}},
		{"accounts at containment", accountsWithAListener(natslayout.StepContainment), []string{"accountLayout"}},
		{"accounts at native", accountsWithAListener(natslayout.StepNative), []string{"accountLayout"}},
		{"operator-made streams without a callout", func() *gcp.ClusteredNatsHubArgs {
			args := clusteredArgs()
			args.StreamsOperatorMade = pulumi.BoolRef(true)
			return args
		}, nil},
		{"callout with automatic stream creation", func() *gcp.ClusteredNatsHubArgs {
			args := clusteredArgs()
			args.Users = append(args.Users, authServiceUser())
			args.AuthCallout = authCallout()
			return args
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			if args.AccountLayout == "" {
				_, err := gcp.ResolveClusteredNatsHub(args)
				require.NoError(t, err, "the operating mode is valid by itself")
			}
			args.BucketProvisioning = &gcp.BucketProvisioningArgs{
				SeedSecretName: pulumi.String("bucket-operator"),
				SeedSecretKey:  "nats-seed",
			}
			_, err := gcp.ResolveClusteredNatsHub(args)
			if len(row.refusal) == 0 {
				require.NoError(t, err)
				return
			}
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, "bucketProvisioning", input.Input)
			for _, field := range row.refusal {
				require.ErrorContains(t, err, field)
			}
		})
	}
}

func TestClusteredHubConstructWaitsForCopiedBuckets(t *testing.T) {
	t.Parallel()
	m, resp, err := constructClustered(t, clusteredBucketInputs(), false)
	require.NoError(t, err)
	job := m.One(t, hubBucketsJobType)
	chart := m.One(t, chartType)
	policy := m.Named(t, networkPolicyType, "envoy-nats")
	deployment := m.Named(t, deploymentType, clusteredListenerName)
	require.Contains(t, job.RPC.GetDependencies(), registrationURN(chart))
	require.Contains(t, job.RPC.GetDependencies(), registrationURN(policy))
	require.Contains(t, deployment.RPC.GetDependencies(), registrationURN(job))
	require.Contains(t, job.RPC.GetPropertyDependencies()["spec"].GetUrns(), string(upstream))
	require.Equal(t, "nats://example-nats.envoy.svc.cluster.local:4222", resp.State.Get("serviceUrl").AsString())

	jobSpec := job.Inputs.Mappable()["spec"].(map[string]any)
	annotations := job.Inputs.Mappable()["metadata"].(map[string]any)["annotations"].(map[string]any)
	require.NotContains(t, annotations, "pulumi.com/skipAwait", "Pulumi must wait for Job completion")
	deadline := time.Duration(jobSpec["activeDeadlineSeconds"].(float64)) * time.Second
	require.Positive(t, deadline, "the Job must have a deadline even if no pod can complete")
	timeouts := job.RPC.GetCustomTimeouts()
	for _, timeout := range []string{timeouts.GetCreate(), timeouts.GetUpdate()} {
		wait, err := time.ParseDuration(timeout)
		require.NoError(t, err)
		require.GreaterOrEqual(t, wait, deadline, "Pulumi must give the Job its active deadline")
	}
	template := jobSpec["template"].(map[string]any)
	podSpec := template["spec"].(map[string]any)
	c := podSpec["containers"].([]any)[0].(map[string]any)
	require.Equal(t, listenerImage, c["image"])
	volumes := podSpec["volumes"].([]any)
	require.Len(t, volumes, 1)
	secret := volumes[0].(map[string]any)["secret"].(map[string]any)
	require.Equal(t, "bucket-operator", secret["secretName"])
	require.Len(t, secret["items"], 1)
	seed := secret["items"].([]any)[0].(map[string]any)
	require.Equal(t, "nats-seed", seed["key"])
	mounts := c["volumeMounts"].([]any)
	require.Len(t, mounts, 1)
	mount := mounts[0].(map[string]any)
	require.Equal(t, volumes[0].(map[string]any)["name"], mount["name"])
	runRenderedBucketJob(t, c, mount["mountPath"].(string), seed["path"].(string), resp.State.Get("serviceUrl").AsString())

	labelValues := template["metadata"].(map[string]any)["labels"].(map[string]any)
	labels := make(map[string]string, len(labelValues))
	for k, v := range labelValues {
		labels[k] = v.(string)
	}
	require.NotEmpty(t, labels)
	var matchingRules []any
	for _, rule := range policy.Inputs.Mappable()["spec"].(map[string]any)["ingress"].([]any) {
		if ruleMatchesPod(rule, labels, 4222) {
			matchingRules = append(matchingRules, rule)
		}
	}
	require.NotEmpty(t, matchingRules, "a restrictive hub policy must still admit the Job")
}

func runRenderedBucketJob(t *testing.T, container map[string]any, mountPath, keyPath, serviceURL string) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-infra", Dir: filepath.Join("..", "cmd", "envoy-infra")})
	raw, err := json.Marshal(container)
	require.NoError(t, err)
	var process struct {
		Command []string `json:"command"`
		Args    []string `json:"args"`
	}
	require.NoError(t, json.Unmarshal(raw, &process))
	require.NotEmpty(t, process.Command)
	require.Equal(t, filepath.Base(binary), filepath.Base(process.Command[0]))

	operatorSeed, operator := testnats.User(t)
	readerSeed, reader := testnats.User(t)
	publish, subscribe := buckets.Grant()
	full := &core.Rules{Allow: []string{">"}}
	conf, err := (core.Authorization{Users: []core.User{
		{Name: "bucket-operator", NKey: operator, Publish: &core.Rules{Allow: publish}, Subscribe: &core.Rules{Allow: subscribe}},
		{Name: "test-inspector", NKey: reader, Publish: full, Subscribe: full},
	}}).Render(nil)
	require.NoError(t, err)
	cluster := testnats.StartClusterConfigWithSeed(t, 3, conf, readerSeed)
	uri := cluster.Servers[0].URL()
	args := append(process.Command[1:], process.Args...)
	endpoint := slices.Index(args, serviceURL)
	require.NotEqual(t, -1, endpoint, "the Job must target the hub's service")
	args[endpoint] = uri
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	mounted := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(mounted, keyPath), []byte(operatorSeed), 0600))
	cmd.Env = []string{}
	for name, data := range containerEnv(t, container) {
		value := strings.Replace(data.(string), mountPath+"/", mounted+"/", 1)
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)

	conn, err := testnats.ConnectSeed(t, uri, readerSeed)
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	copied := bus.CopiedBuckets()
	require.NotEmpty(t, copied)
	for _, bucket := range copied {
		info, err := js.StreamInfo("KV_" + bucket)
		require.NoError(t, err, "the Job must create %s", bucket)
		require.Equal(t, len(cluster.Servers), info.Config.Replicas, bucket)
		require.NotNil(t, info.Cluster, bucket)
		require.Len(t, info.Cluster.Replicas, len(cluster.Servers)-1, bucket)
	}
}

func TestClusteredHubOutputLetsAGoConsumerWaitForTheNotificationStream(t *testing.T) {
	m := newMocks()
	const consumerType = "example:index:NatsConsumer"
	err := m.Run(func(ctx *pulumi.Context) error {
		args := clusteredArgs()
		args.BucketProvisioning = &gcp.BucketProvisioningArgs{
			SeedSecretName: pulumi.String("bucket-operator"),
			SeedSecretKey:  "nats-seed",
		}
		hub, err := gcp.NewClusteredNatsHub(ctx, "hub", args)
		if err != nil {
			return err
		}
		return ctx.RegisterResource(consumerType, "consumer", pulumi.Map{"natsUrl": hub.ServiceUrl}, &pulumi.CustomResourceState{})
	})
	require.NoError(t, err)
	listener := m.Named(t, deploymentType, clusteredListenerName)
	consumer := m.One(t, consumerType)
	require.Contains(t, consumer.RPC.GetPropertyDependencies()["natsUrl"].GetUrns(), registrationURN(listener))
}

func registrationURN(r pulumitest.Registration) string {
	parent := resource.URN(r.RPC.GetParent())
	return string(resource.NewURN(parent.Stack(), parent.Project(), parent.QualifiedType(), tokens.Type(r.Type), r.Name))
}

func ruleMatchesPod(rule any, labels map[string]string, port float64) bool {
	r := rule.(map[string]any)
	for _, entry := range r["ports"].([]any) {
		if entry.(map[string]any)["port"] != port {
			continue
		}
		for _, from := range r["from"].([]any) {
			selector, ok := from.(map[string]any)["podSelector"].(map[string]any)
			if !ok {
				continue
			}
			match, ok := selector["matchLabels"].(map[string]any)
			if !ok || len(match) == 0 {
				continue
			}
			all := true
			for k, value := range match {
				all = all && labels[k] == value
			}
			if all {
				return true
			}
		}
	}
	return false
}

func TestClusteredHubConstructFailsWhenBucketJobFails(t *testing.T) {
	m := newMocks()
	m.RegistrationError = func(r pulumi.MockResourceArgs) error {
		if r.TypeToken == hubBucketsJobType {
			return errors.New("bucket operator was refused STREAM.CREATE")
		}
		return nil
	}
	_, err := pulumitest.Construct(t, m, clusteredHubType, "example-clustered-hub", clusteredBucketInputs(), false, nil)
	require.ErrorContains(t, err, "bucket operator was refused STREAM.CREATE")
	for _, r := range m.Registrations() {
		require.False(t, r.Type == deploymentType && r.Name == clusteredListenerName,
			"the listener Deployment was submitted after the bucket Job failed")
	}
}
