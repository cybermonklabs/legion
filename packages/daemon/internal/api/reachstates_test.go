package api

import (
	"io"
	"log/slog"

	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const supervisePackage = "../supervise"

func claimStates(t *testing.T) []supervise.ClaimState {
	t.Helper()
	entries, err := os.ReadDir(supervisePackage)
	if err != nil {
		t.Fatal(err)
	}
	var states []supervise.ClaimState
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(supervisePackage, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			declared, ok := decl.(*ast.GenDecl)
			if !ok || declared.Tok != token.CONST {
				continue
			}
			states = append(states, claimStatesOf(t, name, declared)...)
		}
	}
	if len(states) == 0 {
		t.Fatalf("read no ClaimState from %s, where they are declared", supervisePackage)
	}
	for _, state := range slices.Concat(supervise.LiveStates(), supervise.RunsNothingStates()) {
		if !slices.Contains(states, state) {
			t.Fatalf("the scan of %s missed %s, which the package itself publishes", supervisePackage, state)
		}
	}
	return states
}

func claimStatesOf(t *testing.T, file string, declared *ast.GenDecl) []supervise.ClaimState {
	t.Helper()
	var states []supervise.ClaimState
	claimState := false
	for _, spec := range declared.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		named, _ := value.Type.(*ast.Ident)
		switch {
		case named != nil && named.Name == "ClaimState":
			claimState = true
		case claimState && value.Type == nil && len(value.Values) == 0:
			t.Fatalf("%s: %v repeats the ClaimState above it, which this scan does not read", file, value.Names)
		default:
			claimState = false
			continue
		}
		for _, expr := range value.Values {
			literal, ok := expr.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				t.Fatalf("%s: %v is a ClaimState this scan cannot read", file, value.Names)
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			states = append(states, supervise.ClaimState(text))
		}
	}
	return states
}

func statesTaken(all []supervise.ClaimState, takes func(supervise.ClaimState) bool) []supervise.ClaimState {
	var taken []supervise.ClaimState
	for _, state := range all {
		if takes(state) {
			taken = append(taken, state)
		}
	}
	return taken
}

func statesNamed(text string, all []supervise.ClaimState) []supervise.ClaimState {
	var named []supervise.ClaimState
	for _, state := range all {
		if regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(string(state)) + `(\W|$)`).MatchString(text) {
			named = append(named, state)
		}
	}
	return named
}

func sentenceNaming(t *testing.T, refusal, needle string) string {
	t.Helper()
	var found []string
	for _, sentence := range strings.Split(refusal, ". ") {
		if strings.Contains(sentence, needle) {
			found = append(found, sentence)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d sentences of %q name %q, want exactly one", len(found), refusal, needle)
	}
	return found[0]
}

type reachDoor struct {
	op               agentAction
	live             func(supervise.ClaimState) bool
	stopped          func(supervise.ClaimState) bool
	overADeadProcess func(supervise.ClaimState) bool
}

func reachDoors() []reachDoor {
	return []reachDoor{
		{op: freshSessionOp, live: agentRunning, stopped: startsAgain, overADeadProcess: storedWorking},
		{op: compactOp, live: supervise.TakesCompaction},
	}
}

func (d reachDoor) reaches(state supervise.ClaimState) bool {
	return d.live(state) || (d.stopped != nil && d.stopped(state)) ||
		(d.overADeadProcess != nil && d.overADeadProcess(state))
}

func refusalServer() *server {
	return &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func refusalRequest() *http.Request {
	return httptest.NewRequest(http.MethodPost, "/legion/v1/claims/compact", nil)
}
