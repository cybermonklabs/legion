package boot_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
)

// TestConfigKindsAreRegistered: the kind config.ParseAccount gives an account of each form is the
// kind of the provider that verifies such an account's token, and that provider is one this build
// registers, so an API caller or a NATS service config.Load reads is never one no verifier claims.
// An account of no provider's form is refused naming every form this build reads, so an operator
// sees what the build takes rather than a kind name.
func TestConfigKindsAreRegistered(t *testing.T) {
	for _, c := range []struct {
		account string
		want    identity.Kind
	}{
		{"system:serviceaccount:example-ns:example-worker", kubernetes.Kind},
		{"google:example-fleet@example-project.iam.gserviceaccount.com", google.Kind},
	} {
		got, err := config.ParseAccount("BROKER_API_ACCOUNTS", "listener="+c.account, c.account)
		if err != nil {
			t.Fatalf("ParseAccount(%s): %v", c.account, err)
		}
		if got.Kind != c.want {
			t.Errorf("ParseAccount(%s).Kind = %q, want %q", c.account, got.Kind, c.want)
		}
		if !slices.Contains(boot.Kinds(), got.Kind) {
			t.Errorf("ParseAccount(%s).Kind = %q, which boot.Kinds() %v does not hold", c.account, got.Kind, boot.Kinds())
		}
	}
	// An account of no form this build reads: the refusal names each form, and the account is of
	// no kind at all.
	const unknown = "arn:aws:iam::111122223333:role/example"
	got, err := config.ParseAccount("BROKER_API_ACCOUNTS", "listener="+unknown, unknown)
	if err == nil {
		t.Fatalf("ParseAccount(%s) = %+v, want a refusal", unknown, got)
	}
	for _, form := range boot.AccountForms() {
		if !strings.Contains(err.Error(), form) {
			t.Errorf("ParseAccount(%s) refused with %q, which does not name the form %q this build reads", unknown, err, form)
		}
	}
	// Every form this build reads is a form of a kind it registers: a provider that reads no
	// account form (github today) names none, so there are at most as many forms as kinds.
	if len(boot.AccountForms()) == 0 || len(boot.AccountForms()) > len(boot.Kinds()) {
		t.Errorf("boot.AccountForms() = %v and boot.Kinds() = %v: each form belongs to a kind this build holds", boot.AccountForms(), boot.Kinds())
	}
}

// TestConfigLoadRefusesAnAccountOfAnOmittedKind is the other half of the omission acceptance,
// through the path an operator meets: with Google's registration left out of this build,
// config.Load refuses a BROKER_API_ACCOUNTS entry naming a Google account, and names the setting
// and the entry. The registry is restored by the seam's own cleanup.
func TestConfigLoadRefusesAnAccountOfAnOmittedKind(t *testing.T) {
	const account = "google:example-fleet@example-project.iam.gserviceaccount.com"
	entry := "listener=" + account
	boot.WithoutKind(t, "google")
	_, err := loadWith(t, map[string]string{"BROKER_API_ACCOUNTS": entry})
	if err == nil {
		t.Fatalf("config.Load took %s in a build with no google provider, want a refusal", entry)
	}
	for _, words := range []string{"BROKER_API_ACCOUNTS", entry} {
		if !strings.Contains(err.Error(), words) {
			t.Errorf("config.Load refused with %q, which does not name %q", err, words)
		}
	}
}

// TestConfigDeclaresNoProviderKind: `internal/cipher/config`'s non-test files declare no constant
// of type identity.Kind. A kind named there is a second place that decides which provider an
// account belongs to, which the registry's own parse already decides, and the two could disagree
// after a provider is added or left out of a build (-tags cipher_no_<kind>).
//
// Control: give a non-test file of that package `const x identity.Kind = "kubernetes"` and this
// test names the file, the constant and the kind.
func TestConfigDeclaresNoProviderKind(t *testing.T) {
	dir := filepath.Join("..", "..", "config")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	read := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		read++
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			general, isGeneral := decl.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value, isValue := spec.(*ast.ValueSpec)
				if !isValue || value.Type == nil {
					continue
				}
				selector, isSelector := value.Type.(*ast.SelectorExpr)
				if !isSelector || selector.Sel.Name != "Kind" {
					continue
				}
				if pkg, isName := selector.X.(*ast.Ident); isName && pkg.Name == "identity" {
					for i, named := range value.Names {
						declared := ""
						if i < len(value.Values) {
							if literal, isLiteral := value.Values[i].(*ast.BasicLit); isLiteral {
								declared = literal.Value
							}
						}
						t.Errorf("%s declares %s identity.Kind = %s; the registry's own parse decides an account's kind (boot.ParseAccount)", name, named.Name, declared)
					}
				}
			}
		}
	}
	// A run that parsed nothing says nothing: the package has files, so zero means the walk is
	// looking in the wrong place.
	if read == 0 {
		t.Fatalf("parsed no non-test file of %s, so this test enumerated nothing", dir)
	}
}
