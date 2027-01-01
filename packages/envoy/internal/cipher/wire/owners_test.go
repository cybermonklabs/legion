package wire_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/wirecheck"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	module    = "../../.."
	wirePkg   = "github.com/sjawhar/envoy/internal/cipher/wire"
	oauthPkg  = "github.com/sjawhar/envoy/internal/cipher/oauthwire"
	clientGo  = "cmd/cipher/client.go"
	helperGo  = "internal/cipher/helper/broker.go"
	container = "cmd/cipher/container.go"
)

func body(name string) string { return wirePkg + "." + name }

// cipherOwners is the route-to-owner table of every Cipher route agent-secrets (cmd/cipher) and
// its helper (internal/cipher/helper) call, with the exact type of each request and response
// body, one-field bodies among them, and the bodies their transports decode for every route.
var cipherOwners = wirecheck.Owners{
	Packages: []string{wirePkg, oauthPkg},
	Routes: []wirecheck.Route{
		{Method: "POST", Path: "/v1/requests", Bodies: []string{body("CreateRequestBody"), body("RequestResult")}},
		{Method: "GET", Path: "/v1/requests/{id}", Bodies: []string{body("RequestStatus")}},
		{Method: "POST", Path: "/v1/requests/{id}/cancel", Bodies: []string{body("SessionActionBody")}},
		{Method: "POST", Path: "/v1/grants/{id}/values", Bodies: []string{body("GrantValuesBody"), body("GrantValues")}},
		{Method: "POST", Path: "/v1/grants/{id}/revoke", Bodies: []string{body("SessionActionBody")}},
		{Method: "POST", Path: "/v1/enrollments", Bodies: []string{body("CreateEnrollmentBody"), body("EnrollmentResponse")}},
		{Method: "GET", Path: "/v1/enrollments/self", Bodies: []string{body("SelfResult")}},
		{Method: "POST", Path: "/v1/enrollments/{id}/renew", Bodies: []string{body("RenewEnrollmentBody"), body("LeaseResponse")}},
		{Method: "DELETE", Path: "/v1/enrollments/{id}"},
		{Method: "POST", Path: "/v1/launcher-credentials/token", Bodies: []string{body("TokenLoginBody"), body("TokenLoginResponse")}},
		{Method: "GET", Path: "/v1/operator/machines", Bodies: []string{body("LauncherCredentialsResponse")}},
		{Method: "POST", Path: "/v1/operator/machines/{id}/revoke"},
		{Method: "POST", Path: "/v1/operator/machines/{id}/retire"},
		{Method: "GET", Path: "/v1/operator/grants", Bodies: []string{body("ApproverGrantsResponse")}},
		{Method: "POST", Path: "/v1/operator/grants/{id}/revoke"},
		{Method: "PUT", Path: "/v1/operator/containers/{name}", Bodies: []string{body("ContainerBody"), body("ContainerResponse")}},
		{Method: "GET", Path: "/v1/settings", Bodies: []string{body("Settings")}},
		{Method: "POST", Path: "/v1/secrets/{name}/reread", Bodies: []string{body("Reread")}},
	},
	Unrouted: []string{body("ErrorResponse"), oauthPkg + ".TokenResponse"},
}

var cipherTransport = []string{
	"(*github.com/sjawhar/envoy/cmd/cipher.client).do",
	"(*github.com/sjawhar/envoy/cmd/cipher.client).doStatus",
	"(*github.com/sjawhar/envoy/cmd/cipher.client).doProof",
	"(*github.com/sjawhar/envoy/cmd/cipher.client).doProofStatus",
	"(*github.com/sjawhar/envoy/cmd/cipher.client).doProofBuilt",
	"(*github.com/sjawhar/envoy/cmd/cipher.client).proofCall",
}

func checkCipher(t *testing.T, overlay map[string][]byte) []wirecheck.Finding {
	t.Helper()
	return wirecheck.Check(t, wirecheck.Config{
		Dir:       module,
		Packages:  []string{"./cmd/cipher", "./internal/cipher/helper"},
		Owners:    cipherOwners,
		Transport: cipherTransport,
		Overlay:   overlay,
	})
}

// TestCipherUsesOwnedWireTypes holds agent-secrets and its helper to the owners' types: every
// body each sends or reads on a Cipher route is the type the route-to-owner table declares for
// that route, from internal/cipher/wire or internal/cipher/oauthwire, and no copy, map or
// anonymous struct, whole or in part. Each mutant changes one real file through an overlay and
// must be found, beside the unchanged tree, which must pass.
func TestCipherUsesOwnedWireTypes(t *testing.T) {
	t.Run("the tree", func(t *testing.T) {
		t.Parallel()
		for _, finding := range checkCipher(t, nil) {
			t.Errorf("%s", finding)
		}
	})
	dir, err := testcheckout.Path(module)
	if err != nil {
		t.Fatal(err)
	}
	read := func(t *testing.T, name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, mutant := range []struct {
		name, file, from, to, tail, typ, route string
	}{
		{
			name: "a copied list answer with equal fields", file: clientGo,
			from: "\tif err := c.decode(raw, &out, \"decode machine logins\"); err != nil {\n",
			to:   "\t_ = c.decode(raw, &operatorMachinesCopy{}, \"copy\")\n\tif err := c.decode(raw, &out, \"decode machine logins\"); err != nil {\n",
			tail: "\ntype operatorMachinesCopy struct {\n\tCredentials []OperatorMachine `json:\"credentials\"`\n}\n",
			typ:  "main.operatorMachinesCopy",
		},
		{
			name: "an anonymous one-field answer", file: clientGo,
			from: "\tif err := c.decode(raw, &result, \"decode renew response\"); err != nil {\n",
			to:   "\t_ = c.decode(raw, &struct {\n\t\tLeaseExpiresAt time.Time `json:\"lease_expires_at\"`\n\t}{}, \"copy\")\n\tif err := c.decode(raw, &result, \"decode renew response\"); err != nil {\n",
			typ:  "struct{LeaseExpiresAt time.Time",
		},
		{
			name: "a map body", file: container,
			from: "\tbody, err := json.Marshal(wire.ContainerBody{Tier: *tier, Value: value})\n",
			to:   "\t_, _ = json.Marshal(map[string]string{\"tier\": *tier})\n\tbody, err := json.Marshal(wire.ContainerBody{Tier: *tier, Value: value})\n",
			typ:  "map[string]string",
		},
		{
			name: "a one-field copy in the helper", file: helperGo,
			from: "\tvar out wire.LeaseResponse\n",
			to:   "\tvar copied leaseCopy\n\t_ = json.Unmarshal(nil, &copied)\n\tvar out wire.LeaseResponse\n",
			tail: "\ntype leaseCopy struct {\n\tLeaseExpiresAt time.Time `json:\"lease_expires_at\"`\n}\n",
			typ:  "helper.leaseCopy",
		},
		{
			name: "another route's owner type", file: clientGo,
			from: "\tif err := c.decode(raw, &result, \"decode renew response\"); err != nil {\n",
			to:   "\t_ = c.decode(raw, &wire.EnrollmentResponse{}, \"another\")\n\tif err := c.decode(raw, &result, \"decode renew response\"); err != nil {\n",
			typ:  body("EnrollmentResponse"), route: "POST /v1/enrollments/{id}/renew",
		},
		{
			name: "an oauthwire type on a wire route", file: clientGo,
			from: "\tif err := c.decode(raw, &result, \"decode renew response\"); err != nil {\n",
			to:   "\t_ = c.decode(raw, &oauthwire.TokenResponse{}, \"another\")\n\tif err := c.decode(raw, &result, \"decode renew response\"); err != nil {\n",
			typ:  oauthPkg + ".TokenResponse", route: "POST /v1/enrollments/{id}/renew",
		},
		{
			name: "a route the table does not declare", file: clientGo,
			from: "func (c *client) Self(",
			to:   "func (c *client) mutantList(ctx context.Context, signer proofSigner) error {\n\t_, err := c.doProof(ctx, signer, http.MethodGet, \"/v1/operator/containers\", nil)\n\treturn err\n}\n\nfunc (c *client) Self(",
			typ:  wirecheck.Undeclared, route: "GET /v1/operator/containers",
		},
	} {
		t.Run(mutant.name, func(t *testing.T) {
			t.Parallel()
			source := read(t, mutant.file)
			if strings.Count(source, mutant.from) == 0 {
				t.Fatalf("%s holds no %q for the mutant to change", mutant.file, mutant.from)
			}
			changed := strings.Replace(source, mutant.from, mutant.to, 1) + mutant.tail
			if mutant.typ == oauthPkg+".TokenResponse" {
				changed = strings.Replace(changed, "\t\""+wirePkg+"\"\n", "\t\""+oauthPkg+"\"\n\t\""+wirePkg+"\"\n", 1)
			}
			findings := checkCipher(t, map[string][]byte{mutant.file: []byte(changed)})
			if len(findings) != 1 || !strings.HasPrefix(findings[0].Type, mutant.typ) || (mutant.route != "" && findings[0].Route != mutant.route) {
				t.Fatalf("findings = %v, want one: %s on %q", findings, mutant.typ, mutant.route)
			}
			if !strings.HasSuffix(findings[0].Pos.Filename, mutant.file) {
				t.Errorf("the finding is at %s, want a line of %s", findings[0].Pos, mutant.file)
			}
		})
	}
}
