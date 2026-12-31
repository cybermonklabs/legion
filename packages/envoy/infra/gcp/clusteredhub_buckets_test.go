package gcp_test

import (
	"errors"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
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

func TestClusteredHubConstructWaitsForCopiedBuckets(t *testing.T) {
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
	template := jobSpec["template"].(map[string]any)
	podSpec := template["spec"].(map[string]any)
	c := podSpec["containers"].([]any)[0].(map[string]any)
	require.Equal(t, listenerImage, c["image"])
	require.Equal(t, []any{"/usr/local/bin/envoy-infra"}, c["command"])
	require.Equal(t, []any{"buckets", "create", "--nats", "nats://example-nats.envoy.svc.cluster.local:4222", "--replicas", "3"}, c["args"])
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
	require.Equal(t, mount["mountPath"].(string)+"/"+seed["path"].(string), containerEnv(t, c)["NATS_NKEY_SEED_FILE"])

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
}
