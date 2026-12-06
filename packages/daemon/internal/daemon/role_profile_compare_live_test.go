//go:build e2e

// The two reads of the role-profile live proofs (role_profile_live_test.go) that look past
// Legion's own catalogs:
//
//   - the repository's own role files: the stand-in GitHub serves the issues' repository's
//     `.legion/roles/<role>.md` for every role but one, each with a marker of its own, and each
//     launch of the project whose setting selects the rebuilt roles holds the daemon's preamble
//     (runtime.RepositoryRolePreamble) and its role's file after Legion's role text and before its
//     addressing, while the role with no file, and every launch of a project with no setting or the
//     legacy one, holds no part of any. The daemon composes the file in before the pane or pod
//     exists, read through GitHub's contents API at the repository's default branch (the
//     controller's from its project's default repository, which Dispatch's project list names).
//   - main's launches (tmux alone): each launch of the project with no setting is held, byte for
//     byte, to the same launch from main: its system prompt, its tools and its first message. The
//     main leg runs the launches on main's pi-envoy, pi-legion and claude-envoy, built from main's
//     tree, under this checkout's daemon; the daemon's text in each of its requests is composed
//     again from main's role texts, part for part (the legacy catalog's snapshot names each part
//     by its path in main's tree), so main's request is main's plugins' and main's role texts'.
//     Every run of lines that differs is written to the evidence with the part files it comes
//     from: a run of the system prompt passes only where each of main's lines in it is one that a
//     line diff of a part's file on main and its copy in this checkout removes, and each of this
//     checkout's lines one that such a diff adds, and any other run fails the check.

package daemon

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ---- the repository's own role files -------------------------------------------------------------

// roleProfileRepoRoles is every role a launch of the proof takes, and roleProfileRepoRoleMissing
// the one whose file the repository does not hold: its launch shows that a role with no file gets
// no part of another's.
var roleProfileRepoRoles = []claim.Role{
	claim.RoleController, claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer,
	claim.RoleTester, claim.RoleReviewer, claim.RoleMerger,
}

const roleProfileRepoRoleMissing = claim.RoleMerger

// repoRole is the repository's .legion/roles/<role>.md, and false where it holds none.
func (r *roleProfileRun) repoRole(role claim.Role) (string, bool) {
	if role == roleProfileRepoRoleMissing || !slices.Contains(roleProfileRepoRoles, role) {
		return "", false
	}
	return "# The " + string(role) + " in this repository\n\n" + r.repoRoleMarker(role) +
		": this repository's own guidance for its " + string(role) + ".\n", true
}

// repoRoleMarker is the line that tells role's file from every other text a request carries.
func (r *roleProfileRun) repoRoleMarker(role claim.Role) string {
	return "role-profile-repo-role " + string(role) + " " + r.repoSuffix
}

// serveRepoRole answers GitHub's contents API for the repository's .legion/roles/<file>: the
// file's raw bytes where the request asks for the raw media type, its JSON with the bytes in
// base64 otherwise, and 404 for a role with no file or a ref other than the default branch's
// resolved head commit SHA. Each read is recorded.
func (r *roleProfileRun) serveRepoRole(w http.ResponseWriter, req *http.Request, file string) {
	role, isMarkdown := strings.CutSuffix(file, ".md")
	body, held := r.repoRole(claim.Role(role))
	ref := req.URL.Query().Get("ref")
	held = held && isMarkdown && ref == r.head
	r.mu.Lock()
	r.repoReads = append(r.repoReads, fmt.Sprintf("%s ref=%q accept=%q served=%t", file, ref, req.Header.Get("Accept"), held))
	r.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	if strings.Contains(req.Header.Get("Accept"), "raw") {
		w.Header().Set("Content-Type", "application/vnd.github.raw+json")
		_, _ = io.WriteString(w, body)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "file", "name": file, "path": ".legion/roles/" + file, "encoding": "base64",
		"size": len(body), "content": base64.StdEncoding.EncodeToString([]byte(body)),
	})
}

// checkRepositoryRoles holds where the repository's role files reach each first request: under the
// rebuilt setting a launch whose role has a file holds that file whole between Legion's role text
// and its addressing, beside a line of the composition's own (what the file does not change), and
// no other file's marker; the launch of the role with no file holds nothing there; and under the
// legacy catalog no launch holds any part of any file.
func (l *roleProfileLeg) checkRepositoryRoles(c *roleProfileCheck) {
	r := l.run
	reads := l.spec.profile == config.RoleProfileRebuilt
	for _, w := range l.claims {
		first := w.first()
		if first == nil || w.contribution == nil {
			c.failFor(w, "%s has no first request whose daemon text the prompt check found, so where its repository role file stands cannot be read", w.token)
			continue
		}
		body, held := r.repoRole(w.role)
		owned := reads && held
		repository := w.contribution.repository
		w.result.Prompt["repositoryFile"] = repository
		var stray []string
		for _, role := range roleProfileRepoRoles {
			if owned && role == w.role {
				continue
			}
			if marker := r.repoRoleMarker(role); strings.Contains(string(first.body), marker) {
				stray = append(stray, marker)
			}
		}
		if len(stray) > 0 {
			c.failFor(w, "%s's first request holds %q, of a repository role file the %s profile gives this launch no part of", w.token, stray, l.spec.profile.Word())
		}
		switch {
		case owned:
			// The daemon's preamble, which says what the file does not change, then the file.
			want := w.sent(runtime.RepositoryRolePreamble + "\n\n" + strings.TrimRight(body, "\n"))
			if repository != want {
				c.failFor(w, "%s's prompt holds %s between Legion's %s text and its addressing, where the daemon's preamble and the repository's .legion/roles/%s.md go (%s)",
					w.token, promptShown(repository), w.role, w.role, promptShown(want))
				continue
			}
			c.note("%s holds the daemon's preamble and .legion/roles/%s.md after Legion's text and before its addressing", w.slug, w.role)
		case repository != "":
			c.failFor(w, "%s's prompt holds %s between Legion's text and its addressing, where the %s profile, for the %s, reads no repository role file",
				w.token, promptShown(repository), l.spec.profile.Word(), w.role)
		default:
			c.note("%s holds nothing between Legion's text and its addressing (%s profile, the repository's file for the %s: %t)", w.slug, l.spec.profile.Word(), w.role, held)
		}
	}
	r.mu.Lock()
	served := slices.Clone(r.repoReads)
	r.mu.Unlock()
	c.note("the daemon's reads of the repository's role files so far (%d): %s", len(served), strings.Join(served, "; "))
}

// ---- main's launches -------------------------------------------------------------------------------

var (
	roleProfileUUID     = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	roleProfileTime     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?)?`)
	roleProfileSlugRune = regexp.MustCompile(`[^A-Za-z0-9]`)
)

// compareWithMain holds each launch of head, the project with no setting, to the same launch of
// main, the leg on main's plugins: its system prompt, with the daemon's text composed from main's
// role texts, its tools and its first message, each line by line once the run's own names (the
// project, the state directory, the homes and plugin directories, ids and times) are made one.
// Every run of lines that differs is written to legs/main/<launch>.diff and printed. The daemon
// composes head's system prompt from the legacy catalog's parts, so a run of the system prompt
// passes only where it comes from the parts' own changes (partDiffs): each of main's lines in it
// is one that a part's diff removes and each of head's lines one that a part's diff adds, and the
// report names those parts. The tools and the first message have no part files: a run that differs
// in them fails the launch unless it is exactly one of a-controller's routes the driver names
// (roleProfileControllerRoutes), as every other run of the system prompt does.
func (r *roleProfileRun) compareWithMain(c *roleProfileCheck, head, main *roleProfileLeg) {
	normal := r.normalizer(head, main)
	for _, w := range head.claims {
		m := main.claim(w.slug)
		a, b := w.first(), m.first()
		if a == nil || b == nil {
			c.failFor(w, "the %s sent no first request at this checkout or from main", w.slug)
			continue
		}
		paths := main.rolePaths(m, main.expected)
		found, err := locateContribution(b.req.systemBlocks(), m.sent(main.composed(paths)), m.sent(main.deployment), main.addressingPrefix(m))
		if err != nil {
			c.failFor(w, "main's %s: %v", w.slug, err)
			continue
		}
		mainPaths, err := r.mainPaths(paths)
		if err != nil {
			c.failFor(w, "main's %s: %v", w.slug, err)
			continue
		}
		composed, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: mainPaths, Addressing: found.addressing, DeploymentInstructionsPath: main.instructions})
		if err != nil {
			r.t.Fatal(err)
		}
		composed = m.sent(composed)
		// Each part file as the harness puts it in its request, so a part's changed line reads as
		// the request holds it (an Oh My Pi table row without its cells' padding).
		diffs, err := r.partDiffs(paths, mainPaths, func(text string) string { return normal(m.sent(text)) })
		if err != nil {
			r.t.Fatal(err)
		}
		texts := []struct {
			name, main, head string
			// diffs is the parts the text is composed from: the system prompt's, and none for the
			// tools or the first message.
			diffs []roleProfilePartDiff
			// unordered compares the text's lines in sorted order: a Claude Code session start's
			// hooks add their contexts to its first message in the order they finish, which no
			// launch input decides.
			unordered bool
		}{
			{"system prompt", strings.Replace(b.req.systemText(), found.text, composed, 1), a.req.systemText(), diffs, false},
			{"tools", toolLines(b.req), toolLines(a.req), nil, false},
			{"first message", firstMessage(b.req), firstMessage(a.req), nil, w.backend == runtime.BackendClaude},
		}
		var report strings.Builder
		fromParts, routes, others := 0, 0, 0
		for _, text := range texts {
			mainText, headText := normal(text.main), normal(text.head)
			if text.unordered {
				// Claude Code joins its session start hooks' contexts after one prefix, so the
				// hook that finishes first shares the prefix's line.
				mainText = strings.ReplaceAll(mainText, "hook additional context: ", "hook additional context:\n")
				headText = strings.ReplaceAll(headText, "hook additional context: ", "hook additional context:\n")
			}
			mainLines, headLines := strings.Split(mainText, "\n"), strings.Split(headText, "\n")
			if text.unordered {
				slices.Sort(mainLines)
				slices.Sort(headLines)
			}
			for _, h := range lineDiff(mainLines, headLines) {
				verdict := "in no part file's change from main's"
				if names, ok := h.partsOf(text.diffs); ok {
					verdict, fromParts = "from "+strings.Join(names, ", "), fromParts+1
				} else if route, ok := h.controllerRoute(); ok && text.name == "tools" {
					verdict, routes = "a-controller's route: "+route, routes+1
				} else {
					others++
				}
				fmt.Fprintf(&report, "@@ %s: main's line %d, this checkout's line %d: %s\n", text.name, h.mainAt+1, h.headAt+1, verdict)
				for _, line := range h.main {
					fmt.Fprintf(&report, "-%s\n", line)
				}
				for _, line := range h.head {
					fmt.Fprintf(&report, "+%s\n", line)
				}
			}
		}
		file := filepath.Join(main.dir, w.slug+".diff")
		if err := os.WriteFile(file, []byte(report.String()), 0o644); err != nil {
			r.t.Fatal(err)
		}
		w.result.Main = map[string]any{"fromPartFiles": fromParts, "controllerRoutes": routes, "otherDifferences": others, "diff": file, "mainRequest": b.file}
		if others > 0 {
			c.failFor(w, "the %s's launch inputs differ from main's in %d runs of lines that are neither a part file's change from main's nor a route a-controller requires (%s):\n%s", w.slug, others, file, report.String())
			continue
		}
		c.note("the %s's launch inputs are main's but %d runs of lines from a part file's change from main's and %d of a-controller's routes (%s)", w.slug, fromParts, routes, file)
		if fromParts+routes > 0 {
			c.note("%s", strings.TrimRight(report.String(), "\n"))
		}
	}
}

// mainPaths is each part of a legacy composition as main's tree holds it: the legacy catalog's
// snapshot keeps main's prompts directory below prompts/legacy/, so a part's path below it is its
// path below main's packages/daemon/internal/prompts.
func (r *roleProfileRun) mainPaths(paths []string) ([]string, error) {
	below := string(filepath.Separator) + filepath.Join("prompts", "legacy") + string(filepath.Separator)
	mainPaths := make([]string, 0, len(paths))
	for _, path := range paths {
		_, rel, ok := strings.Cut(path, below)
		if !ok {
			return nil, fmt.Errorf("%s is no part of the legacy catalog's snapshot", path)
		}
		mainPath := filepath.Join(r.mainTree, "packages", "daemon", "internal", "prompts", rel)
		if _, err := os.Stat(mainPath); err != nil {
			return nil, fmt.Errorf("main's tree holds no %s, of which %s is the copy: %w", mainPath, path, err)
		}
		mainPaths = append(mainPaths, mainPath)
	}
	return mainPaths, nil
}

// partDiffs is, for each part of a legacy composition, the lines in which this checkout's copy
// (paths, the legacy catalog's snapshot) differs from main's file (mainPaths, in the same order):
// a line diff of the two, each normalized as the prompts are, gives the lines it removes from
// main's file and those it adds to this checkout's. Each part is named by its path in main's tree.
func (r *roleProfileRun) partDiffs(paths, mainPaths []string, normal func(string) string) ([]roleProfilePartDiff, error) {
	diffs := make([]roleProfilePartDiff, 0, len(paths))
	for i, path := range paths {
		head, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		main, err := os.ReadFile(mainPaths[i])
		if err != nil {
			return nil, err
		}
		name, err := filepath.Rel(r.mainTree, mainPaths[i])
		if err != nil {
			return nil, err
		}
		diff := roleProfilePartDiff{name: name, removed: map[string]bool{}, added: map[string]bool{}}
		for _, h := range lineDiff(strings.Split(normal(string(main)), "\n"), strings.Split(normal(string(head)), "\n")) {
			for _, line := range h.main {
				diff.removed[line] = true
			}
			for _, line := range h.head {
				diff.added[line] = true
			}
		}
		diffs = append(diffs, diff)
	}
	return diffs, nil
}

// normalizer makes the names that are one run's own the same in both legs' texts: main's
// directories and project are spelled as head's, also as Claude Code spells a directory in the
// name of its project directory (every character but a letter or a digit a dash), and each id and
// time is a placeholder.
func (r *roleProfileRun) normalizer(head, main *roleProfileLeg) func(string) string {
	slug := func(path string) string { return roleProfileSlugRune.ReplaceAllString(path, "-") }
	replacer := strings.NewReplacer(
		r.mainClaudePlugins, r.claudePlugins,
		main.stateDir, head.stateDir,
		slug(main.stateDir), slug(head.stateDir),
		r.mainWork, r.work,
		main.project, head.project,
		strings.ToLower(main.project), strings.ToLower(head.project),
	)
	return func(text string) string {
		text = replacer.Replace(text)
		text = roleProfileUUID.ReplaceAllString(text, "<uuid>")
		return roleProfileTime.ReplaceAllString(text, "<time>")
	}
}

// toolLines is each tool a request offers, in its order: its name, its description and its input
// schema, indented one key to a line.
func toolLines(m roleProfileMessages) string {
	var lines strings.Builder
	for _, tool := range m.tools() {
		var schema bytes.Buffer
		if json.Indent(&schema, tool.InputSchema, "", "  ") != nil {
			schema.Reset()
			schema.Write(tool.InputSchema)
		}
		fmt.Fprintf(&lines, "tool %s\n%s\n%s\n", tool.Name, tool.Description, schema.String())
	}
	return lines.String()
}

// firstMessage is the text of a request's first message: a string content whole, or its text
// blocks one after another.
func firstMessage(m roleProfileMessages) string {
	if len(m.Messages) == 0 {
		return ""
	}
	var message struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(m.Messages[0], &message) != nil {
		return string(m.Messages[0])
	}
	var text string
	if json.Unmarshal(message.Content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(message.Content, &blocks) != nil {
		return string(message.Content)
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// roleProfileHunk is one run of lines that differ: main's lines and this checkout's, and where
// each run starts in its text (0-based).
type roleProfileHunk struct {
	mainAt, headAt int
	main, head     []string
}

// roleProfilePartDiff is the lines in which this checkout's copy of a part of a legacy composition
// differs from main's file of it: those a line diff of the two removes from main's file and those
// it adds to this checkout's. name is the part's path in main's tree.
type roleProfilePartDiff struct {
	name           string
	removed, added map[string]bool
}

// changes is whether the part's diff removes each of main and adds each of head.
func (d roleProfilePartDiff) changes(main, head []string) bool {
	return !slices.ContainsFunc(main, func(line string) bool { return !d.removed[line] }) &&
		!slices.ContainsFunc(head, func(line string) bool { return !d.added[line] })
}

// roleProfileControllerRoutes is each change a-controller requires of a text that both settings
// read (dispatch://INFRA-7972/spec, a-repo-roles; a-controller names `escalate` as the architect's
// route to its project's controller), by name: the legion tool's escalate operation. A run of
// differing lines of the tools passes as one only where it is exactly that change, either the line
// the head adds whole or the text the head inserts into one of main's lines.
var roleProfileControllerRoutes = []struct {
	name   string
	line   string
	insert string
}{
	{name: "the legion tool's escalate operation in its op enum", line: `"escalate",`},
	{name: "the legion tool's description of escalate", insert: "escalate (reason) asks the controller of your project for what only the controller does: an action on an agent, " +
		"or a move of a tree to the backlog. reason names the agent or the tree, the action and the evidence. The daemon " +
		"queues it for the controller as an architect-escalation notice on your own issue, which the controller is sent " +
		"as the daemon's other notices are, and changes nothing itself. A call the tool sends again after a daemon " +
		"restart queues one notice. "},
	{name: "the legion tool's reason field naming escalate's evidence", insert: "escalate's evidence, "},
}

// controllerRoute is the name of the route of roleProfileControllerRoutes the run is exactly.
func (h roleProfileHunk) controllerRoute() (string, bool) {
	for _, route := range roleProfileControllerRoutes {
		switch {
		case route.line != "" && len(h.main) == 0 && len(h.head) == 1 && strings.TrimSpace(h.head[0]) == route.line:
			return route.name, true
		case route.insert != "" && len(h.main) == 1 && len(h.head) == 1 &&
			strings.Contains(h.head[0], route.insert) && strings.Replace(h.head[0], route.insert, "", 1) == h.main[0]:
			return route.name, true
		}
	}
	return "", false
}

// partsOf is the names of the parts of diffs a run comes from: the first part whose diff removes
// each of the run's main lines and adds each of its head lines, where one does, else for each line
// the first part whose diff removes it (a main line) or adds it (a head line). It is false where a
// line of the run is in no part's diff.
func (h roleProfileHunk) partsOf(diffs []roleProfilePartDiff) ([]string, bool) {
	var names []string
	from := func(main, head []string) bool {
		i := slices.IndexFunc(diffs, func(d roleProfilePartDiff) bool { return d.changes(main, head) })
		if i >= 0 && !slices.Contains(names, diffs[i].name) {
			names = append(names, diffs[i].name)
		}
		return i >= 0
	}
	if from(h.main, h.head) {
		return names, true
	}
	for _, line := range h.main {
		if !from([]string{line}, nil) {
			return nil, false
		}
	}
	for _, line := range h.head {
		if !from(nil, []string{line}) {
			return nil, false
		}
	}
	return names, true
}

// roleProfileDiffCells bounds the table lineDiff builds: past it, the lines between the common
// opening and ending are one run.
const roleProfileDiffCells = 40_000_000

// lineDiff is every run of lines where a (main's) and b (this checkout's) differ, along a longest
// common subsequence of their lines.
func lineDiff(a, b []string) []roleProfileHunk {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA, endB = endA-1, endB-1
	}
	x, y := a[start:endA], b[start:endB]
	if len(x) == 0 && len(y) == 0 {
		return nil
	}
	if len(x)*len(y) > roleProfileDiffCells {
		return []roleProfileHunk{{mainAt: start, headAt: start, main: x, head: y}}
	}
	// common[i][j] is the length of a longest common subsequence of x[i:] and y[j:].
	common := make([][]int32, len(x)+1)
	for i := range common {
		common[i] = make([]int32, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var hunks []roleProfileHunk
	var open *roleProfileHunk
	at := func(i, j int) *roleProfileHunk {
		if open == nil {
			open = &roleProfileHunk{mainAt: start + i, headAt: start + j}
		}
		return open
	}
	for i, j := 0, 0; i < len(x) || j < len(y); {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			if open != nil {
				hunks, open = append(hunks, *open), nil
			}
			i, j = i+1, j+1
		case j < len(y) && (i == len(x) || common[i][j+1] >= common[i+1][j]):
			h := at(i, j)
			h.head = append(h.head, y[j])
			j++
		default:
			h := at(i, j)
			h.main = append(h.main, x[i])
			i++
		}
	}
	if open != nil {
		hunks = append(hunks, *open)
	}
	return hunks
}

// latestSessionText is the text of a request's user messages from the last one its harness's
// session start wrote (a Claude Code `SessionStart` system reminder) onward: where Claude Code lists
// the skills and agent types that session offers. A resumed session's request also carries its
// earlier starts, whose lists are not this launch's. With no such message it is every user
// message's text.
func latestSessionText(m roleProfileMessages) string {
	texts := make([]string, len(m.Messages))
	from := 0
	for i, raw := range m.Messages {
		var message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil || message.Role != "user" {
			continue
		}
		texts[i] = firstMessage(roleProfileMessages{Messages: []json.RawMessage{raw}})
		if strings.Contains(texts[i], "SessionStart") {
			from = i
		}
	}
	return strings.Join(texts[from:], "\n")
}
