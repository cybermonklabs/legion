package gcp_test

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
)

type permissionRow struct{ store, call, permission string }

var permissionRows = []permissionRow{
	{"gcp", "ListSecrets", "secretmanager.secrets.list"},
	{"gcp", "GetSecret", "secretmanager.secrets.get"},
	{"gcp", "CreateSecret", "secretmanager.secrets.create"},
	{"gcp", "UpdateSecret", "secretmanager.secrets.update"},
	{"gcp", "DeleteSecret", "secretmanager.secrets.delete"},
	{"gcp", "AddSecretVersion", "secretmanager.versions.add"},
	{"gcp", "AddSecretVersion", "cloudkms.cryptoKeyVersions.useToEncrypt"},
	{"gcp", "AccessSecretVersion", "secretmanager.versions.access"},
	{"gcp", "AccessSecretVersion", "cloudkms.cryptoKeyVersions.useToDecrypt"},
	{"gcp", "GetSecretVersion", "secretmanager.versions.get"},
	{"gcp", "ListSecretVersions", "secretmanager.versions.list"},
}

func refusedWords(t *testing.T, row permissionRow, planted string) string {
	t.Helper()
	refused := func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error {
		return status.Error(codes.PermissionDenied, "Permission '"+row.permission+"' denied on resource 'projects/100000000001/secrets/x'; echo: "+planted)
	}
	err := gcp.InterceptForTest(context.Background(), "/google.cloud.secretmanager.v1.SecretManagerService/"+row.call, nil, nil, nil, refused)
	if err == nil {
		t.Fatal("control: the refused call returned no error, so the row is blind")
	}
	return err.Error()
}

func TestEachCallsRefusalNamesItsPermission(t *testing.T) {
	t.Parallel()
	planted := "hunter2pw-" + "permcall-" + "3a9e"
	for _, row := range permissionRows {
		t.Run(row.store+" "+row.permission, func(t *testing.T) {
			wantNamedNotPrinted(t, "the refusal", refusedWords(t, row, planted), []string{"missing permission: " + row.permission + ";"}, planted)
		})
	}
	for _, row := range []permissionRow{
		{"gcp", "ListSecrets", "secretmanager.secrets.setIamPolicy"},
	} {
		t.Run("control: "+row.store+" "+row.permission+", which no call needs", func(t *testing.T) {
			words := refusedWords(t, row, planted)
			if !strings.Contains(words, "missing permission: "+secretstore.PermissionNotNamed) || strings.Contains(words, row.permission) {
				t.Fatalf("the refusal %q names %s, which no call needs; want %q", words, row.permission, secretstore.PermissionNotNamed)
			}
		})
	}
}
