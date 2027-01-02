package clitest

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// SensitiveCall is one planted call of a sensitive program: Args after the program's name, the
// exit code it must give and whether it is a completion request (Args starts with __complete or
// __completeNoDesc). Candidates is the set of words that a valid completion request must offer,
// each the first field of one candidate line, as the caller reads them from its tree's declared
// commands, flags and enum values; a refusal and a call that is not a completion request have
// none.
type SensitiveCall struct {
	Name       string
	Args       []string
	WantExit   int
	Completion bool
	Candidates []string
}

// SensitiveCase declares a program in sensitive mode, whose output never shows a word that the
// caller gave, and NormalBinary, the same command tree with sensitive mode off. Case lists the
// tree's commands, as the caller reads them from its command tree or printed catalogue, and its
// Env. When Endpoints is empty, Case.Server and Case.Env count contacts as Conformance's Case
// does; otherwise the Endpoints' recorders do, and Case.Server must be nil.
//
// Calls plant Token in every position of the sensitive contract. A call with WantExit 2 holds
// Token in one of its words, and together the calls with WantExit 2 hold it as a flag's value
// (--flag TOKEN), as --flag=TOKEN, as an unknown long flag (--TOKEN), in a shorthand cluster
// (-xTOKEN), as an unknown command at the root and under every group of Case, as a positional
// word after a leaf that takes none, and as an unknown help topic (help TOKEN). Each position
// but the help topic is also planted in a __complete call and in a __completeNoDesc call, before
// the word being completed: __complete secret TOKEN "".
type SensitiveCase struct {
	Case
	Token        string
	NormalBinary string
	Endpoints    []Endpoint
	Calls        []SensitiveCall
}

// SensitiveConformance first runs every call with WantExit 2 on NormalBinary and requires its
// output to show Token whole or in its Go-quoted form, completion requests included, so the check
// for leaked bytes is shown to see the token in each. Then it runs every call on bin and
// requires: the exit code WantExit; no Go runtime panic; no byte sequence of Token in the output,
// nor any of its space-separated words of four or more bytes that bin's own help does not print,
// nor their Go-quoted forms; nothing on stdout for a refusal; no recorder contact for a refusal or
// a completion request; and for a completion request nothing on stderr and a last line that is
// the completion directive, which is the only line of a refused completion request. A valid
// completion request must offer exactly its Candidates before its directive.
func SensitiveConformance(t *testing.T, bin string, c SensitiveCase) {
	t.Helper()
	if err := c.validate(); err != nil {
		unknown(t, err)
	}
	sensitive, errSensitive := resolveBinary(bin)
	normal, errNormal := resolveBinary(c.NormalBinary)
	if err := errors.Join(errSensitive, errNormal); err != nil {
		unknown(t, err)
	}
	env, servers := slices.Clone(c.Env), []contactRecorder{c.Server}
	if len(c.Endpoints) > 0 {
		started, err := startEndpoints(t, c.Endpoints)
		if err != nil {
			unknown(t, err)
		}
		env, servers = append(env, endpointEnv(started)...), endpointCounters(started)
	}
	h := newRunner(t, sensitive, filepath.Base(bin), env, servers)
	n := newRunner(t, normal, filepath.Base(c.NormalBinary), env, servers)
	help := h.run("--help")
	if help.failed != "" || help.code != 0 {
		t.Fatalf("clitest: %s: exit %d %s, so the words of its help are not known: UNKNOWN%s", help.argv, help.code, help.failed, help.output())
	}
	leaks := newLeakCheck(c.Token, help.stdout+help.stderr)
	t.Logf("the leak check looks for %s", leaks)
	t.Run("normal-mode", func(t *testing.T) {
		for _, call := range c.Calls {
			if call.WantExit != 2 {
				continue
			}
			r := n.run(call.Args...)
			if found := leaks.findWhole(r.stdout + r.stderr); found != "" {
				t.Logf("%s: the normal program's output shows %q", r.argv, found)
				continue
			}
			t.Errorf("%s: the normal program's output shows neither the token nor its Go-quoted form, so the leak check is not shown to see the token there: UNKNOWN%s", r.argv, r.output())
		}
	})
	t.Run("sensitive-mode", func(t *testing.T) {
		for _, call := range c.Calls {
			t.Run(call.Name, func(t *testing.T) { h.sensitiveCall(t, call, leaks) })
		}
	})
}

func (h *harness) sensitiveCall(t *testing.T, call SensitiveCall, leaks leakCheck) {
	t.Helper()
	r := h.run(call.Args...)
	if r.wantExit(t, call.WantExit) && r.crashed() {
		t.Errorf("%s: the Go runtime ended it, with a panic or a fatal error%s", r.argv, r.output())
	}
	if found := leaks.find(r.stdout + r.stderr); found != "" {
		t.Errorf("%s: its output shows %q, from the token it was given%s", r.argv, found, r.output())
	}
	if call.WantExit == 2 || call.Completion {
		switch {
		case len(r.requests) > 0:
			t.Errorf("%s: made %d request(s), want none: %s%s", r.argv, len(r.requests), strings.Join(r.requests, ", "), r.output())
		case r.connections > 0:
			t.Errorf("%s: opened %d connection(s) to a recorder, want none%s", r.argv, r.connections, r.output())
		}
	}
	if !call.Completion {
		if call.WantExit == 2 && r.stdout != "" {
			t.Errorf("%s: a refusal printed on standard output%s", r.argv, r.output())
		}
		return
	}
	if r.stderr != "" {
		t.Errorf("%s: a completion request printed on standard error%s", r.argv, r.output())
	}
	lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	switch last := lines[len(lines)-1]; {
	case !directiveLine.MatchString(last):
		t.Errorf("%s: its last line is %q, not a completion directive%s", r.argv, last, r.output())
	case call.WantExit == 2 && len(lines) > 1:
		t.Errorf("%s: a refused completion request printed %d candidate line(s) before its directive%s", r.argv, len(lines)-1, r.output())
	case call.WantExit == 0 && len(lines) == 1:
		t.Errorf("%s: a valid completion request printed no candidate before its directive, so it is not shown to complete%s", r.argv, r.output())
	case call.WantExit == 0:
		offered := make([]string, 0, len(lines)-1)
		for _, candidate := range lines[:len(lines)-1] {
			word, _, _ := strings.Cut(candidate, "\t")
			offered = append(offered, word)
		}
		slices.Sort(offered)
		if want := slices.Sorted(slices.Values(call.Candidates)); !slices.Equal(offered, want) {
			t.Errorf("%s: it offers the candidates %q, want the declared %q%s", r.argv, offered, want, r.output())
		}
	}
}

var directiveLine = regexp.MustCompile(`^:[0-9]+$`)

type leakCheck struct {
	token string
	forms []string
}

const leakWordMin = 4

func newLeakCheck(token, help string) leakCheck {
	forms := []string{token, quotedForm(token)}
	for _, word := range strings.Fields(token) {
		if len(word) >= leakWordMin && !strings.Contains(help, word) {
			forms = append(forms, word, quotedForm(word))
		}
	}
	slices.Sort(forms)
	return leakCheck{token: token, forms: slices.Compact(forms)}
}

func quotedForm(s string) string {
	quoted := strconv.Quote(s)
	return quoted[1 : len(quoted)-1]
}

func (l leakCheck) find(output string) string { return findForm(output, l.forms) }

func (l leakCheck) findWhole(output string) string {
	return findForm(output, []string{l.token, quotedForm(l.token)})
}

func findForm(output string, forms []string) string {
	for _, form := range forms {
		if strings.Contains(output, form) {
			return form
		}
	}
	return ""
}

func (l leakCheck) String() string {
	quoted := make([]string, len(l.forms))
	for i, form := range l.forms {
		quoted[i] = strconv.Quote(form)
	}
	return strings.Join(quoted, ", ")
}

func unknown(t *testing.T, err error) {
	t.Helper()
	message := err.Error()
	if !strings.HasSuffix(message, "UNKNOWN") {
		message += ": UNKNOWN"
	}
	t.Fatalf("clitest: %s", message)
}

func resolveBinary(bin string) (string, error) {
	if bin == "" {
		return "", errors.New("no binary is named")
	}
	path, err := exec.LookPath(bin)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return "", fmt.Errorf("the binary %s cannot be run: %v", bin, err)
	}
	return path, nil
}

func (c SensitiveCase) validate() error {
	if len(c.Commands) == 0 {
		return errors.New("Case.Commands lists no command, so the positions under each group are not known")
	}
	if err := c.validateCommands(); err != nil {
		return err
	}
	switch {
	case len(c.Endpoints) > 0 && c.Server != nil:
		return errors.New("the case gives both Endpoints and Case.Server, and Endpoints replace Case.Server's recorder")
	case len(c.Endpoints) > 0:
		if err := validateEndpoints(c.Endpoints, c.Env, "Case.Env"); err != nil {
			return err
		}
	default:
		if err := c.validateServer(); err != nil {
			return err
		}
	}
	if !slices.ContainsFunc(strings.Fields(c.Token), func(word string) bool { return len(word) >= leakWordMin }) {
		return fmt.Errorf("Token %q has no word of %d or more bytes, so a shortened leak of it cannot be told from other output", c.Token, leakWordMin)
	}
	if c.NormalBinary == "" {
		return errors.New("NormalBinary is empty, so the leak check is not shown to see the token")
	}
	if len(c.Calls) == 0 {
		return errors.New("Calls is empty, so no planted call is checked")
	}
	names := map[string]bool{}
	planted := map[string]bool{}
	completes := false
	for _, call := range c.Calls {
		valid := call.Completion && call.WantExit == 0
		switch {
		case call.Name == "" || names[call.Name]:
			return fmt.Errorf("the call %q has no name of its own", call.Name)
		case len(call.Args) == 0:
			return fmt.Errorf("the call %s gives no argument", call.Name)
		case call.WantExit != 0 && call.WantExit != 2:
			return fmt.Errorf("the call %s wants exit %d, and a sensitive call is valid (0) or refused (2)", call.Name, call.WantExit)
		case call.Completion != completionRequest(call.Args):
			return fmt.Errorf("the call %s has Completion %t, and its first word is %q", call.Name, call.Completion, call.Args[0])
		case call.Completion && len(call.Args) < 2:
			return fmt.Errorf("the completion call %s gives no word to complete", call.Name)
		case call.WantExit == 2 && !slices.ContainsFunc(call.Args, func(arg string) bool { return strings.Contains(arg, c.Token) }):
			return fmt.Errorf("the refused call %s holds no token", call.Name)
		case valid && len(call.Candidates) == 0:
			return fmt.Errorf("the valid completion request %s declares no Candidates, so what it offers is not checked", call.Name)
		case !valid && len(call.Candidates) > 0:
			return fmt.Errorf("the call %s declares Candidates, and only a valid completion request offers candidates", call.Name)
		}
		names[call.Name] = true
		completes = completes || valid
		if call.WantExit == 2 {
			for _, position := range c.positions(call) {
				planted[position] = true
			}
		}
	}
	if !completes {
		return errors.New("Calls holds no valid completion request, so the candidates of sensitive completion are not checked")
	}
	if missing := c.missingPositions(planted); len(missing) > 0 {
		return fmt.Errorf("no refused call plants the token %s", strings.Join(missing, "; "))
	}
	return nil
}

func completionRequest(args []string) bool {
	return len(args) > 0 && (args[0] == "__complete" || args[0] == "__completeNoDesc")
}

func (c SensitiveCase) groups() (groups, leaves [][]string) {
	all := slices.Concat(c.Commands, c.Hidden)
	for _, command := range all {
		if len(children(all, command)) > 0 {
			groups = append(groups, command)
		} else {
			leaves = append(leaves, command)
		}
	}
	return groups, leaves
}

func (c SensitiveCase) positions(call SensitiveCall) []string {
	form, args := "", call.Args
	if call.Completion {
		form, args = args[0]+" ", args[1:len(args)-1]
	}
	groups, leaves := c.groups()
	var found []string
	if slices.Equal(args, []string{"help", c.Token}) {
		found = append(found, form+"as an unknown help topic")
	}
	for i, arg := range args {
		switch {
		case arg == c.Token && i > 0 && len(args[i-1]) > 1 && strings.HasPrefix(args[i-1], "-") && !strings.Contains(args[i-1], "="):
			found = append(found, form+"as a flag's value")
		case arg == "--"+c.Token:
			found = append(found, form+"as an unknown long flag")
		case strings.HasPrefix(arg, "--") && strings.HasSuffix(arg, "="+c.Token) && len(arg) > len(c.Token)+3:
			found = append(found, form+"as --flag=TOKEN")
		case !strings.HasPrefix(arg, "--") && strings.HasPrefix(arg, "-") && strings.HasSuffix(arg, c.Token) && len(arg) > len(c.Token)+1:
			found = append(found, form+"in a shorthand cluster")
		}
	}
	if len(args) > 0 && args[len(args)-1] == c.Token {
		path := args[:len(args)-1]
		switch {
		case len(path) == 0:
			found = append(found, form+"as an unknown command at the root")
		case slices.ContainsFunc(groups, func(group []string) bool { return slices.Equal(group, path) }):
			found = append(found, form+"as an unknown command under "+words(path))
		case slices.ContainsFunc(leaves, func(leaf []string) bool { return slices.Equal(leaf, path) }):
			found = append(found, form+"as a positional word after a leaf")
		}
	}
	return found
}

func (c SensitiveCase) missingPositions(planted map[string]bool) []string {
	groups, _ := c.groups()
	want := []string{"as a flag's value", "as --flag=TOKEN", "as an unknown long flag", "in a shorthand cluster", "as an unknown command at the root", "as a positional word after a leaf"}
	for _, group := range groups {
		want = append(want, "as an unknown command under "+words(group))
	}
	var missing []string
	for _, form := range []string{"", "__complete ", "__completeNoDesc "} {
		for _, position := range want {
			if !planted[form+position] {
				missing = append(missing, form+position)
			}
		}
	}
	if !planted["as an unknown help topic"] {
		missing = append(missing, "as an unknown help topic")
	}
	return missing
}
