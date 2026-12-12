package aws_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// renderedBroker is what the oracle's aws:SecretsBroker registers, by logical name, with change
// applied to the oracle's inputs first when it is not nil: every script the broker's script tests
// run is read from it, as the component renders it, never copied.
func renderedBroker(t *testing.T, change func(*envoyaws.SecretsBrokerArgs)) map[string]pulumitest.Registration {
	t.Helper()
	m := newBrokerMocks(t)
	args, _ := brokerArgsFromValues(t)
	args.Adopt = true
	if change != nil {
		change(args)
	}
	require.NoError(t, runBroker(t, m, args))
	return brokerChildren(t, m)
}

// withMasterSecrets answers the broker's Aurora cluster with secrets as its masterUserSecrets, or
// with no masterUserSecrets at all when secrets is nil, as a preview of the cluster's create does.
func withMasterSecrets(m *pulumitest.Mocks, secrets []resource.PropertyValue) {
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		if args.TypeToken == "aws:rds/cluster:Cluster" {
			if secrets == nil {
				delete(out, "masterUserSecrets")
			} else {
				out["masterUserSecrets"] = resource.NewProperty(secrets)
			}
		}
		return id, out
	}
}

// knownString is the registration's input key as a known string, and whether it is one.
func knownString(r pulumitest.Registration, key string) (string, bool) {
	v, ok := r.Inputs[resource.PropertyKey(key)]
	if !ok || v.ContainsUnknowns() {
		return "", false
	}
	if v.IsSecret() {
		v = v.SecretValue().Element
	}
	if !v.IsString() {
		return "", false
	}
	return v.StringValue(), true
}

// A preview of the broker's own Aurora cluster, whose create has no master secret yet, leaves what
// reads the master secret's ARN unknown rather than naming a stand-in ARN: the bootstrap's
// execution role's read of the secret, the bootstrap task's containers, and the secret's resource
// policy's secret. The control: the same preview with the cluster's secret known gives each of
// them that ARN, so the check can see a known value.
func TestAPreviewOfTheBrokersClusterLeavesTheMasterSecretUnknown(t *testing.T) {
	t.Parallel()
	const arn = "arn:aws:secretsmanager:" + oracleRegion + ":" + oracleAccount + ":secret:rds!cluster-preview-AbCdEf"
	readers := map[string]string{
		"agent-secrets-db-bootstrap-execution-secret-read": "policy",
		"agent-secrets-db-bootstrap-task":                  "containerDefinitions",
		"agent-secrets-database-master-secret-policy":      "secretArn",
	}
	run := func(t *testing.T, secrets []resource.PropertyValue) map[string]pulumitest.Registration {
		t.Helper()
		m := newBrokerMocks(t)
		m.Preview = true
		withMasterSecrets(m, secrets)
		args, _ := brokerArgsFromValues(t)
		require.NoError(t, runBroker(t, m, args), "a preview of the cluster's create fails")
		return brokerChildren(t, m)
	}

	children := run(t, nil)
	for name, key := range readers {
		r, ok := children[name]
		require.True(t, ok, "aws:SecretsBroker registers %s", name)
		value, known := knownString(r, key)
		require.False(t, known, "%s's %s is %q before the cluster has a master secret, want unknown", name, key, value)
	}

	control := run(t, []resource.PropertyValue{resource.NewObjectProperty(resource.PropertyMap{"secretArn": resource.NewProperty(arn)})})
	for name, key := range readers {
		value, known := knownString(control[name], key)
		require.True(t, known, "control: %s's %s is unknown with the master secret known", name, key)
		require.Contains(t, value, arn, "control: %s's %s names the master secret", name, key)
	}
}

// masterSecretsMarker is set in the copy TestAClusterWithNoMasterSecretFailsTheProgram starts of
// this test binary: the number of master secrets the copy's cluster answers with.
const masterSecretsMarker = "ENVOY_INFRA_TEST_BROKER_MASTER_SECRETS"

// A cluster that answers with no master secret fails the program: the component reads the first
// of the cluster's masterUserSecrets, and an empty list ends the run with the read's index error
// rather than with a bootstrap that names no secret. The failure ends the process, so each case
// runs the component in a copy of this test binary that runs this test alone. The control: the
// same copy with one master secret completes.
func TestAClusterWithNoMasterSecretFailsTheProgram(t *testing.T) {
	if count, ok := os.LookupEnv(masterSecretsMarker); ok {
		m := newBrokerMocks(t)
		var secrets []resource.PropertyValue
		if count == "1" {
			secrets = append(secrets, resource.NewObjectProperty(resource.PropertyMap{
				"secretArn": resource.NewProperty("arn:aws:secretsmanager:" + oracleRegion + ":" + oracleAccount + ":secret:rds!cluster-one-AbCdEf"),
			}))
		} else {
			secrets = []resource.PropertyValue{}
		}
		withMasterSecrets(m, secrets)
		args, _ := brokerArgsFromValues(t)
		require.NoError(t, runBroker(t, m, args))
		return
	}
	t.Parallel()
	copyWith := func(count string) (int, string) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAClusterWithNoMasterSecretFailsTheProgram$", "-test.count=1")
		// Bazel's test filter, sharding and report variables would choose other tests for the copy,
		// or have it write the parent's report.
		for _, kv := range os.Environ() {
			name, _, _ := strings.Cut(kv, "=")
			switch name {
			case "TESTBRIDGE_TEST_ONLY", "TEST_SHARD_INDEX", "TEST_TOTAL_SHARDS", "TEST_SHARD_STATUS_FILE", "XML_OUTPUT_FILE":
				continue
			}
			cmd.Env = append(cmd.Env, kv)
		}
		cmd.Env = append(cmd.Env, masterSecretsMarker+"="+count)
		out, err := cmd.CombinedOutput()
		if err != nil {
			exit, ok := err.(*exec.ExitError)
			require.True(t, ok, "the copy did not run: %v", err)
			return exit.ExitCode(), string(out)
		}
		return 0, string(out)
	}

	code, out := copyWith("0")
	require.NotZero(t, code, "a cluster with no master secret completed:\n%s", out)
	require.Contains(t, out, "index out of range [0] with length 0", out)
	require.Contains(t, out, "ClusterMasterUserSecretArrayOutput.Index", out)

	code, out = copyWith("1")
	require.Zero(t, code, "control: a cluster with one master secret failed:\n%s", out)
	require.True(t, strings.Contains(out, "PASS"), "control: the copy ran the test:\n%s", out)
}
