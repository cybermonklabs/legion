package gcp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natslayout"
)

const hubBucketsJobType = "kubernetes:batch/v1:Job"

func clusteredBucketInputs() map[string]property.Value {
	in := clusteredPlainInputs()
	in["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	in["clientNamespaces"] = stringArray("dispatch")
	in["natsReplicas"] = property.New(float64(3))
	in["tailnetAuthKey"] = property.New(authKey).WithSecret(true)
	in["authCallout"] = property.New(property.NewMap(map[string]property.Value{
		"issuer": property.New(calloutIssuer), "xkey": property.New(calloutXKey), "serviceUser": property.New("example-host-a"),
	}))
	in["tailnet"] = property.New(property.NewMap(map[string]property.Value{
		"serviceName":    property.New("envoy-hub"),
		"tailnetDnsName": property.New("example-tailnet.ts.net"),
		"tags":           stringArray("tag:envoy-hub-host"),
		"tailscaleImage": property.New(tailscaleImage),
		"listener": property.New(property.NewMap(map[string]property.Value{
			"image":        property.New(listenerImage),
			"natsAudience": property.New(clusteredNatsAudience),
		})),
	}))
	in["bucketProvisioning"] = property.New(property.NewMap(map[string]property.Value{}))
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
	tokenHub := func() *gcp.ClusteredNatsHubArgs { return tokenClusteredHub(clusteredListenerPlacements()[0].edit) }
	for _, row := range []struct {
		name         string
		args         func() *gcp.ClusteredNatsHubArgs
		provisioning gcp.BucketProvisioningArgs
		input        string
		refusal      []string
	}{
		{"held render", func() *gcp.ClusteredNatsHubArgs {
			args := heldRenderArgs()
			args.HeldRender = true
			return args
		}, gcp.BucketProvisioningArgs{}, "bucketProvisioning", []string{"heldRender"}},
		{"operator-made streams with a callout", func() *gcp.ClusteredNatsHubArgs {
			args := tokenHub()
			args.StreamsOperatorMade = pulumi.BoolRef(true)
			return args
		}, gcp.BucketProvisioningArgs{}, "bucketProvisioning", []string{"streamsOperatorMade", "authCallout"}},
		{"accounts at first-hold", accountsWithAListener(natslayout.StepFirstHold), gcp.BucketProvisioningArgs{}, "bucketProvisioning", []string{"accountLayout"}},
		{"accounts at containment", accountsWithAListener(natslayout.StepContainment), gcp.BucketProvisioningArgs{}, "bucketProvisioning", []string{"accountLayout"}},
		{"accounts at native", accountsWithAListener(natslayout.StepNative), gcp.BucketProvisioningArgs{}, "bucketProvisioning", []string{"accountLayout"}},
		{"a seeded listener without a callout", clusteredArgs, gcp.BucketProvisioningArgs{}, "bucketProvisioning", []string{"tailnet.listener.natsAudience", "projected token"}},
		{"a seeded listener with a callout", calloutClusteredHubWithTailnet, gcp.BucketProvisioningArgs{}, "bucketProvisioning", []string{"tailnet.listener.natsAudience"}},
		{"the removed seed secret", tokenHub, gcp.BucketProvisioningArgs{SeedSecretName: "bucket-operator"}, "bucketProvisioning.seedSecretName",
			[]string{"bucketProvisioning.seedSecretName was removed", "tailnet.listener.natsAudience"}},
		{"the removed seed key", tokenHub, gcp.BucketProvisioningArgs{SeedSecretKey: "nats-seed"}, "bucketProvisioning.seedSecretKey",
			[]string{"bucketProvisioning.seedSecretKey was removed"}},
		{"a token listener with automatic stream creation", tokenHub, gcp.BucketProvisioningArgs{}, "", nil},
		{"a token listener of the hub's own", func() *gcp.ClusteredNatsHubArgs { return tokenClusteredHub(clusteredListenerPlacements()[1].edit) },
			gcp.BucketProvisioningArgs{}, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			if args.AccountLayout == "" {
				_, err := gcp.ResolveClusteredNatsHub(args)
				require.NoError(t, err, "the operating mode is valid by itself")
			}
			provisioning := row.provisioning
			args.BucketProvisioning = &provisioning
			_, err := gcp.ResolveClusteredNatsHub(args)
			if len(row.refusal) == 0 {
				require.NoError(t, err)
				return
			}
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, row.input, input.Input, "%v", err)
			for _, field := range row.refusal {
				require.ErrorContains(t, err, field)
			}
		})
	}
}

func calloutClusteredHubWithTailnet() *gcp.ClusteredNatsHubArgs {
	args := calloutClusteredHub()
	clusteredListenerPlacements()[0].edit(args)
	return args
}

func TestClusteredHubConstructWaitsForCopiedBuckets(t *testing.T) {
	t.Parallel()
	m, resp, err := constructClustered(t, clusteredBucketInputs(), false)
	require.NoError(t, err)
	job := m.One(t, hubBucketsJobType)
	chart := m.One(t, chartType)
	policy := m.Named(t, networkPolicyType, "envoy-nats")
	deployment := m.Named(t, deploymentType, clusteredListenerName)
	account := m.Named(t, serviceAccountType, "envoy-nats-buckets")
	require.Contains(t, job.RPC.GetDependencies(), registrationURN(chart))
	require.Contains(t, job.RPC.GetDependencies(), registrationURN(policy))
	require.Contains(t, job.RPC.GetDependencies(), registrationURN(account))
	require.Contains(t, deployment.RPC.GetDependencies(), registrationURN(job))
	require.Equal(t, "nats://example-nats.envoy.svc.cluster.local:4222", resp.State.Get("serviceUrl").AsString())
	require.Equal(t, false, account.Inputs.Mappable()["automountServiceAccountToken"])
	require.Equal(t, "envoy", account.Inputs.Mappable()["metadata"].(map[string]any)["namespace"])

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
	require.Equal(t, "envoy-nats-buckets", podSpec["serviceAccountName"], "the Job signs in as a ServiceAccount of its own, which the broker lists as buckets")
	require.Equal(t, false, podSpec["automountServiceAccountToken"])
	c := podSpec["containers"].([]any)[0].(map[string]any)
	require.Equal(t, listenerImage, c["image"])
	require.NotContains(t, c, "env", "the Job is handed no seed")
	require.Equal(t, []any{map[string]any{"name": "nats-token", "projected": map[string]any{"sources": []any{
		map[string]any{"serviceAccountToken": map[string]any{"audience": clusteredNatsAudience, "expirationSeconds": 3600.0, "path": "nats-token"}},
	}}}}, podSpec["volumes"], "one volume, the projected token of the Job's own ServiceAccount, and no Secret")
	require.Equal(t, []any{map[string]any{"name": "nats-token", "mountPath": "/var/run/secrets/envoy", "readOnly": true}}, c["volumeMounts"])
	runRenderedBucketJob(t, c, "/var/run/secrets/envoy/nats-token", resp.State.Get("serviceUrl").AsString())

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

func runRenderedBucketJob(t *testing.T, container map[string]any, tokenPath, serviceURL string) {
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

	token := "example-header.example-payload.example_signature-0"
	readerSeed, reader := testnats.User(t)
	publish, subscribe := buckets.Grant()
	service := testnats.Grant{Publish: testnats.GrantRules{Allow: publish}, Subscribe: testnats.GrantRules{Allow: subscribe}}
	full := testnats.Grant{Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{">"}}}
	conf := fmt.Sprintf("authorization {\n  users = [\n    { user: %q, password: %q, permissions: %s },\n    { nkey: %q, permissions: %s }\n  ]\n}\n",
		natscred.ServiceUser, token, service.Config(), reader, full.Config())
	cluster := testnats.StartClusterConfigWithSeed(t, 3, conf, readerSeed)
	uri := cluster.Servers[0].URL()
	args := append(process.Command[1:], process.Args...)
	endpoint := slices.Index(args, serviceURL)
	require.NotEqual(t, -1, endpoint, "the Job must target the hub's service")
	args[endpoint] = uri
	file := slices.Index(args, tokenPath)
	require.NotEqual(t, -1, file, "the Job reads the projected token")
	require.Equal(t, "--token-file", args[file-1])
	args[file] = filepath.Join(t.TempDir(), "nats-token")
	require.NoError(t, os.WriteFile(args[file], []byte(token), 0o600))
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Env = []string{}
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
		args := tokenClusteredHub(clusteredListenerPlacements()[0].edit)
		args.BucketProvisioning = &gcp.BucketProvisioningArgs{}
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
