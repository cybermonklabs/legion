//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
)

const (
	callerCaptureTest = "DISPATCH_TEST_DATABASE_URL=<a database of your own> go test -tags testhooks -count=1 -json " +
		"-run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' "
	callerCapturePackage = "./internal/dispatch/api/tests/routes/"
	callerCaptureFlag    = " -args -capture-caller-answers"
	callerModuleFlag     = " -capture-caller-module="
	callerMountsFlag     = " -capture-caller-mounts="
	callerAnswersPath    = "../../testdata/caller_answers"
)

var callerCaptureRun = regexp.MustCompile(`^` + regexp.QuoteMeta(callerCaptureTest) + `\./internal/dispatch/api/(?:\w+/)*` +
	regexp.QuoteMeta(callerCaptureFlag) + `(?:` + regexp.QuoteMeta(callerModuleFlag) + `(\S+)|` + regexp.QuoteMeta(callerMountsFlag) + `'[^']+')?$`)

var callerCaptureCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func callerCaptureCommand(module string) string {
	command := callerCaptureTest + callerCapturePackage + callerCaptureFlag
	if module != "" {
		command += callerModuleFlag + module
	}
	return command
}

func callerMountsCommand(names []string) string {
	return callerCaptureCommand("") + callerMountsFlag + "'" + strings.Join(names, ",") + "'"
}

func callerRowsCommand(names []string) string {
	return "; commit the product code, and then record the rows with this command in packages/envoy:\n\t" + callerMountsCommand(names)
}

func parseCallerReply(text string) (callerfixture.CallerReply, error) {
	var reply callerfixture.CallerReply
	if at := strings.LastIndex(text, ", Cache-Control: "); at >= 0 {
		text, reply.CacheControl = text[:at], text[at+len(", Cache-Control: "):]
	}
	text, reply.NamesExpiry = strings.CutSuffix(text, callerfixture.CallerNamesExpiry)
	text, reply.NamesKey = strings.CutSuffix(text, callerfixture.CallerNamesKey)
	if at := strings.LastIndex(text, ", Connection: "); at >= 0 {
		text, reply.Connection = text[:at], text[at+len(", Connection: "):]
	}
	if at := strings.Index(text, ", WWW-Authenticate: "); at >= 0 {
		text, reply.Challenge = text[:at], text[at+len(", WWW-Authenticate: "):]
	}
	status, code, _ := strings.Cut(text, " ")
	number, err := strconv.Atoi(status)
	if err != nil {
		return callerfixture.CallerReply{}, fmt.Errorf("the answer %q opens with no status: %w", text, err)
	}
	reply.Status, reply.Code = number, code
	return reply, nil
}

func callerReplyLeavesItsTarget(reply callerfixture.CallerReply) bool {
	switch reply.Status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

type callerAnswer struct {
	Method, Pattern, Case                           string
	Hooks, IssueCreateScope, Projects, Caller       string
	Status                                          int
	Code, WWWAuthenticate, Connection, CacheControl string
	NamesKey, NamesExpiry                           bool
	NamedCaller                                     string
}

func callerReplyWithCaller(reply callerfixture.CallerReply) string {
	if reply.Caller == "" {
		return reply.String()
	}
	return reply.String() + ", naming " + reply.Caller
}

func (answer callerAnswer) naming(got callerAnswer) callerAnswer {
	answer.NamedCaller = got.NamedCaller
	switch {
	case got.NamedCaller == "" || got.Status == http.StatusSwitchingProtocols || strings.Contains(answer.CacheControl, "no-store"):
	case got.Status >= http.StatusBadRequest && got.Method == http.MethodGet:
		answer.CacheControl = "private, no-store"
	default:
		answer.CacheControl = api.TaggedAnswerCacheControlForTest
	}
	return answer
}

type callerRow struct{ pattern, method, caseName, hooks, issueCreateScope, projects, caller string }

func (answer callerAnswer) row() callerRow {
	return callerRow{answer.Pattern, answer.Method, answer.Case, answer.Hooks, answer.IssueCreateScope, answer.Projects, answer.Caller}
}

func (answer callerAnswer) Reply() callerfixture.CallerReply {
	return callerfixture.CallerReply{Status: answer.Status, Code: answer.Code, Challenge: answer.WWWAuthenticate, Connection: answer.Connection,
		CacheControl: answer.CacheControl, NamesKey: answer.NamesKey, NamesExpiry: answer.NamesExpiry, Caller: answer.NamedCaller}
}

func (answer callerAnswer) where() string {
	where := fmt.Sprintf("%s as %s, on a server with test hooks %s", callerfixture.CallerMountName(answer.Method, answer.Pattern, answer.Case), answer.Caller, answer.Hooks)
	if answer.IssueCreateScope != "" {
		where += " and the issue-create scope " + answer.IssueCreateScope
	}
	if answer.Projects != "" {
		where += ", its projects " + answer.Projects
	}
	return where
}

type callerAnswers struct {
	BaseCommit string               `json:"base_commit"`
	Command    string               `json:"command"`
	Callers    []callerEntry        `json:"callers"`
	Mounts     []callerMountAnswers `json:"mounts"`
}

type callerMountAnswers struct {
	Method           string            `json:"method"`
	Pattern          string            `json:"pattern"`
	Case             string            `json:"case,omitempty"`
	Hooks            string            `json:"hooks"`
	IssueCreateScope string            `json:"issue_create_scope,omitempty"`
	Projects         string            `json:"projects,omitempty"`
	Answers          map[string]string `json:"answers"`
}

func (mount callerMountAnswers) mounted() callerMounted {
	return callerAnswer{
		Method: mount.Method, Pattern: mount.Pattern, Case: mount.Case, Hooks: mount.Hooks, IssueCreateScope: mount.IssueCreateScope, Projects: mount.Projects,
	}.mounted()
}

type callerFragment struct {
	path string
	callerAnswers
}

func (fragment callerFragment) module() string {
	return strings.TrimSuffix(filepath.Base(fragment.path), ".json")
}

func (fragment callerFragment) provenance() error {
	if !callerCaptureCommit.MatchString(fragment.BaseCommit) || strings.Trim(fragment.BaseCommit, "0") == "" {
		return fmt.Errorf("%s names the base commit %q, want a commit's whole hash", fragment.path, fragment.BaseCommit)
	}
	if ran := callerCaptureRun.FindStringSubmatch(fragment.Command); ran == nil || ran[1] != "" && ran[1] != fragment.module() {
		return fmt.Errorf("%s names the command %q, want that of a capture of every file or of %s", fragment.path, fragment.Command, fragment.module())
	}
	described := map[string]callerEntry{}
	for _, entry := range fragment.Callers {
		if _, twice := described[entry.ID]; twice {
			return fmt.Errorf("%s describes the caller %s twice", fragment.path, entry.ID)
		}
		described[entry.ID] = entry
	}
	answered := map[string]bool{}
	for _, mount := range fragment.Mounts {
		for caller := range mount.Answers {
			answered[caller] = true
		}
	}
	sent := callerEntries()
	for _, caller := range slices.Sorted(maps.Keys(answered)) {
		if entry := described[caller]; !slices.Contains(sent, entry) {
			return fmt.Errorf("%s answers the caller %s and describes it as %q, want the description of a caller the test sends", fragment.path, caller, entry.What)
		}
	}
	return nil
}

type callerRecording []callerFragment

func callerFragments(folder string) (callerRecording, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, fmt.Errorf("list the caller answers: %w", err)
	}
	fragments := make(callerRecording, len(entries))
	holder := map[callerMounted]string{}
	for at, entry := range entries {
		fragment := &fragments[at]
		fragment.path = filepath.Join(folder, entry.Name())
		raw, err := os.ReadFile(fragment.path)
		if err != nil {
			return nil, fmt.Errorf("read the caller answers: %w", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&fragment.callerAnswers); err != nil {
			return nil, fmt.Errorf("decode %s: %w", fragment.path, err)
		}
		for _, mount := range fragment.Mounts {
			mounted := mount.mounted()
			if held, twice := holder[mounted]; twice {
				return nil, fmt.Errorf("%s and %s both hold %s, want one", held, fragment.path, mounted)
			}
			holder[mounted] = fragment.path
		}
	}
	return fragments, nil
}

func (table callerAnswers) divided(recording callerRecording, module string) (callerRecording, error) {
	const unwritten = -1
	var divided callerRecording
	holder := map[callerMounted]int{}
	for _, fragment := range recording {
		at := unwritten
		if module == "" || fragment.module() == module {
			at = len(divided)
			divided = append(divided, callerFragment{fragment.path, callerAnswers{BaseCommit: table.BaseCommit, Command: table.Command, Callers: table.Callers}})
		}
		for _, mount := range fragment.Mounts {
			holder[mount.mounted()] = at
		}
	}
	var unheld []string
	for _, mount := range table.Mounts {
		at, held := holder[mount.mounted()]
		if held {
			if at != unwritten {
				divided[at].Mounts = append(divided[at].Mounts, mount)
			}
			continue
		}
		mount.Answers = map[string]string{}
		line, err := json.Marshal(mount)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", mount.mounted(), err)
		}
		unheld = append(unheld, string(line))
	}
	if len(unheld) > 0 {
		return nil, fmt.Errorf("no file of %s holds these mounts. Add each to the \"mounts\" of its module's file, <module>.json (a case, of its entry's), "+
			"which {\"mounts\": []} starts for a new module, and run the capture again:\n\t%s",
			callerAnswersPath, strings.Join(unheld, "\n\t"))
	}
	if module != "" && len(divided) == 0 {
		return nil, fmt.Errorf("%s has no %s.json, the file of the module to capture", callerAnswersPath, module)
	}
	return divided, nil
}

func (table callerAnswers) routes() map[string]bool {
	routes := map[string]bool{}
	for _, mount := range table.Mounts {
		routes[mount.mounted().mount] = true
	}
	return routes
}

func (recording callerRecording) gone(owed callerAnswers, module string) (rows int, routes []string) {
	standing := owed.routes()
	for _, fragment := range recording {
		if module != "" && fragment.module() != module {
			continue
		}
		for _, mount := range fragment.Mounts {
			if route := mount.mounted().mount; !standing[route] {
				rows += len(mount.Answers)
				routes = append(routes, route)
			}
		}
	}
	slices.Sort(routes)
	return rows, slices.Compact(routes)
}

func (table callerAnswers) recorded(recording callerRecording, owed callerAnswers) callerRecording {
	captured, mounted := map[callerMounted]callerMountAnswers{}, owed.routes()
	for _, mount := range table.Mounts {
		captured[mount.mounted()] = mount
	}
	var changed callerRecording
	for _, fragment := range recording {
		held := fragment.Mounts
		fragment.Mounts = nil
		for _, mount := range held {
			if answers, ok := captured[mount.mounted()]; ok {
				mount = answers
			}
			if mounted[mount.mounted().mount] {
				fragment.Mounts = append(fragment.Mounts, mount)
			}
		}
		if reflect.DeepEqual(fragment.Mounts, held) {
			continue
		}
		fragment.Callers = table.Callers
		if fragment.BaseCommit == "" {
			fragment.BaseCommit, fragment.Command = table.BaseCommit, table.Command
		}
		changed = append(changed, fragment)
	}
	return changed
}

func (fragment callerFragment) Rows(t *testing.T) []callerAnswer {
	t.Helper()
	var rows []callerAnswer
	for _, mount := range fragment.Mounts {
		for _, caller := range slices.Sorted(maps.Keys(mount.Answers)) {
			reply, err := parseCallerReply(mount.Answers[caller])
			if err != nil {
				t.Fatalf("%s holds %s %s's answer to %s as %v", fragment.path, mount.Method, mount.Pattern, caller, err)
			}
			rows = append(rows, callerAnswer{
				Method: mount.Method, Pattern: mount.Pattern, Case: mount.Case, Hooks: mount.Hooks, IssueCreateScope: mount.IssueCreateScope, Projects: mount.Projects,
				Caller: caller, Status: reply.Status, Code: reply.Code, WWWAuthenticate: reply.Challenge, Connection: reply.Connection,
				CacheControl: reply.CacheControl, NamesKey: reply.NamesKey, NamesExpiry: reply.NamesExpiry,
			})
		}
	}
	return rows
}

type callerEntry struct {
	ID   string `json:"id"`
	What string `json:"what"`
}

func (recording callerRecording) byRow(t *testing.T) map[callerRow]callerAnswer {
	t.Helper()
	want := map[callerRow]callerAnswer{}
	for _, fragment := range recording {
		for _, row := range fragment.Rows(t) {
			if _, twice := want[row.row()]; twice {
				t.Fatalf("%s holds two rows for %+v", callerAnswersPath, row.row())
			}
			want[row.row()] = row
		}
	}
	return want
}

func callerSourceCommit(ctx context.Context, dir string) (string, error) {
	git := func(args ...string) (string, error) {
		command := exec.CommandContext(ctx, "git", args...)
		command.Dir = dir
		command.Env = slices.DeleteFunc(command.Environ(), func(variable string) bool { return strings.HasPrefix(variable, "GIT_") })
		var stderr strings.Builder
		command.Stderr = &stderr
		out, err := command.Output()
		if err != nil {
			return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	changed, err := git("status", "--porcelain", "--untracked-files=normal", "--",
		":(top)", ":(top,exclude,glob)**/*_test.go", ":(exclude)"+filepath.Dir(callerAnswersPath))
	if err != nil {
		return "", err
	}
	if changed != "" {
		return "", fmt.Errorf("commit the product code the answers come from:\n%s", changed)
	}
	return git("rev-parse", "--verify", "HEAD^{commit}")
}

func (table callerAnswers) Write(t *testing.T, recording callerRecording, module string) {
	t.Helper()
	divided, err := table.divided(recording, module)
	if err != nil {
		t.Fatalf("the table is not written: %v", err)
	}
	divided.Write(t)
}

func (recording callerRecording) Write(t *testing.T) {
	t.Helper()
	for _, fragment := range recording {
		if err := os.WriteFile(fragment.path, fragment.encoded(t), 0o644); err != nil {
			t.Fatalf("write %s: %v", fragment.path, err)
		}
	}
}

func (table callerAnswers) encoded(t *testing.T) []byte {
	t.Helper()
	line := func(value any) []byte {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(value); err != nil {
			t.Fatalf("encode %T for %s: %v", value, callerAnswersPath, err)
		}
		return bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
	}
	comma := func(at, count int) string {
		if at == count-1 {
			return ""
		}
		return ","
	}
	var file bytes.Buffer
	fmt.Fprintf(&file, "{\n  \"base_commit\": %s,\n  \"command\": %s,\n  \"callers\": [\n", line(table.BaseCommit), line(table.Command))
	for at, entry := range table.Callers {
		fmt.Fprintf(&file, "    %s%s\n", line(entry), comma(at, len(table.Callers)))
	}
	file.WriteString("  ],\n  \"mounts\": [\n")
	for at, mount := range table.Mounts {
		fmt.Fprintf(&file, "%s%s\n", line(mount), comma(at, len(table.Mounts)))
	}
	file.WriteString("  ]\n}\n")
	return file.Bytes()
}

func callerTableOf(rows []callerAnswer) callerAnswers {
	byMount := map[[6]string]map[string]string{}
	for _, row := range rows {
		name := [6]string{row.Pattern, row.Method, row.Case, row.Hooks, row.IssueCreateScope, row.Projects}
		if byMount[name] == nil {
			byMount[name] = map[string]string{}
		}
		byMount[name][row.Caller] = row.Reply().String()
	}
	table := callerAnswers{Callers: callerEntries()}
	for _, name := range slices.SortedFunc(maps.Keys(byMount), func(a, b [6]string) int { return slices.Compare(a[:], b[:]) }) {
		table.Mounts = append(table.Mounts, callerMountAnswers{
			Pattern: name[0], Method: name[1], Case: name[2], Hooks: name[3], IssueCreateScope: name[4], Projects: name[5], Answers: byMount[name],
		})
	}
	return table
}

func callerEntries() []callerEntry {
	entries := make([]callerEntry, len(callerfixture.CapturedCallers()))
	for at, kind := range callerfixture.CapturedCallers() {
		entries[at] = callerEntry{ID: kind.Id, What: kind.What}
	}
	return entries
}

func callerRecordingOf(folder string) (callerRecording, error) {
	recording, err := callerFragments(folder)
	if err != nil {
		return nil, err
	}
	var refused []error
	for _, fragment := range recording {
		refused = append(refused, fragment.provenance())
	}
	return recording, errors.Join(refused...)
}

func readCallerAnswers(t *testing.T) callerRecording {
	t.Helper()
	recording, err := callerRecordingOf(callerAnswersPath)
	if err != nil {
		t.Fatal(err)
	}
	return recording
}
