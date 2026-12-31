package acpview

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	contextLines  = 3
	comparedLines = 2_000
	hunkBytes     = 64
)

var shownKinds = map[string]string{
	"read": "read", "edit": "edit", "delete": "edit", "move": "edit", "search": "search", "execute": "execute", "fetch": "fetch",
	"think": "other", "switch_mode": "other", "other": "other",
}

var kindsByName = map[string]string{"Agent": "subagent", "Task": "subagent", "task": "subagent", "todo": "plan"}

type toolInput struct {
	Command  string `json:"command"`
	Cwd      string `json:"cwd"`
	FilePath string `json:"file_path"`
	Path     string `json:"path"`
	Pattern  string `json:"pattern"`
	Query    string `json:"query"`
	URL      string `json:"url"`
	Limit    int64  `json:"limit"`
}

type toolPlace struct {
	Path string `json:"path"`
	Line int64  `json:"line"`
}

type callView struct {
	Kind    string `json:"kind"`
	Command string `json:"command,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
	Path    string `json:"path,omitempty"`
	Line    int64  `json:"line,omitempty"`
	Limit   int64  `json:"limit,omitempty"`
	Query   string `json:"query,omitempty"`
	URL     string `json:"url,omitempty"`
}

type resultView struct {
	Kind           string       `json:"kind"`
	ExitCode       *int         `json:"exitCode,omitempty"`
	Diff           *diff        `json:"diff,omitempty"`
	Plan           *plan        `json:"plan,omitempty"`
	Changes        []planChange `json:"changes,omitempty"`
	ChangesOmitted int          `json:"changesOmitted,omitempty"`

	Children []startedChild `json:"children,omitempty"`
	Omitted  int            `json:"omitted,omitempty"`
}

type diff struct {
	Files   []diffFile `json:"files"`
	Omitted int        `json:"omitted,omitempty"`
}

type diffFile struct {
	Path  string     `json:"path"`
	Hunks []diffHunk `json:"hunks"`
}

type diffHunk struct {
	OldStart int64      `json:"oldStart"`
	NewStart int64      `json:"newStart"`
	Lines    []diffLine `json:"lines"`
}

type diffLine struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type plan struct {
	Entries []planEntry `json:"entries"`
	Omitted int         `json:"omitted,omitempty"`
}

type planChange struct {
	Content string `json:"content"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
}

func shownLine(text string) string { return capText(text, contracts.AgentStreamToolLineChars) }

func (v callView) size() int {
	return len(v.Command) + len(v.Cwd) + len(v.Path) + len(v.Query) + len(v.URL)
}

func (d *diff) size() int {
	size := 0
	if d != nil {
		for _, file := range d.Files {
			for _, hunk := range file.Hunks {
				for _, l := range hunk.Lines {
					size += len(l.Text)
				}
			}
		}
	}
	return size
}

func (c *call) learnView(u update) {
	blocks := readBlocks(u.Content)
	has := func(kind string) bool {
		return slices.ContainsFunc(blocks, func(b block) bool { return b.Type == kind })
	}
	switch {
	case has("session"):
		c.kind = "subagent"
	case kindsByName[c.name] != "":
		c.kind = kindsByName[c.name]
	default:
		c.kind = cmp.Or(shownKinds[u.ToolKind], c.kind, "other")
	}
	if len(u.RawInput) > 0 && string(u.RawInput) != "null" {
		c.input = toolInput{}
		_ = json.Unmarshal(u.RawInput, &c.input)
	}
	if len(u.Locations) > 0 {
		c.where = u.Locations[0]
	}
	c.input.Cwd = cmp.Or(u.Meta.Terminal.Cwd, c.input.Cwd)
	if c.terminal = c.terminal || has("terminal"); c.terminal && c.input.Command != "" {
		c.command = cmp.Or(u.Title, c.command)
	}
	if code := u.exitCode(); code != nil {
		c.exitCode = code
	}
	if changed := diffOf(blocks, u.Locations); changed != nil {
		c.diff = changed
	}
	in := c.input
	view := callView{Kind: c.kind}
	path := shownLine(cmp.Or(c.where.Path, in.FilePath, in.Path))
	switch c.kind {
	case "execute":
		view.Command, view.Cwd = shownLine(cmp.Or(c.command, in.Command)), shownLine(in.Cwd)
	case "read":
		view.Path, view.Line, view.Limit = path, max(c.where.Line, 0), max(in.Limit, 0)
		if view.Line == 1 && view.Limit == 0 {
			view.Line = 0
		}
	case "edit":
		if path == "" && c.diff != nil {
			path = c.diff.Files[0].Path
		}
		view.Path = path
	case "search":
		if view.Query = shownLine(cmp.Or(in.Pattern, in.Query)); view.Query != "" {
			view.Path = shownLine(in.Path)
		}
	case "fetch":
		view.URL, view.Query = shownLine(in.URL), shownLine(in.Query)
	}
	c.view = view
}

func (u update) exitCode() *int {
	if u.Meta.Exit != nil && u.Meta.Exit.Code != nil {
		return u.Meta.Exit.Code
	}
	var output struct {
		Code *int `json:"exit_code"`
	}
	if bytes.Contains(u.RawOutput, []byte(`"exit_code"`)) {
		_ = json.Unmarshal(u.RawOutput, &output)
	}
	return output.Code
}

func (c *call) shownView() *callView {
	if c.view == (callView{Kind: c.kind}) {
		return nil
	}
	return &c.view
}

func (f *fold) resultView(c *call) *resultView {
	switch {
	case c.kind == "subagent":
		return f.startedBy(c)
	case c.kind == "execute" && c.exitCode != nil:
		return &resultView{Kind: c.kind, ExitCode: c.exitCode}
	case c.kind == "edit" && c.diff != nil:
		return &resultView{Kind: c.kind, Diff: c.diff}
	case c.kind == "plan":
		return c.plan
	}
	return nil
}

func diffOf(blocks []block, places []toolPlace) *diff {
	room := diffRoom{lines: contracts.AgentStreamToolDiffLines, chars: contracts.AgentStreamToolDiffChars, bytes: contracts.AgentStreamToolViewBytes - 4*hunkBytes}
	var d diff
	shift := map[string]int64{}
	number := 0
	for _, b := range blocks {
		if b.Type != "diff" || b.Path == "" {
			continue
		}
		start := int64(0)
		if b.OldText == nil || b.Meta.Kind == "delete" {
			start = 1
		} else if number < len(places) && places[number].Path == b.Path {
			start = places[number].Line
		}
		number++
		for _, hunk := range hunksOf(b, start) {
			if start != 0 {
				hunk.OldStart = max(hunk.OldStart-shift[b.Path], 0)
			}
			d.add(shownLine(b.Path), hunk, &room)
		}
		shift[b.Path] += int64(len(textLines(b.NewText)) - len(textLines(b.oldText())))
	}
	if len(d.Files) == 0 {
		return nil
	}
	return &d
}

type diffRoom struct{ lines, chars, bytes int }

func (d *diff) add(path string, hunk diffHunk, room *diffRoom) {
	last := len(d.Files) - 1
	begins := last < 0 || d.Files[last].Path != path
	if room.bytes -= hunkBytes; begins {
		room.bytes -= len(encode(path)) + hunkBytes
	}
	lines := hunk.Lines
	hunk.Lines = nil
	for i, l := range lines {
		l.Text = shownLine(l.Text)
		room.lines--
		room.chars -= len(utf16.Encode([]rune(l.Text)))
		room.bytes -= len(encode(l)) + 1
		if room.lines < 0 || room.chars < 0 || room.bytes < 0 {
			d.Omitted += len(lines) - i
			break
		}
		hunk.Lines = append(hunk.Lines, l)
	}
	switch {
	case hunk.Lines == nil:
	case begins:
		d.Files = append(d.Files, diffFile{Path: path, Hunks: []diffHunk{hunk}})
	default:
		d.Files[last].Hunks = append(d.Files[last].Hunks, hunk)
	}
}

func (b block) oldText() string {
	if b.OldText == nil {
		return ""
	}
	return *b.OldText
}

func textLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func hunksOf(b block, start int64) []diffHunk {
	before, after := textLines(b.oldText()), textLines(b.NewText)
	var groups [][]difflib.OpCode
	if len(before) > comparedLines || len(after) > comparedLines {
		groups = [][]difflib.OpCode{{{Tag: 'r', I2: len(before), J2: len(after)}}}
	} else {
		groups = difflib.NewMatcher(before, after).GetGroupedOpCodes(contextLines)
	}
	var hunks []diffHunk
	for _, group := range groups {
		var hunk diffHunk
		if start != 0 {
			hunk.OldStart, hunk.NewStart = start+int64(group[0].I1), start+int64(group[0].J1)
			if b.OldText == nil {
				hunk.OldStart = 0
			}
		}
		add := func(kind string, lines []string) {
			for _, text := range lines {
				hunk.Lines = append(hunk.Lines, diffLine{kind, text})
			}
		}
		for _, op := range group {
			if op.Tag == 'e' {
				add("context", before[op.I1:op.I2])
				continue
			}
			add("removed", before[op.I1:op.I2])
			add("added", after[op.J1:op.J2])
		}
		if len(hunk.Lines) > 0 {
			hunks = append(hunks, hunk)
		}
	}
	return hunks
}

func planUpdate(before, after []planEntry) *resultView {
	view := &resultView{Kind: "plan", Plan: &plan{Entries: []planEntry{}, Omitted: len(after)}}
	room := contracts.AgentStreamToolViewBytes - hunkBytes
	statuses := map[string]string{}
	for _, entry := range before {
		statuses[entry.Content] = entry.Status
	}
	kept := map[string]bool{}
	for _, entry := range after {
		kept[entry.Content] = true
	}
	renamed := map[string]bool{}
	add := func(change planChange) {
		if change.From == change.To {
			return
		}
		change.Content = capText(change.Content, contracts.AgentStreamWorkTextChars)
		if room -= len(encode(change)) + 1; room < 0 || len(view.Changes) == contracts.AgentStreamPlanEntries {
			view.ChangesOmitted++
			return
		}
		view.Changes = append(view.Changes, change)
	}
	for i, entry := range after {
		from, known := statuses[entry.Content]
		if !known && len(before) == len(after) && !kept[before[i].Content] {
			from, renamed[before[i].Content] = before[i].Status, true
		}
		add(planChange{Content: entry.Content, From: from, To: entry.Status})
	}
	for _, entry := range before {
		if !kept[entry.Content] && !renamed[entry.Content] {
			add(planChange{Content: entry.Content, From: entry.Status})
		}
	}
	return view
}

func shownPlan(entries []planEntry) *plan {
	shown := &plan{Entries: []planEntry{}}
	for _, entry := range entries {
		if len(shown.Entries) == contracts.AgentStreamPlanEntries {
			shown.Omitted++
			continue
		}
		entry.Content = capText(entry.Content, contracts.AgentStreamWorkTextChars)
		shown.Entries = append(shown.Entries, entry)
	}
	return shown
}
