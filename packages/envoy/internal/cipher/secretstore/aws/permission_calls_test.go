// Each AWS call the writer makes, the sign-in's own STS calls among them, and the permission each
// needs: a refusal of that call that names its permission prints it, so a person knows which one
// to ask for. The table is the one operate.md gives.

package aws_test

import (
	"strings"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
)

type permissionRow struct{ call, permission string }

var permissionRows = []permissionRow{
	{"ListSecrets", "secretsmanager:ListSecrets"},
	{"DescribeSecret", "secretsmanager:DescribeSecret"},
	{"GetSecretValue", "secretsmanager:GetSecretValue"},
	{"GetSecretValue", "kms:Decrypt"},
	{"CreateSecret", "secretsmanager:CreateSecret"},
	{"CreateSecret", "kms:GenerateDataKey"},
	{"PutSecretValue", "secretsmanager:PutSecretValue"},
	{"TagResource", "secretsmanager:TagResource"},
	{"UntagResource", "secretsmanager:UntagResource"},
	{"DeleteSecret", "secretsmanager:DeleteSecret"},
	{"RestoreSecret", "secretsmanager:RestoreSecret"},
	{"GetCallerIdentity", "sts:GetCallerIdentity"},
	{"AssumeRole", "sts:AssumeRole"},
	{"AssumeRoleWithWebIdentity", "sts:AssumeRoleWithWebIdentity"},
}

// refusedWords is what a form prints of a refusal of the row's call that names its permission,
// as AWS writes it, beside a made-up secret: AWS's AccessDenied, in AWS's words (STS's own "Not
// authorized to perform" for a web identity).
func refusedWords(row permissionRow, planted string) string {
	message := "User: arn:aws:iam::111122223333:user/x is not authorized to perform: " + row.permission + " on resource: x; echo: " + planted
	if row.call == "AssumeRoleWithWebIdentity" {
		message = "Not authorized to perform " + row.permission + "; echo: " + planted
	}
	return awsstore.Words(&smithy.OperationError{ServiceID: "AWS", OperationName: row.call,
		Err: &smithy.GenericAPIError{Code: "AccessDenied", Message: message}}, "the call failed")
}

func TestEachCallsRefusalNamesItsPermission(t *testing.T) {
	planted := "hunter2pw-" + "permcall-" + "3a9e"
	for _, row := range permissionRows {
		t.Run("aws "+row.permission, func(t *testing.T) {
			wantNamedNotPrinted(t, "the refusal", refusedWords(row, planted), []string{"missing permission: " + row.permission + ";"}, planted)
		})
	}
	for _, row := range []permissionRow{
		{"ListSecrets", "secretsmanager:PutResourcePolicy"},
		{"GetCallerIdentity", "sts:TagSession"},
	} {
		t.Run("control: aws "+row.permission+", which no call needs", func(t *testing.T) {
			words := refusedWords(row, planted)
			if !strings.Contains(words, "missing permission: "+secretstore.PermissionNotNamed) || strings.Contains(words, row.permission) {
				t.Fatalf("the refusal %q names %s, which no call needs; want %q", words, row.permission, secretstore.PermissionNotNamed)
			}
		})
	}
}
