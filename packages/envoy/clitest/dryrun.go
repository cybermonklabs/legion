package clitest

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var dryRunFlagLine = regexp.MustCompile(`(?m)^\s+(?:-\w, )?--dry-run\b`)

// dryRun is case 8. Every dry run makes no connection to the server, apart from the dry runs of
// the commands in Case.DryRunReads, read-only previews such as envoy's session broadcast (spec
// R15 of INFRA-3469): each of their runs makes exactly one request, a GET with no limit and no
// page_token, so one complete read, and no write. The dry runs are Case.DryRuns and each help
// example, of each listed command, that holds --dry-run. A command whose help shows the flag
// --dry-run and none of whose dry runs case 8 runs fails, named. A program takes part in case 8 by
// listing Case.DryRuns or Case.DryRunReads; a Case that lists neither skips case 8 and names each
// command whose help shows --dry-run, since another program's dry run may be a server-side one.
func (h *harness) dryRun(t *testing.T) {
	type dry struct {
		command []string
		args    []string
		from    string
	}
	var runs []dry
	takes := map[string]bool{}
	for _, command := range h.commands {
		r := h.run(slices.Concat([]string{"help"}, command)...)
		if !r.wantExit(t, 0) {
			continue
		}
		if dryRunFlagLine.MatchString(r.stdout) {
			takes[words(command)] = true
		}
		for _, example := range examples(r.stdout, h.name) {
			if slices.Contains(example, "--dry-run") && slices.Equal(example[:min(len(command), len(example))], command) {
				runs = append(runs, dry{command, example, "the help example of " + words(command)})
			}
		}
	}
	for _, args := range h.dryRuns {
		command := h.commandOf(args)
		if command == nil || !slices.Contains(args, "--dry-run") {
			t.Errorf("Case.DryRuns lists %q, which is no dry run of a listed command", words(args))
			continue
		}
		runs = append(runs, dry{command, args, "Case.DryRuns"})
	}
	if len(h.dryRuns) == 0 && len(h.dryRunReads) == 0 {
		t.Skipf("case 8: Case lists no dry run, so this program takes no part in case 8; the help of %d commands was read, and these show --dry-run: %q", len(h.commands), slices.Sorted(maps.Keys(takes)))
	}
	ran := map[string]bool{}
	for _, run := range runs {
		ran[words(run.command)] = true
	}
	for command := range takes {
		if !ran[command] {
			t.Errorf("%s takes --dry-run, and case 8 runs none of its dry runs: give it a help example or list it in Case.DryRuns", command)
		}
	}
	if len(runs) == 0 {
		t.Fatalf("case 8: Case lists dry runs, and none ran: UNKNOWN")
	}
	for _, run := range runs {
		r := h.run(run.args...)
		if r.failed != "" || r.crashed() {
			t.Errorf("%s (%s): %s%s", r.argv, run.from, r.failed, r.output())
			continue
		}
		if !slices.ContainsFunc(h.dryRunReads, func(c []string) bool { return slices.Equal(c, run.command) }) {
			if len(r.requests) > 0 || r.connections > 0 {
				t.Errorf("%s (%s): a dry run of %s, which may not connect, made %d connection(s) and the requests %q%s", r.argv, run.from, words(run.command), r.connections, r.requests, r.output())
			}
			continue
		}
		if len(r.requests) != 1 {
			t.Errorf("%s (%s): the preview of %s made the requests %q; want exactly one complete read%s", r.argv, run.from, words(run.command), r.requests, r.output())
			continue
		}
		if err := completeRead(r.requests[0]); err != nil {
			t.Errorf("%s (%s): the preview of %s sent %q: %v%s", r.argv, run.from, words(run.command), r.requests[0], err, r.output())
		}
	}
}

// completeRead says why request, "METHOD URI", is no complete read: a method other than GET is a
// write, and a limit or page_token asks for one page of the set.
func completeRead(request string) error {
	method, target, _ := strings.Cut(request, " ")
	if method != "GET" {
		return fmt.Errorf("%s is a write", method)
	}
	parsed, err := url.ParseRequestURI(target)
	if err != nil {
		return err
	}
	for _, key := range []string{"limit", "page_token"} {
		if parsed.Query().Has(key) {
			return fmt.Errorf("its query holds %s, so it reads one page, not the whole set", key)
		}
	}
	return nil
}

// commandOf is the longest listed command that args start with.
func (h *harness) commandOf(args []string) []string {
	var found []string
	for _, command := range h.commands {
		if len(command) > len(found) && len(command) <= len(args) && slices.Equal(args[:len(command)], command) {
			found = command
		}
	}
	return found
}

// examples are the command lines of a help's Examples section that run program, as the words
// after the program's name.
func examples(help, program string) [][]string {
	var found [][]string
	in := false
	for line := range strings.Lines(help) {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "Examples:":
			in = true
		case in && trimmed == "":
		case in && !strings.HasPrefix(line, " "):
			in = false
		case in:
			if fields := strings.Fields(trimmed); len(fields) > 1 && fields[0] == program {
				found = append(found, fields[1:])
			}
		}
	}
	return found
}
