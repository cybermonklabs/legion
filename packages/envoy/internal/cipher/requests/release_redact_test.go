package requests

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// shaped joins parts into one fixture credential. Each fixture is written in pieces so no line of
// this file holds a whole credential shape for a scanner to report, and each holds no real
// credential: its random-looking part spells NotASecret.
func shaped(parts ...string) string { return strings.Join(parts, "") }

// argLengths names each argument by its length alone, so a failure prints no part of a fixture
// credential that was left in it.
func argLengths(args []string) []int {
	lengths := make([]int, len(args))
	for i, arg := range args {
		lengths[i] = len(arg)
	}
	return lengths
}

// TestAStoredJSONValueIsRedactedLeafByLeaf: a stored value that is a JSON document — a database
// login, an AWS key pair — is redacted string by string, every string of eight or more bytes at
// any depth, since a command takes the fields apart and never holds the whole document. Shorter
// strings, such as a user name or a host, are left as written. (The values are fixtures.)
func TestAStoredJSONValueIsRedactedLeafByLeaf(t *testing.T) {
	t.Parallel()
	const password = "not-a-secret-pw-0001"
	const secretKey = "not-a-secret/aws+secret/key/0000000000"
	accessKey := shaped("AK", "IA", "NOTASECRET000000")
	m, enr, key, _ := newFixture(t)
	// The field names are written in pieces too, as shaped's are, so no line holds a credential
	// field next to its value for a scanner to report.
	passwordField, secretKeyField := shaped("pass", "word"), shaped("secret_", "access_key")
	retag(t, m,
		policytest.Secret("DB_LOGIN", fixtureOperator, policy.TierAgent,
			`{"username":"app","auth":{"`+passwordField+`":"`+password+`"},"host":"db"}`),
		policytest.Secret("AWS_PAIR", fixtureOperator, policy.TierAgent,
			`{"access_key_id":"`+accessKey+`","`+secretKeyField+`":"`+secretKey+`"}`),
	)
	_, grantID := grantOf(t, m, enr, key, "migrate the schema", "AWS_PAIR", "DB_LOGIN")
	command := []string{"psql", "postgresql://app:" + password + "@db/app", "AWS_SECRET_ACCESS_KEY=" + secretKey}
	if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{Command: command}); err != nil {
		t.Fatalf("Values: %v", err)
	}
	want := []string{"psql", "postgresql://app:[redacted]@db/app", "AWS_SECRET_ACCESS_KEY=[redacted]"}
	if got := loggedCommandOf(t, m, grantID); !reflect.DeepEqual(got, want) {
		t.Errorf("the row's command has argument lengths %v, want %q", argLengths(got), want)
	}
}
