package aws_test

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

func dispatchTLSChildren(t *testing.T, host, mode string) map[string]pulumitest.Registration {
	t.Helper()
	args := listenerDispatchArgs()
	args.ExistingDatabaseServer = &envoyaws.DispatchDatabaseServerArgs{
		Endpoint: pulumi.String(host), MasterSecretArn: pulumi.String("arn:aws:secretsmanager:us-west-2:000000000000:secret:master"),
		MasterUsername: "postgres", SecurityGroupId: pulumi.String("sg-database"),
	}
	args.DatabaseTls = mode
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
	withoutPassword, err := url.Parse(credentials["database_url"])
	require.NoError(t, err)
	withoutPassword.User = url.User(credentials["username"])
	require.Equal(t, withoutPassword.String(), credentials["database_url_without_password"], "the two URLs differ in the password alone")
	return credentials["database_url"]
}

// If this test fails because it is brittle, delete it.
func TestDispatchDatabaseTlsVerifiesAnRDSEndpointByDefault(t *testing.T) {
	for _, host := range []string{"instance.abc123.us-west-2.rds.amazonaws.com", "db.cluster-abc123.us-west-2.rds.amazonaws.com"} {
		t.Run(host, func(t *testing.T) {
			url := dispatchTLSURL(t, dispatchTLSChildren(t, host, ""))
			require.Contains(t, url, "sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestDispatchDatabaseTlsRequiresWhereNoRootCovers(t *testing.T) {
	for _, host := range []string{"db.proxy-abc123.us-west-2.rds.amazonaws.com", "db.global-abc123.global.rds.amazonaws.com", "db.example.test"} {
		t.Run(host, func(t *testing.T) {
			require.Contains(t, dispatchTLSURL(t, dispatchTLSChildren(t, host, "")), "?sslmode=require")
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestDispatchDatabaseTlsRequireKeepsPostgresScripts(t *testing.T) {
	children := dispatchTLSChildren(t, "db.cluster-abc123.us-west-2.rds.amazonaws.com", "require")
	require.Contains(t, dispatchTLSURL(t, children), "?sslmode=require")
	for task, command := range map[string]string{"dispatch-restore-task": "psql", "dispatch-backup-task": "pg_dump"} {
		containers := containerDefinitions(t, children, task)
		script := containers[0]["command"].([]any)[0].(string)
		require.Contains(t, script, command)
		require.NotContains(t, script, "-----BEGIN CERTIFICATE-----")
	}
}

func TestDispatchDatabaseTlsRequireDoesNotWaitForDatabaseToRenderScripts(t *testing.T) {
	args := minimalDispatchArgs()
	args.DatabaseTls = "require"
	args.DatabaseMasterSecretProtection = "none"
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	for _, name := range []string{"dispatch-restore-task", "dispatch-backup-task"} {
		for _, urn := range children[name].RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns() {
			require.NotContains(t, urn, "::dispatch-db", name)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestDispatchDatabaseTlsEveryReaderHasTheRoots(t *testing.T) {
	children := dispatchTLSChildren(t, "db.cluster-abc123.eu-west-1.rds.amazonaws.com", "")
	requireTLSReadersHaveRoots(t, children, "eu-west-1")
}

// If this test fails because it is brittle, delete it.
func TestDispatchDatabaseTlsMadeDatabaseHasTheRoots(t *testing.T) {
	m := defaultDispatchMocks(t)
	computed := m.Computed
	m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		id, out := computed(args)
		if args.TypeToken == "aws:rds/cluster:Cluster" {
			out["endpoint"] = resource.NewProperty("db.cluster-abc123.eu-west-1.rds.amazonaws.com")
		}
		return id, out
	}
	require.NoError(t, runDispatch(t, m, minimalDispatchArgs(), false))
	children := componentChildren(t, m)
	require.Contains(t, dispatchTLSURL(t, children), "sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem")
	requireTLSReadersHaveRoots(t, children, "eu-west-1")
}

func requireTLSReadersHaveRoots(t *testing.T, children map[string]pulumitest.Registration, region string) {
	t.Helper()
	var expected []string
	for rest := envoyaws.RdsGlobalBundle; len(rest) > 0; {
		block, remaining := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = remaining
		cert, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		if strings.Contains(cert.Subject.CommonName, "Amazon RDS "+region+" Root CA") {
			expected = append(expected, string(pem.EncodeToMemory(block)))
		}
	}
	require.NotEmpty(t, expected)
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
				start := strings.Index(command, "-----BEGIN CERTIFICATE-----")
				require.GreaterOrEqual(t, start, 0, name)
				end := strings.Index(command[start:], "\nPEM\n")
				require.GreaterOrEqual(t, end, 0, name)
				var actual []string
				for rest := []byte(command[start : start+end]); len(rest) > 0; {
					block, remaining := pem.Decode(rest)
					require.NotNil(t, block, name)
					actual = append(actual, string(pem.EncodeToMemory(block)))
					rest = remaining
				}
				require.Equal(t, expected, actual, name)
				require.Contains(t, command, "/etc/ssl/rds/global-bundle.pem", name)
				require.Greater(t, strings.Index(command, "\"$DATABASE_URL\""), start, name)
			}
		}
	}
	require.Equal(t, map[string]bool{"dispatch-task": true, "dispatch-backfill-files-task": true, "dispatch-restore-task": true, "dispatch-backup-task": true}, readers)
}

func anySlice(v any) []any {
	if v == nil {
		return nil
	}
	return v.([]any)
}
