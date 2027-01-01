package intake

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestProtectedConsumerNamesHoldEachDaemonDurable(t *testing.T) {
	for _, project := range []string{"INFRA", "LEGION"} {
		t.Run(project, func(t *testing.T) {
			consumers, err := natsgrant.DaemonConsumers(project)
			if err != nil {
				t.Fatal(err)
			}
			pc, err := natsgrant.NewProtectedConsumers([]string{project}, []string{"m"})
			if err != nil {
				t.Fatal(err)
			}
			durables := []string{githubConsumerName(project)}
			for _, consumer := range consumers {
				durables = append(durables, consumer.Name)
			}
			names := consumernames.DaemonDurables(project)
			grant := pc.Deny(natsgrant.Listener("m", nil), natsgrant.SessionListenerOwner("m"))
			for _, name := range durables {
				if !slices.Contains(names, name) {
					t.Errorf("daemon durable %s absent from its family: %v", name, names)
				}
				for _, fixed := range []string{name, name + "%2"} {
					deny := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + fixed
					if !slices.Contains(grant.PublishDeny, deny) {
						t.Errorf("listener can delete daemon durable %s: missing %s", fixed, deny)
					}
				}
			}
		})
	}
}

// TestIntakeSpellsNoConsumerNameItself keeps each name that the intake opens in consumernames, whose
// DaemonDurables the protected inventory reads. The probes of scoped_read.go, each a durable's logical
// name and a suffix that begins with -probe, are the exception: no inventory holds them.
func TestIntakeSpellsNoConsumerNameItself(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		read++
		for _, literal := range spelledConsumerNames(t, file, nil) {
			t.Errorf("%s spells the consumer name %s: take it from consumernames", file, literal)
		}
	}
	if read == 0 {
		t.Fatal("no Go source of the package was read")
	}
	planted := "package intake\nfunc planted(project string) string { return \"legion-go-\" + project + \"-planted\" }\n"
	if got := spelledConsumerNames(t, "planted.go", planted); !slices.Equal(got, []string{`"legion-go-"`}) {
		t.Fatalf("the read of a source that spells a consumer name found %q", got)
	}
}

func spelledConsumerNames(t *testing.T, file string, source any) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var spelled []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING && strings.Contains(literal.Value, "legion-go-") {
			spelled = append(spelled, literal.Value)
		}
		return true
	})
	return spelled
}
