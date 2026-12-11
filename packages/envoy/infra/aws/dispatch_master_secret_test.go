package aws_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func setMasterProtection(t *testing.T, args *envoyaws.DispatchArgs, mode string) {
	t.Helper()
	field := reflect.ValueOf(args).Elem().FieldByName("DatabaseMasterSecretProtection")
	require.True(t, field.IsValid(), "databaseMasterSecretProtection override is available")
	field.SetString(mode)
}

func masterChildren(t *testing.T, mode string) map[string]pulumitest.Registration {
	t.Helper()
	args := minimalDispatchArgs()
	if mode != "" {
		setMasterProtection(t, args, mode)
	}
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	return children
}

func TestDispatchMasterSecretHasOneReader(t *testing.T) {
	children := masterChildren(t, "")
	key := inputsOf(t, children, "dispatch-database-master-key")
	require.NotEmpty(t, key["policy"])
	require.Equal(t, "arn:aws:test::dispatch-database-master-key", inputsOf(t, children, "dispatch-db")["masterUserSecretKmsKeyId"])
	secretPolicy := inputsOf(t, children, "dispatch-database-master-secret-policy")
	var policy struct {
		Statement []struct {
			Sid       string `json:"Sid"`
			Condition struct {
				ArnLike struct {
					PrincipalArn []string `json:"aws:PrincipalArn"`
				} `json:"ArnLike"`
			} `json:"Condition"`
		} `json:"Statement"`
	}
	require.NoError(t, json.Unmarshal([]byte(secretPolicy["policy"].(string)), &policy))
	found := false
	for _, statement := range policy.Statement {
		if statement.Sid == "BrokerReads" {
			found = true
			require.Equal(t, []string{"arn:aws:iam::000000000000:role/dispatch/dispatch-bootstrap-execution-role", "arn:aws:sts::000000000000:assumed-role/dispatch-bootstrap-execution-role/*"}, statement.Condition.ArnLike.PrincipalArn)
		}
	}
	require.True(t, found, "the master secret policy has its one reader")
}

func TestDispatchMasterSecretPolicyKeepsTheKey(t *testing.T) {
	children := masterChildren(t, "policy")
	require.NotContains(t, inputsOf(t, children, "dispatch-db"), "masterUserSecretKmsKeyId")
	require.NotContains(t, children, "dispatch-database-master-key")
	require.Contains(t, children, "dispatch-database-master-secret-policy")
}

func TestDispatchMasterSecretNoneMakesNeither(t *testing.T) {
	children := masterChildren(t, "none")
	require.NotContains(t, inputsOf(t, children, "dispatch-db"), "masterUserSecretKmsKeyId")
	require.NotContains(t, children, "dispatch-database-master-key")
	require.NotContains(t, children, "dispatch-database-master-secret-policy")
}

func TestDispatchRefusalsMasterSecretOnExistingDatabase(t *testing.T) {
	args := listenerDispatchArgs()
	args.ExistingDatabaseServer = &envoyaws.DispatchDatabaseServerArgs{
		Endpoint: pulumi.String("db.example.test"), MasterSecretArn: pulumi.String("secret"),
		MasterUsername: "postgres", SecurityGroupId: pulumi.String("sg-db"),
	}
	setMasterProtection(t, args, "policy")
	_, err := runDefaultDispatch(t, args)
	requireInputError(t, err, "databaseMasterSecretProtection")
}
