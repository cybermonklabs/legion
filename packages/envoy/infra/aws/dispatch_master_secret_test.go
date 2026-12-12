package aws_test

import (
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func masterChildren(t *testing.T, mode string) map[string]pulumitest.Registration {
	t.Helper()
	args := minimalDispatchArgs()
	args.DatabaseMasterSecretProtection = mode
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	return children
}

func TestDispatchReadsApplyingIdentityOnce(t *testing.T) {
	m := defaultDispatchMocks(t)
	call := m.CallResult
	var count atomic.Int32
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if args.Token == "aws:index/getCallerIdentity:getCallerIdentity" {
			count.Add(1)
		}
		return call(args)
	}
	require.NoError(t, runDispatch(t, m, minimalDispatchArgs(), false))
	require.Equal(t, int32(1), count.Load())
}

func TestDispatchMasterSecretHasOneReader(t *testing.T) {
	children := masterChildren(t, "")
	key := inputsOf(t, children, "dispatch-database-master-key")
	require.NotEmpty(t, key["policy"])
	require.Equal(t, "arn:aws:test::dispatch-database-master-key", inputsOf(t, children, "dispatch-db")["masterUserSecretKmsKeyId"])
	var keyPolicy struct {
		Statement []struct {
			Sid       string         `json:"Sid"`
			Effect    string         `json:"Effect"`
			Principal map[string]any `json:"Principal"`
			Action    any            `json:"Action"`
			Condition map[string]any `json:"Condition"`
		} `json:"Statement"`
	}
	require.NoError(t, json.Unmarshal([]byte(key["policy"].(string)), &keyPolicy))
	var bootstrapGrant, secretsManagerGrant, rotationGrant bool
	for _, statement := range keyPolicy.Statement {
		switch statement.Sid {
		case "BootstrapDecryptViaSecretsManager":
			bootstrapGrant = true
			require.Equal(t, "Allow", statement.Effect)
			require.Equal(t, "arn:aws:iam::000000000000:root", statement.Principal["AWS"])
			require.Equal(t, []any{"kms:Decrypt", "kms:DescribeKey"}, statement.Action)
			require.Equal(t, map[string]any{"kms:CallerAccount": "000000000000", "kms:ViaService": "secretsmanager.us-west-2.amazonaws.com"}, statement.Condition["StringEquals"])
			require.Equal(t, []any{"arn:aws:iam::000000000000:role/dispatch/dispatch-bootstrap-execution-role", "arn:aws:sts::000000000000:assumed-role/dispatch-bootstrap-execution-role/*"}, statement.Condition["ArnLike"].(map[string]any)["aws:PrincipalArn"])
		case "SecretsManagerServiceUse":
			secretsManagerGrant = true
			require.Equal(t, "secretsmanager.amazonaws.com", statement.Principal["Service"])
			require.Equal(t, "Allow", statement.Effect)
			require.Contains(t, statement.Action, "kms:GenerateDataKey*")
			require.Equal(t, "secretsmanager.us-west-2.amazonaws.com", statement.Condition["StringEquals"].(map[string]any)["kms:ViaService"])
		case "RdsManagedSecretRotation":
			rotationGrant = true
			require.Equal(t, "Allow", statement.Effect)
			require.Contains(t, statement.Action, "kms:GenerateDataKey*")
			require.Contains(t, statement.Condition["ArnLike"].(map[string]any)["aws:PrincipalArn"], "arn:aws:iam::000000000000:role/aws-service-role/rds.amazonaws.com/AWSServiceRoleForRDS")
		}
	}
	require.True(t, bootstrapGrant && secretsManagerGrant && rotationGrant, "key grants support bootstrap and rotation")
	var identity struct {
		Statement []struct {
			Effect    string                       `json:"Effect"`
			Action    []string                     `json:"Action"`
			Resource  string                       `json:"Resource"`
			Condition map[string]map[string]string `json:"Condition"`
		} `json:"Statement"`
	}
	identityInputs := inputsOf(t, children, "dispatch-bootstrap-master-key-decrypt")
	require.Equal(t, "dispatch-bootstrap-execution-role_id", identityInputs["role"])
	require.NoError(t, json.Unmarshal([]byte(identityInputs["policy"].(string)), &identity))
	require.Len(t, identity.Statement, 1)
	require.Equal(t, "Allow", identity.Statement[0].Effect)
	require.Equal(t, []string{"kms:Decrypt", "kms:DescribeKey"}, identity.Statement[0].Action)
	require.Equal(t, "arn:aws:test::dispatch-database-master-key", identity.Statement[0].Resource)
	require.Equal(t, "secretsmanager.us-west-2.amazonaws.com", identity.Statement[0].Condition["StringEquals"]["kms:ViaService"])
	secretPolicy := inputsOf(t, children, "dispatch-database-master-secret-policy")
	require.Equal(t, "arn:aws:secretsmanager:us-west-2:000000000000:secret:rds!cluster-dispatch-db", secretPolicy["secretArn"])
	require.True(t, children["dispatch-bootstrap-master-key-decrypt"].RPC.GetProtect())
	require.True(t, children["dispatch-database-master-key"].RPC.GetProtect())
	require.True(t, children["dispatch-database-master-key"].RPC.GetRetainOnDelete())
	var policy struct {
		Statement []struct {
			Sid       string         `json:"Sid"`
			Effect    string         `json:"Effect"`
			Principal map[string]any `json:"Principal"`
			Action    any            `json:"Action"`
			Condition struct {
				ArnLike struct {
					PrincipalArn []string `json:"aws:PrincipalArn"`
				} `json:"ArnLike"`
				ArnNotLike struct {
					PrincipalArn []string `json:"aws:PrincipalArn"`
				} `json:"ArnNotLike"`
			} `json:"Condition"`
		} `json:"Statement"`
	}
	require.NoError(t, json.Unmarshal([]byte(secretPolicy["policy"].(string)), &policy))
	found, denied := false, false
	for _, statement := range policy.Statement {
		if statement.Sid == "BrokerReads" {
			found = true
			require.Equal(t, "Allow", statement.Effect)
			require.Equal(t, "secretsmanager:GetSecretValue", statement.Action)
			require.Equal(t, "arn:aws:iam::000000000000:root", statement.Principal["AWS"])
			require.Equal(t, []string{"arn:aws:iam::000000000000:role/dispatch/dispatch-bootstrap-execution-role", "arn:aws:sts::000000000000:assumed-role/dispatch-bootstrap-execution-role/*"}, statement.Condition.ArnLike.PrincipalArn)
		}
		if statement.Sid == "DenyValueToEveryoneElse" {
			denied = true
			require.Equal(t, "Deny", statement.Effect)
			require.Equal(t, "secretsmanager:GetSecretValue", statement.Action)
			require.Equal(t, []string{"arn:aws:iam::000000000000:role/dispatch/dispatch-bootstrap-execution-role", "arn:aws:sts::000000000000:assumed-role/dispatch-bootstrap-execution-role/*"}, statement.Condition.ArnNotLike.PrincipalArn)
		}
	}
	require.True(t, found, "the master secret policy has its one reader")
	require.True(t, denied, "other principals are denied the master secret")
}

func TestDispatchMasterSecretKeepsTheDeployerAnAdministrator(t *testing.T) {
	args := minimalDispatchArgs()
	deployer := "arn:aws:iam::000000000000:user/example-deployer"
	args.SecretDeployers = []string{deployer}
	args.SecretAdministrators = []string{"arn:aws:iam::000000000000:role/other-admin"}
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	for _, name := range []string{"dispatch-database-master-key", "dispatch-database-master-secret-policy"} {
		t.Run(name, func(t *testing.T) {
			policy := inputsOf(t, children, name)["policy"].(string)
			require.Contains(t, policy, deployer, "the deployer can administer the policy")
		})
	}
}

// With no administrators named, the identity applying the stack administers the master key and
// secret policies, read from the one caller-identity lookup the component makes.
func TestDispatchMasterSecretDefaultsToTheApplyingIdentity(t *testing.T) {
	m := defaultDispatchMocks(t)
	call := m.CallResult
	var lookups atomic.Int32
	m.CallResult = func(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
		if args.Token == "aws:index/getCallerIdentity:getCallerIdentity" {
			lookups.Add(1)
		}
		return call(args)
	}
	require.NoError(t, runDispatch(t, m, minimalDispatchArgs(), false))
	require.Equal(t, int32(1), lookups.Load(), "caller-identity lookups")
	children := componentChildren(t, m)
	for _, name := range []string{"dispatch-database-master-key", "dispatch-database-master-secret-policy"} {
		t.Run(name, func(t *testing.T) {
			policy := inputsOf(t, children, name)["policy"].(string)
			require.Contains(t, policy, "arn:aws:iam::000000000000:user/example-deployer", "the applying identity administers the policy")
		})
	}
}

func TestDispatchMasterSecretDisposableKeyIsNotRetained(t *testing.T) {
	args := minimalDispatchArgs()
	args.Disposable = true
	unprotected := false
	args.DeletionProtection = &unprotected
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	key := children["dispatch-database-master-key"]
	require.False(t, key.RPC.GetProtect())
	require.False(t, key.RPC.GetRetainOnDelete())
	require.Equal(t, float64(7), key.Inputs.Mappable()["deletionWindowInDays"])
}

func TestDispatchMasterSecretUnprotectedKeyIsRetained(t *testing.T) {
	args := minimalDispatchArgs()
	unprotected := false
	args.DeletionProtection = &unprotected
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	key := children["dispatch-database-master-key"]
	require.False(t, key.RPC.GetProtect())
	require.True(t, key.RPC.GetRetainOnDelete())
	require.Equal(t, float64(30), key.Inputs.Mappable()["deletionWindowInDays"])
}

func TestDispatchMasterSecretPolicyKeepsTheKey(t *testing.T) {
	children := masterChildren(t, "policy")
	require.NotContains(t, inputsOf(t, children, "dispatch-db"), "masterUserSecretKmsKeyId")
	require.NotContains(t, children, "dispatch-database-master-key")
	require.Contains(t, children, "dispatch-database-master-secret-policy")
	policy := inputsOf(t, children, "dispatch-database-master-secret-policy")
	require.Equal(t, "arn:aws:secretsmanager:us-west-2:000000000000:secret:rds!cluster-dispatch-db", policy["secretArn"])
	require.Equal(t, inputsOf(t, masterChildren(t, ""), "dispatch-database-master-secret-policy")["policy"], policy["policy"])
}

func TestDispatchMasterSecretNoneMakesNeither(t *testing.T) {
	children := masterChildren(t, "none")
	require.NotContains(t, inputsOf(t, children, "dispatch-db"), "masterUserSecretKmsKeyId")
	require.NotContains(t, children, "dispatch-database-master-key")
	require.NotContains(t, children, "dispatch-database-master-secret-policy")
}

func TestDispatchRefusalsMasterSecretOnExistingDatabase(t *testing.T) {
	for _, mode := range []string{"key-and-policy", "policy", "none"} {
		t.Run(mode, func(t *testing.T) {
			args := listenerDispatchArgs()
			args.ExistingDatabaseServer = &envoyaws.DispatchDatabaseServerArgs{
				Endpoint: pulumi.String("db.example.test"), MasterSecretArn: pulumi.String("secret"),
				MasterUsername: "postgres", SecurityGroupId: pulumi.String("sg-db"),
			}
			args.DatabaseMasterSecretProtection = mode
			_, err := runDefaultDispatch(t, args)
			requireInputError(t, err, "databaseMasterSecretProtection")
		})
	}
}

func TestDispatchRefusalsInvalidDatabaseModes(t *testing.T) {
	for _, row := range []struct {
		name string
		set  func(*envoyaws.DispatchArgs)
	}{
		{"databaseTls", func(a *envoyaws.DispatchArgs) { a.DatabaseTls = "none" }},
		{"databaseMasterSecretProtection", func(a *envoyaws.DispatchArgs) { a.DatabaseMasterSecretProtection = "polciy" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := minimalDispatchArgs()
			row.set(args)
			_, err := runDefaultDispatch(t, args)
			requireInputError(t, err, row.name)
		})
	}
}
