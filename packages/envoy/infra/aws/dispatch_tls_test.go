package aws_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func dispatchTLSChildren(t *testing.T, host, mode string) map[string]pulumitest.Registration {
	t.Helper()
	args := listenerDispatchArgs()
	args.ExistingDatabaseServer = &envoyaws.DispatchDatabaseServerArgs{
		Endpoint: pulumi.String(host), MasterSecretArn: pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:master"),
		MasterUsername: "postgres", SecurityGroupId: pulumi.String("sg-database"),
	}
	if mode != "" {
		field := reflect.ValueOf(args).Elem().FieldByName("DatabaseTls")
		require.True(t, field.IsValid(), "databaseTls override is available")
		field.SetString(mode)
	}
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	return children
}

func dispatchTLSURL(t *testing.T, children map[string]pulumitest.Registration) string {
	t.Helper()
	value := children["dispatch-database-credentials-value"].Inputs["secretString"]
	if value.IsSecret() {
		value = value.SecretValue().Element
	}
	var credentials map[string]string
	require.NoError(t, json.Unmarshal([]byte(value.StringValue()), &credentials))
	return credentials["database_url"]
}

func TestDispatchDatabaseTlsVerifiesAnRDSEndpointByDefault(t *testing.T) {
	for _, host := range []string{"instance.abc123.us-west-2.rds.amazonaws.com", "db.cluster-abc123.us-west-2.rds.amazonaws.com"} {
		t.Run(host, func(t *testing.T) {
			url := dispatchTLSURL(t, dispatchTLSChildren(t, host, ""))
			require.Contains(t, url, "sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem")
		})
	}
}

func TestDispatchDatabaseTlsRequiresWhereNoRootCovers(t *testing.T) {
	for _, host := range []string{"db.proxy-abc123.us-west-2.rds.amazonaws.com", "db.global-abc123.global.rds.amazonaws.com", "db.example.test"} {
		t.Run(host, func(t *testing.T) {
			require.Contains(t, dispatchTLSURL(t, dispatchTLSChildren(t, host, "")), "?sslmode=require")
		})
	}
}

func TestDispatchDatabaseTlsRequireKeepsTodaysURL(t *testing.T) {
	url := dispatchTLSURL(t, dispatchTLSChildren(t, "db.cluster-abc123.us-west-2.rds.amazonaws.com", "require"))
	require.Contains(t, url, "?sslmode=require")
}

func TestDispatchDatabaseTlsEveryReaderHasTheRoots(t *testing.T) {
	children := dispatchTLSChildren(t, "db.cluster-abc123.us-west-2.rds.amazonaws.com", "")
	readers := map[string]bool{}
	for name, registration := range children {
		if registration.Type != "aws:ecs/taskDefinition:TaskDefinition" {
			continue
		}
		for _, container := range containerDefinitions(t, children, name) {
			for _, secret := range anySlice(container["secrets"]) {
				if secret.(map[string]any)["name"] != "DATABASE_URL" {
					continue
				}
				readers[name] = true
				if container["image"] == exampleDispatchImage {
					continue
				}
				command := container["command"].([]any)[0].(string)
				require.Contains(t, command, "-----BEGIN CERTIFICATE-----", name)
				require.Contains(t, command, "/etc/ssl/rds/global-bundle.pem", name)
				write := strings.Index(command, "-----BEGIN CERTIFICATE-----")
				connect := strings.Index(command, "\"$DATABASE_URL\"")
				require.True(t, connect > write, "%s must install roots before connecting", name)
			}
		}
	}
	require.Equal(t, map[string]bool{"dispatch-task": true, "dispatch-census-task": true, "dispatch-backfill-files-task": true, "dispatch-restore-task": true, "dispatch-backup-task": true}, readers)
}

func anySlice(v any) []any {
	if v == nil {
		return nil
	}
	return v.([]any)
}
