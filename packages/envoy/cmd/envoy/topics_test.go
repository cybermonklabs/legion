package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/envoysettings"
	internalcipher "github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestHelpEnvironmentNamesWhatTheCommandReads holds the rows of `help environment` to the
// variables the command reads, both ways. The variables come from the packages that read them:
// every name agentsession.Detect and envoysettings.Load look up, every name the calls of
// listenerclient's broker route look up (cipherclient.MachineIdentity from each identity kind,
// TradeSession, MachineKey, TradeProjects and BrokerURLVar), and every name slackpost.Post and
// slackpost.Serve look up with the lookup slack message send, slack-poster serve and mcp serve's
// slack_post pass them, each found by running the call with an environment that grows until no
// new name is read; GCE_METADATA_HOST, which the metadata identity reads from the process;
// HTTP_PROXY, HTTPS_PROXY, NO_PROXY and TMPDIR, which Go's net/http reads for each listener and
// broker call and os.CreateTemp reads for the output of a bearer command (parent spec line 86:
// standard and host inputs keep their names and are listed); each name cmd/envoy itself passes to
// Settings.Lookup; and each name envoyops passes to its Config.Lookup.
func TestHelpEnvironmentNamesWhatTheCommandReads(t *testing.T) {
	environment := callWith(migration, "help", "environment")
	if environment.exit != 0 || environment.stderr != "" {
		t.Fatalf("help environment: exit %d, stderr %q", environment.exit, environment.stderr)
	}
	read := variablesTheCommandReads(t)
	t.Logf("the command reads %d variables: %s", len(read), strings.Join(slices.Sorted(maps.Keys(read)), " "))
	for _, problem := range topicProblems(environment.stdout, read) {
		t.Error(problem)
	}
}

// TestEnvironmentTopicCheckControls shows that each part of the environment check can fail: the
// search reaches a variable read only behind two others, the comparison names a read variable the
// topic leaves out and a row of a variable nothing reads, and the source scan finds a literal and
// a constant passed to Settings.Lookup and a literal passed to a Config.Lookup, but not a flag
// lookup.
func TestEnvironmentTopicCheckControls(t *testing.T) {
	planted := func(lookup func(string) (string, bool)) {
		if dir, _ := lookup("PLANTED_DIR"); filepath.IsAbs(dir) {
			if on, _ := lookup("PLANTED_SWITCH"); on == "1" {
				lookup("PLANTED_DEEP")
			}
		}
	}
	found := variablesRead(t, planted, []string{t.TempDir(), "1"})
	if want := map[string]bool{"PLANTED_DIR": true, "PLANTED_SWITCH": true, "PLANTED_DEEP": true}; !maps.Equal(found, want) {
		t.Errorf("the search found %v, want %v", found, want)
	}

	topic := "Environment\n\n  PLANTED_DIR     A directory.\n  PLANTED_SWITCH  1 turns it on.\n\nPLANTED_DEEP is named in prose, not in a row.\n"
	missing := topicProblems(topic, found)
	if !slices.Equal(missing, []string{"help environment does not name PLANTED_DEEP, which the command reads"}) {
		t.Errorf("a topic without PLANTED_DEEP gave %q", missing)
	}
	extra := topicProblems(topic+"  PLANTED_DEEP    Read.\n  PLANTED_UNREAD  Not read.\n", found)
	if !slices.Equal(extra, []string{"help environment names PLANTED_UNREAD, which the command does not read"}) {
		t.Errorf("a topic with PLANTED_UNREAD gave %q", extra)
	}

	dir := t.TempDir()
	source := "package main\n\nconst plantedVariable = \"PLANTED_CONSTANT\"\n\n" +
		"func f() {\n\tsettings.Lookup(\"PLANTED_LITERAL\")\n\tprogram.Settings.Lookup(plantedVariable)\n\to.config.Lookup(\"PLANTED_CONFIG\")\n\tcmd.Flags().Lookup(\"json\")\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "leaf.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err := settingsLookups(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"PLANTED_CONFIG", "PLANTED_CONSTANT", "PLANTED_LITERAL"}; !slices.Equal(names, want) {
		t.Errorf("the source scan found %q, want %q", names, want)
	}
	t.Logf("caught: %s; %s; %s", strings.Join(missing, ""), strings.Join(extra, ""), strings.Join(names, " "))
}

func TestHelpOutputAndExitCodeTopics(t *testing.T) {
	output := callWith(migration, "help", "output")
	for _, want := range []string{"--json", "--fields", "--all", "stdout", "stderr", "bare array"} {
		if !strings.Contains(output.stdout, want) {
			t.Errorf("help output does not name %q", want)
		}
	}
	exits := callWith(migration, "help", "exit-codes")
	for _, want := range []string{"envoy session send\n", "envoy topic follow\n", "envoy role claim\n", "  75  "} {
		if !strings.Contains(exits.stdout, want) {
			t.Errorf("help exit-codes does not hold %q", want)
		}
	}
	unknown := callWith(migration, "help", "nonesuch")
	if unknown.exit != 2 || unknown.stdout != "" || !strings.Contains(unknown.stderr, `"nonesuch"`) {
		t.Errorf("help nonesuch: exit %d, stdout %q, stderr %q", unknown.exit, unknown.stdout, unknown.stderr)
	}
}

// TestBroadcastExitCodeNamesTheRecoveryOfOneSend: help exit-codes gives exit 75 of session
// broadcast the recovery of spec lines 374 and 1228, envoy session send RECIPIENT
// --idempotency-key KEY with the same message, and offers no rerun with --invocation-id, since the
// broadcast is exempt from the caller's rerun.
func TestBroadcastExitCodeNamesTheRecoveryOfOneSend(t *testing.T) {
	exits := callWith(migration, "help", "exit-codes")
	_, section, found := strings.Cut(exits.stdout, "envoy session broadcast\n")
	if exits.exit != 0 || !found {
		t.Fatalf("help exit-codes: exit %d, no section of envoy session broadcast in %q", exits.exit, exits.stdout)
	}
	var meaning string
	for line := range strings.Lines(section) {
		if !strings.HasPrefix(line, "  ") {
			break
		}
		if rest, ok := strings.CutPrefix(line, "  75  "); ok {
			meaning = rest
		}
	}
	if meaning == "" {
		t.Fatalf("help exit-codes gives session broadcast no exit 75: %q", section)
	}
	for _, want := range []string{"envoy session send", "--idempotency-key", "same message"} {
		if !strings.Contains(meaning, want) {
			t.Errorf("exit 75 of session broadcast does not name %q: %q", want, meaning)
		}
	}
	if strings.Contains(meaning, "--invocation-id") {
		t.Errorf("exit 75 of session broadcast offers a rerun with --invocation-id: %q", meaning)
	}
}

// TestHelpTopicsOfTheListFlags: help environment names the sources of this machine in the order
// spec v58 line 2031 gives (ENVOY_MACHINE_ID, then HOSTNAME, then the output of hostname) for
// both list commands, and help output says that --all reads one complete answer with no pages
// (spec lines 2034 to 2037).
func TestHelpTopicsOfTheListFlags(t *testing.T) {
	environment := callWith(migration, "help", "environment").stdout
	var machine, hostname string
	for line := range strings.Lines(environment) {
		switch fields := strings.Fields(line); {
		case len(fields) > 0 && fields[0] == "ENVOY_MACHINE_ID":
			machine = line
		case len(fields) > 0 && fields[0] == "HOSTNAME":
			hostname = line
		}
	}
	if machine == "" || hostname == "" || strings.Index(environment, machine) > strings.Index(environment, hostname) {
		t.Errorf("help environment has ENVOY_MACHINE_ID row %q and HOSTNAME row %q; want both, ENVOY_MACHINE_ID first", machine, hostname)
	}
	for _, want := range []string{"session list --local", "session broadcast"} {
		if !strings.Contains(machine+hostname, want) {
			t.Errorf("the rows of this machine do not name %q: %q %q", want, machine, hostname)
		}
	}
	if !strings.Contains(hostname, "hostname") {
		t.Errorf("the HOSTNAME row %q does not say that the output of hostname comes last", hostname)
	}
	output := strings.Join(strings.Fields(callWith(migration, "help", "output").stdout), " ")
	if !strings.Contains(output, "--all sends no limit and reads one complete answer") || strings.Contains(output, "every page") {
		t.Errorf("help output does not say that --all reads one complete answer with no pages: %q", output)
	}
}

func variablesTheCommandReads(t *testing.T) map[string]bool {
	t.Helper()
	candidates := []string{t.TempDir(), "1", "http://127.0.0.1:9"}
	read := variablesRead(t, func(lookup func(string) (string, bool)) {
		agentsession.Detect(lookup, nil)
	}, candidates)
	maps.Copy(read, variablesRead(t, func(lookup func(string) (string, bool)) {
		_, _ = envoysettings.Load(lookup, "")
	}, candidates))
	starts := []map[string]string{{}}
	for _, kind := range []string{cipherclient.IdentityKubernetes, cipherclient.IdentityMetadata, cipherclient.IdentityPool, cipherclient.IdentityGitHubActions} {
		starts = append(starts, map[string]string{cipherclient.IdentityVar: kind})
	}
	maps.Copy(read, variablesRead(t, func(lookup func(string) (string, bool)) {
		get := func(name string) string {
			value, _ := lookup(name)
			return value
		}
		_, _ = cipherclient.MachineIdentity(get)
		_ = cipherclient.TradeSession(get, "")
		_, _ = cipherclient.MachineKey(get)
		_, _ = internalcipher.TradeProjects(get)
		_ = get(cipherclient.BrokerURLVar)
	}, candidates, starts...))
	read[googleidentity.MetadataHostVar] = true
	maps.Copy(read, slackVariablesRead(t))
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "TMPDIR"} {
		read[name] = true
	}
	for _, dir := range []string{".", "../../envoyops"} {
		names, err := settingsLookups(testcheckout.In(t, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			read[name] = true
		}
	}
	return read
}

func variablesRead(t *testing.T, read func(lookup func(string) (string, bool)), candidates []string, starts ...map[string]string) map[string]bool {
	t.Helper()
	runs := 0
	run := func(env map[string]string) []string {
		if runs++; runs > 20000 {
			t.Fatalf("the search for the variables read did not end after %d runs", runs-1)
		}
		var names []string
		read(func(name string) (string, bool) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
			value, ok := env[name]
			return value, ok
		})
		return names
	}
	if len(starts) == 0 {
		starts = []map[string]string{{}}
	}
	all := map[string]bool{}
	for _, start := range starts {
		seen := map[string]bool{}
		for _, name := range run(start) {
			seen[name] = true
		}
		for queue := []map[string]string{start}; len(queue) > 0; queue = queue[1:] {
			env := queue[0]
			for _, name := range run(env) {
				if _, set := env[name]; set {
					continue
				}
				for _, value := range candidates {
					child := maps.Clone(env)
					child[name] = value
					grew := false
					for _, reached := range run(child) {
						if !seen[reached] {
							seen[reached], grew = true, true
						}
					}
					if grew {
						queue = append(queue, child)
					}
				}
			}
		}
		maps.Copy(all, seen)
	}
	return all
}

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func slackVariablesRead(t *testing.T) map[string]bool {
	t.Helper()
	candidates := []string{t.TempDir(), "1", "http://127.0.0.1:9", slackposttest.SecretName, "https://slack.example/api"}
	bounded := func(read func(ctx context.Context)) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		read(ctx)
	}
	read := variablesRead(t, func(lookup func(string) (string, bool)) {
		bounded(func(ctx context.Context) {
			_, _ = slackpost.Post(ctx, slackpost.Environment{Lookup: lookup, Poster: []string{"/nonexistent/poster"}}, slackpost.Request{Channel: "C00000000", Text: "hello"})
		})
	}, candidates)
	maps.Copy(read, variablesRead(t, func(lookup func(string) (string, bool)) {
		bounded(func(ctx context.Context) {
			_ = slackpost.Serve(ctx, lookup, "envoy-test", strings.NewReader(`{"api":"http://127.0.0.1:9","channel":"C00000000","text":"hello"}`), io.Discard)
		})
	}, candidates))
	return read
}

func topicProblems(topic string, read map[string]bool) []string {
	named := map[string]bool{}
	var problems []string
	for _, line := range strings.Split(topic, "\n") {
		row, ok := strings.CutPrefix(line, "  ")
		if !ok || row == "" || row[0] < 'A' || row[0] > 'Z' {
			continue
		}
		listed, _, _ := strings.Cut(row, "  ")
		for _, name := range strings.Split(listed, ", ") {
			if !variableName.MatchString(name) {
				problems = append(problems, fmt.Sprintf("help environment row %q names %q, which is not a variable", line, name))
				continue
			}
			named[name] = true
		}
	}
	if len(named) == 0 {
		return append(problems, "help environment has no row that names a variable: UNKNOWN")
	}
	for _, name := range slices.Sorted(maps.Keys(read)) {
		if !named[name] {
			problems = append(problems, fmt.Sprintf("help environment does not name %s, which the command reads", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(named)) {
		if !read[name] {
			problems = append(problems, fmt.Sprintf("help environment names %s, which the command does not read", name))
		}
	}
	return problems
}

func settingsLookups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	constants := map[string]string{}
	var arguments []ast.Expr
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.CONST {
				for _, spec := range gen.Specs {
					value := spec.(*ast.ValueSpec)
					for i, ident := range value.Names {
						if i < len(value.Values) {
							if text, ok := stringLiteral(value.Values[i]); ok {
								constants[ident.Name] = text
							}
						}
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 1 && settingsLookup(call.Fun) {
				arguments = append(arguments, call.Args[0])
			}
			return true
		})
	}
	var names []string
	for _, argument := range arguments {
		name, ok := stringLiteral(argument)
		if ident, isIdent := argument.(*ast.Ident); isIdent {
			name, ok = constants[ident.Name]
		}
		if ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func settingsLookup(fun ast.Expr) bool {
	selector, ok := fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Lookup" {
		return false
	}
	switch receiver := selector.X.(type) {
	case *ast.Ident:
		return receiver.Name == "settings" || receiver.Name == "config"
	case *ast.SelectorExpr:
		return receiver.Sel.Name == "Settings" || receiver.Sel.Name == "config"
	}
	return false
}

func stringLiteral(expr ast.Expr) (string, bool) {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}
