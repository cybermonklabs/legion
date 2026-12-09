// Package builds constructs the cross-platform and backend-omission builds the cipher tests run.
package builds

import (
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

// Case keeps a subtest's name, real build and (for an omission) SDK control together. Command
// reads the environment when the subtest builds, including after a parallel subtest resumes.
type Case struct {
	Name    string
	Command func() cmdtest.Command
	Backend secretstore.Backend
}

// Each test looks up t.Name(), so a rename without migrating its constructor fails rather
// than leaving a stale owner with inventory credit.
var constructors = map[string]func() []Case{
	"TestTheAgentSecretsBinaryBuildsWithoutThePrompt": cross,
	"TestABuildWithoutAStoreLinksNoneOfItsSDK":        omissions,
}

func cross() []Case {
	cases := make([]Case, 0, 3)
	for _, target := range []struct{ os, arch string }{{"windows", "amd64"}, {"freebsd", "amd64"}, {"linux", "386"}} {
		cases = append(cases, Case{Name: target.os + "/" + target.arch, Command: func() cmdtest.Command {
			return cmdtest.Command{Name: "agent-secrets", Env: append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.os, "GOARCH="+target.arch)}
		}})
	}
	return cases
}

func omissions() []Case {
	stores := backends.All()
	cases := make([]Case, 0, len(stores))
	for _, backend := range stores {
		cases = append(cases, Case{Name: backend.ID(), Backend: backend, Command: func() cmdtest.Command {
			return cmdtest.Command{Name: "agent-secrets", Flags: []string{"-tags=cipher_no_" + backend.ID()}, Env: append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")}
		}})
	}
	return cases
}

// For returns the builds the named top-level test actually executes.
func For(test string) ([]Case, error) {
	owner, _, _ := strings.Cut(test, "/")
	constructor, ok := constructors[owner]
	if !ok {
		return nil, fmt.Errorf("no cipher builds owned by %s", owner)
	}
	return constructor(), nil
}

// Commands is the same constructors, for cmdtest.Describe's cross-module transport.
func Commands() map[string][]cmdtest.Command {
	commands := make(map[string][]cmdtest.Command, len(constructors))
	for owner, constructor := range constructors {
		cases := constructor()
		builds := make([]cmdtest.Command, 0, len(cases))
		for _, c := range cases {
			builds = append(builds, c.Command())
		}
		commands[owner] = builds
	}
	return commands
}
