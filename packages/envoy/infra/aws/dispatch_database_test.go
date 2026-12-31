package aws_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func TestDispatchDatabaseConnectRoleFromAnOutput(t *testing.T) {
	args := minimalDispatchArgs()
	in := inputs(t, *args, func(value string) property.Value { return property.New(value) })
	in["databaseConnectRoles"] = property.New(property.NewArray([]property.Value{property.New("example_readonly")})).
		WithDependencies([]resource.URN{upstream})
	m := defaultDispatchMocks(t)
	_, err := pulumitest.Construct(t, m, dispatchType, "dispatch", in, false,
		map[tokens.Package]p.ProviderReference{
			"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
			"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
			"random":  {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
		})
	require.NoError(t, err)
	children := childrenOf(t, m)
	bootstrap := children["dispatch-bootstrap-task"]
	containers := containerDefinitions(t, children, "dispatch-bootstrap-task")
	script := containers[0]["command"].([]any)[0].(string)
	require.Contains(t, bootstrap.RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns(), string(upstream))
	require.Contains(t, script, "--set=connect_role_0=example_readonly")
	require.Contains(t, script, "'GRANT CONNECT ON DATABASE %I TO %I', :'dispatch_database', :'connect_role_0'")
}

func TestDispatchDatabaseKeepsItsWriterAndExtendsBackupRetention(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	cluster := children["dispatch-db"].Inputs.Mappable()
	writer := children["dispatch-db-writer"].Inputs.Mappable()
	capacity := cluster["serverlessv2ScalingConfiguration"]
	require.Equal(t, "dispatch-db", cluster["clusterIdentifier"])
	require.Equal(t, "dispatch-db-writer", writer["identifier"])
	require.Equal(t, "17.12", cluster["engineVersion"])
	require.NotContains(t, writer, "availabilityZone")
	require.NotContains(t, children, "dispatch-db-standby")
	require.Equal(t, true, cluster["storageEncrypted"])
	require.Equal(t, "dispatch-db-final", cluster["finalSnapshotIdentifier"])
	require.Equal(t, 14.0, cluster["backupRetentionPeriod"])
	require.Equal(t, map[string]any{"minCapacity": 0.5, "maxCapacity": 8.0}, capacity)
}

func TestDispatchDatabaseStandbyUsesAnotherZone(t *testing.T) {
	args := listenerDispatchArgs()
	args.SubnetIds = subnetList("subnet-a", "subnet-b", "subnet-c")
	args.DatabaseStandby = true
	args.DatabaseEngineVersion = "18.3"
	m := defaultDispatchMocks(t)
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		switch args.Name {
		case "dispatch-db":
			out["availabilityZones"] = resource.NewProperty([]resource.PropertyValue{
				resource.NewProperty("us-west-2a"), resource.NewProperty("us-west-2c"),
			})
		case "dispatch-db-writer":
			out["availabilityZone"] = resource.NewProperty("us-west-2a")
		}
		return id, out
	}
	call := m.CallResult
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if args.Token != "aws:ec2/getSubnet:getSubnet" {
			return call(args)
		}
		id := args.Args["id"].StringValue()
		zones := map[string]string{"subnet-a": "us-west-2a", "subnet-b": "us-west-2b", "subnet-c": "us-west-2c"}
		zone, ok := zones[id]
		if !ok {
			return nil, fmt.Errorf("unexpected subnet %q", id)
		}
		return resource.PropertyMap{"id": resource.NewProperty(id), "availabilityZone": resource.NewProperty(zone)}, nil
	}
	require.NoError(t, runDispatch(t, m, args, false))
	children := componentChildren(t, m)
	cluster := children["dispatch-db"].Inputs.Mappable()
	writer := children["dispatch-db-writer"].Inputs.Mappable()
	standby := children["dispatch-db-standby"].Inputs.Mappable()
	require.Equal(t, "18.3", cluster["engineVersion"])
	require.Equal(t, "dispatch-db-writer", writer["identifier"])
	require.NotContains(t, writer, "availabilityZone")
	require.Equal(t, "dispatch-db-standby", standby["identifier"])
	require.Equal(t, "dispatch-db_id", standby["clusterIdentifier"])
	require.Equal(t, "us-west-2c", standby["availabilityZone"])
	require.Equal(t, 1.0, standby["promotionTier"])
	for _, name := range []string{"db-writer", "db-standby"} {
		instance := children["dispatch-"+name].Inputs.Mappable()
		require.Equal(t, false, instance["autoMinorVersionUpgrade"])
		require.Equal(t, true, instance["performanceInsightsEnabled"])
		alarm := children["dispatch-"+name+"-acu-saturated"].Inputs.Mappable()
		require.Equal(t, "AWS/RDS", alarm["namespace"])
		require.Equal(t, "ACUUtilization", alarm["metricName"])
		require.Equal(t, map[string]any{"DBInstanceIdentifier": "dispatch-" + name}, alarm["dimensions"])
		require.Equal(t, 90.0, alarm["threshold"])
		require.Equal(t, 3.0, alarm["datapointsToAlarm"])
		require.Equal(t, 4.0, alarm["evaluationPeriods"])
		require.NotEmpty(t, alarm["alarmActions"])
	}
}

func TestDispatchDatabaseBackupUsesTheExternalDatabaseClient(t *testing.T) {
	args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
	args.DatabaseClientImage = "example.registry/pg:18-alpine"
	m := newDispatchMocks(t, "oracle/dispatch.values.json")
	require.NoError(t, runDispatch(t, m, args, false))
	children := componentChildren(t, m)
	for _, task := range []string{"dispatch-bootstrap-task", "dispatch-backup-task", "dispatch-restore-task"} {
		container := containerDefinitions(t, children, task)[0]
		require.Equal(t, "example.registry/pg:18-alpine", container["image"], task)
	}
}

func TestDispatchExternalBootstrapKeepsTheSecretSelectorInTheTask(t *testing.T) {
	const secretARN = "arn:aws:secretsmanager:us-west-2:123456789012:secret:rds!cluster-example-a1b2c3"
	for _, row := range []struct {
		name      string
		valueFrom string
	}{
		{"plain password", secretARN},
		{"JSON password field", secretARN + ":password::"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgsFromValues(t, "oracle/dispatch.values.json")
			args.ExistingDatabaseServer.MasterSecretArn = pulumi.String(row.valueFrom)
			m := newDispatchMocks(t, "oracle/dispatch.values.json")
			require.NoError(t, runDispatch(t, m, args, false))
			children := componentChildren(t, m)

			bootstrap := containerDefinitions(t, children, "dispatch-bootstrap-task")[0]
			require.Contains(t, bootstrap["secrets"].([]any), map[string]any{
				"name": "DISPATCH_MASTER_PASSWORD", "valueFrom": row.valueFrom,
			})

			var policy struct {
				Statement []struct{ Resource []string }
			}
			require.NoError(t, json.Unmarshal([]byte(inputsOf(t, children, "dispatch-bootstrap-secrets-read")["policy"].(string)), &policy))
			require.Len(t, policy.Statement, 1)
			require.Len(t, policy.Statement[0].Resource, 2)
			require.Equal(t, secretARN, policy.Statement[0].Resource[0])
		})
	}
}

func TestDispatchDatabasePG18RejectsAnOlderOfficialClient(t *testing.T) {
	args := minimalDispatchArgs()
	args.DatabaseEngineVersion = "18.3"
	args.DatabaseClientImage = "postgres:17.12-alpine"
	_, err := runDefaultDispatch(t, args)
	require.ErrorContains(t, err, "databaseClientImage")
	require.ErrorContains(t, err, "18")
}

func TestDispatchDatabaseRestoreKeepsBtreeGinAndSkipsItsComment(t *testing.T) {
	children := dispatchTLSChildren(t, "db.example.test", "require")
	container := containerDefinitions(t, children, "dispatch-restore-task")[0]
	script := container["command"].([]any)[0].(string)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"apk":  "exit 0",
		"psql": `case "$*" in *'SELECT count('*) printf '0\n';; *) cat >/dev/null;; esac`,
		"aws":  `test "$1 $2 $3" = "s3 cp s3://example/dispatch.dump"`,
		"pg_restore": `if [ "$1" = --list ]; then
  printf '%s\n' '1; 3079 1 EXTENSION - btree_gin ' '2; 0 0 COMMENT - EXTENSION btree_gin ' '3; 0 0 COMMENT public TABLE issues dispatch' '4; 0 23 TABLE DATA public issues dispatch'
else
  for arg do
    case "$arg" in --use-list=*) cat "${arg#--use-list=}" >actual.list; exit;; esac
  done
  exit 1
fi`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	}
	cmd := exec.CommandContext(t.Context(), "/bin/bash", "-ec", strings.ReplaceAll(script, "/tmp/dispatch.", dir+"/dispatch."))
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "RESTORE_S3_URI=s3://example/dispatch.dump", "DATABASE_URL=postgres://example/dispatch"}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	filtered, err := os.ReadFile(filepath.Join(dir, "actual.list"))
	require.NoError(t, err)
	require.Equal(t, "1; 3079 1 EXTENSION - btree_gin \n3; 0 0 COMMENT public TABLE issues dispatch\n4; 0 23 TABLE DATA public issues dispatch\n", string(filtered))
}
