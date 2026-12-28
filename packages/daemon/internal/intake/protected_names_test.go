package intake

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestProtectedConsumerNamesHoldEachDaemonDurable(t *testing.T) {
	t.Parallel()
	builders := map[string]func(project, projectToken string) string{
		"dispatchConsumerName": func(project, _ string) string { return dispatchConsumerName(project) },
		"githubConsumerName":   func(project, _ string) string { return githubConsumerName(project) },
		"WakeConsumerName":     func(project, _ string) string { return WakeConsumerName(project) },
		"handoffConsumerName":  func(_, projectToken string) string { return handoffConsumerName(projectToken) },
	}
	tabled := slices.Sorted(maps.Keys(builders))
	declared := consumerNameBuilders(t, ".")
	for _, builder := range missingFrom(declared, tabled) {
		t.Errorf("%s builds a consumer name that this test does not check: add it to the table of this test, and the name it builds to consumernames.DaemonDurables", builder)
	}
	for _, builder := range missingFrom(tabled, declared) {
		t.Errorf("the table of this test holds %s, which the package's sources do not declare", builder)
	}
	for _, project := range []string{"INFRA", "LEGION"} {
		t.Run(project, func(t *testing.T) {
			projectToken, err := listenerwire.LegionProjectToken(project)
			if err != nil {
				t.Fatal(err)
			}
			pc, err := natsgrant.NewProtectedConsumers([]string{project}, []string{"m"})
			if err != nil {
				t.Fatal(err)
			}
			names := consumernames.DaemonDurables(project)
			grant := pc.Deny(natsgrant.Listener("m"), natsgrant.SessionListenerOwner("m"))
			for _, builder := range tabled {
				name := builders[builder](project, projectToken)
				if !slices.Contains(names, name) {
					t.Errorf("daemon durable %s of %s absent from consumernames.DaemonDurables: %v", name, builder, names)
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

func consumerNameBuilders(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var builders []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if ok && function.Recv == nil && strings.HasSuffix(function.Name.Name, "ConsumerName") {
				builders = append(builders, function.Name.Name)
			}
		}
	}
	if len(builders) == 0 {
		t.Fatalf("the read of the Go sources in %s found no function whose name ends in ConsumerName", dir)
	}
	return builders
}
