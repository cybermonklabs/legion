package acpview

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	rowBytes      = 64 << 10
	rowFrameBytes = contracts.AgentStreamHistoryBytes / 2
	partBytes     = 64
	rowsInAReply  = 50
	stoppedOutput = "Stopped before it ended."
	eventPrefix   = "e:"
	reasoningPart = "reasoning"
	textPart      = "text"
	notShown      = "… (the start of this output is not shown)\n"
	forgottenText = contracts.AgentStreamHistoryBytes

	claudeInterrupted = "[Request interrupted by user"
)

var failures = map[string]string{
	"_failed":           "The agent's model gave an error.",
	"_interrupted":      "The agent's program ended during this turn.",
	"refusal":           "The model refused to answer.",
	"model_refused":     "The model refused to answer.",
	"context_overflow":  "The conversation is too long for the model.",
	"max_tokens":        "The reply reached the longest length that the model allows.",
	"max_turn_requests": "The turn reached the most steps that the agent may take.",
}

type fold struct {
	log     logID
	session string
	from    int64
	whole   bool

	last      int64
	stale     bool
	came      int64
	at        int64
	rows      []*row
	open      *row
	writing   *row
	replies   map[string]*row
	events    map[string]*row
	sent      map[string]*row
	calls     map[string]*call
	done      []*call
	callEnded bool
	began     int64
	turnEnds  []int64
	before    int64
	keptFrom  int64
	rest      int
	turnID    string
	silent    bool
	model     string
	planned   []planEntry
	todo      *call

	placed int

	state map[string]stateFrame
	kids  []*subagent
	names map[string]string
	jobs  map[string]job
}

type logID struct {
	name      string
	root      string
	start     int64
	takenBack int64
}

func (l logID) nameFor(session string) string {
	if l.takenBack == 0 || session != "" && session != l.root {
		return l.name
	}
	return fmt.Sprintf("%s~%d", l.name, l.takenBack)
}

func (log logID) loaded(came int64) bool { return came < log.start }

type row struct {
	id         string
	first      int64
	shown      int64
	at         int64
	parts      []*part
	pictures   []picture
	streaming  bool
	size       int
	before     int
	user       bool
	event      string
	said       string
	sent       sending
	deliveryID string
	author     *shownAuthor
	state      *sendState
	model      string
	takeBack   string
	jobs       []shownJob
}

type part struct {
	kind    string
	message string
	text    capped
	call    *call
}

type picture struct {
	mimeType string
	bytes    int
	line     int64
	index    int
}

type call struct {
	id       string
	name     string
	title    string
	args     string
	row      *row
	first    int64
	streamed capped
	output   string
	pictures []picture
	ended    int64
	shown    int64
	said     int64
	at       int64
	failed   bool
	cut      bool
	loaded   bool

	kind      string
	command   string
	terminal  bool
	input     toolInput
	where     toolPlace
	view      callView
	exitCode  *int
	diff      *diff
	plan      *resultView
	startedAt int64
	endedAt   int64
	stopped   bool
	unnamed   bool
}

type stateFrame struct {
	shown int64
	frame any
}

type subagent struct {
	id        string
	title     string
	agent     string
	state     string
	activity  string
	call      string
	tools     *int64
	reported  bool
	startedAt int64
	endedAt   int64
	own       bool
}

func newFold(log logID, session string, from int64, whole bool) *fold {
	f := &fold{
		log: log, session: session, from: from, whole: whole, began: from, came: log.start,
		replies: map[string]*row{}, events: map[string]*row{}, sent: map[string]*row{}, calls: map[string]*call{}, state: map[string]stateFrame{}, names: map[string]string{},
	}
	f.turn(0, "")
	f.state["plan"] = stateFrame{0, planFrame{f.head("plan", 0), *shownPlan(nil)}}
	f.subagents(0)
	f.state["context"] = stateFrame{0, f.head("context-cleared", 0)}
	return f
}

func (f *fold) add(l line) {
	f.last = max(f.last, l.number)
	l.at = cmp.Or(l.at, f.at, f.log.start)
	f.at = l.at
	before := f.came
	f.came = l.came
	if l.session != f.session {
		f.childLine(l)
		return
	}
	u := l.update
	switch u.Kind {
	case "user_message_chunk":
		f.userMessage(l, f.log.loaded(min(l.came, before)))
	case "agent_message_chunk":
		f.replyChunk(l, textPart)
	case "agent_thought_chunk":
		f.replyChunk(l, reasoningPart)
	case "tool_call", "tool_call_update":
		f.toolCall(l, u.Kind == "tool_call")
	case "session_message":
		f.sessionMessage(l)
	case "compaction_update", "compaction_summary_chunk":
		f.compaction(l)
	case "notice":
		heading := map[string]string{"warning": "Warning:", "error": "Error:"}[u.Severity]
		f.event(l, "", "notice", cmp.Or(heading, "Notice:"), strings.TrimSpace(u.Title+"\n"+u.Description))
	case "_message_state":
		f.messageState(l)
	case legionacp.UpdateShellStarted, legionacp.UpdateShellEnded:
		f.shell(l)
	case legionacp.UpdateTurnStarted:
		f.closeReply(l)
		f.turn(l.number, u.Turn)
	case legionacp.UpdateTurnComplete, legionacp.UpdateSessionEnded:
		f.endTurn(l, u.stops())
	case legionacp.UpdateSessionRewound:
		f.endTurn(l, true)
		f.stale = f.stale || l.number > f.log.takenBack
	case legionacp.UpdateCursor:
		if r := f.sent[u.Meta.DeliveryID]; r != nil && r.author != nil && r.author.Kind == "user" && u.Capabilities != nil && u.Capabilities.Rewind != nil && len(u.Cursor) <= contracts.AgentStreamHistoryCursorBytes {
			r.takeBack = u.Cursor
			r.touch(l)
		}
	case "plan", "plan_update":
		if entries, ok := u.plan(); ok {
			f.planChange(l, entries)
		}
		f.setState(l)
	default:
		f.setState(l)
	}
}

func (f *fold) setState(l line) {
	if l.session != f.session {
		return
	}
	u := l.update
	switch u.Kind {
	case "plan", "plan_update":
		if entries, ok := u.plan(); ok {
			f.state["plan"] = stateFrame{l.number, planFrame{f.head("plan", l.number), *shownPlan(entries)}}
		}
	case "_program_state":
		var state string
		_ = json.Unmarshal(u.State, &state)
		f.silent = state == "silent"
		f.turn(l.number, f.turnID)
	case "usage_update":
		f.learnModel(u.Meta.Model)
		if u.Size > 0 {
			f.state["context"] = stateFrame{l.number, contextFrame{f.head("context", l.number), u.Used, u.Size}}
		}
	case "config_option_update":
		f.settings(l)
	case "available_commands_update":
		f.commands(l)
	case "subagent_update":
		f.subagentUpdate(l)
	}
}

func (f *fold) newRow(l line, prefix string) *row {
	f.todo = nil
	r := &row{id: prefix + strconv.FormatInt(l.number, 10), first: l.number, shown: l.number, at: l.at}
	f.placed++
	r.before = f.placed
	if f.before == 0 || r.first < f.before {
		f.rows = append(f.rows, r)
	}
	return r
}

func (r *row) touch(l line) { r.shown = l.number }

func (r *row) add(kind, message, text string) {
	if r.user && r.size >= rowBytes {
		r.parts[len(r.parts)-1].text.over = true
		return
	}
	r.size += len(text)
	if last := len(r.parts) - 1; last >= 0 && !r.user && r.parts[last].kind == kind && r.parts[last].message == message {
		r.parts[last].text.add(text, contracts.AgentStreamPartChars)
		return
	}
	r.size += partBytes
	p := &part{kind: kind, message: message}
	p.text.add(text, contracts.AgentStreamPartChars)
	r.parts = append(r.parts, p)
}

func (r *row) addContent(l line, kind string) {
	for index, b := range readBlocks(l.update.Content) {
		if shown, ok := pictureOf(b, l.number, index); ok {
			r.pictures = append(r.pictures, shown)
		} else if words := b.words(); words != "" {
			r.add(kind, l.update.MessageID, words)
		}
	}
}

func pictureOf(b block, number int64, index int) (picture, bool) {
	data, mimeType, ok := b.picture()
	if !ok {
		return picture{}, false
	}
	size := len(data)/4*3 - (len(data) - len(strings.TrimRight(data, "=")))
	return picture{mimeType: mimeType, bytes: size, line: number, index: index}, true
}

func (f *fold) closeReply(l line) {
	if f.open != nil {
		f.open.streaming = false
		f.open.shown = l.number
	}
	f.open, f.writing = nil, nil
}

func (f *fold) userMessage(l line, saved bool) {
	u := l.update
	unnamed := u.Meta.DeliveryID+u.Meta.ActingFor == ""
	if unnamed && strings.HasPrefix(wordsOf(readBlocks(u.Content)), claudeInterrupted) {
		return
	}
	r := f.writing
	if r == nil || u.MessageID == "" || r.sent != u.sending() {
		if saved {
			f.endPart(l.number - 1)
		}
		if unnamed {
			text := wordsOf(readBlocks(u.Content))
			if jobs := endedJobs(text); jobs != nil {
				r = f.jobsEnded(l, text, jobs)
				r.sent, f.writing = u.sending(), r
				return
			}
		}
		id := u.Meta.DeliveryID
		if u.Meta.ActingFor != "" {
			id = cmp.Or(id, u.MessageID)
		}
		r = f.sentRow(l, id)
		r.sent = u.sending()
		f.writing = r
	}
	r.touch(l)
	r.addContent(l, textPart)
}

func (f *fold) sentRow(l line, id string) *row {
	f.closeReply(l)
	r := f.newRow(l, "u:")
	r.user = true
	r.deliveryID, _, _ = strings.Cut(id, "@")
	if f.session == f.log.root {
		r.author = authorOf(l.update.Meta.ActingFor)
	}
	if id != "" {
		f.sent[id] = r
	}
	return r
}

func authorOf(writer string) *shownAuthor {
	kind, id, _ := strings.Cut(writer, ":")
	switch {
	case writer == legionacp.ActorLegion:
		return &shownAuthor{"system", "Legion"}
	case kind == "person" && id != "":
		return &shownAuthor{"user", id}
	case kind == "agent" && id != "":
		return &shownAuthor{"session", id}
	}
	return &shownAuthor{"system", "Unknown writer"}
}

func (f *fold) messageState(l line) {
	u := l.update
	var name string
	if json.Unmarshal(u.State, &name) != nil {
		return
	}
	r := f.sent[u.MessageID]
	if r == nil && name == "refused" {
		r = f.sentRow(l, u.MessageID)
		r.id = "u:" + u.MessageID
		r.add(textPart, "", cmp.Or(wordsOf(u.Prompt), "(no text)"))
	}
	if r == nil {
		return
	}
	r.state = nil
	if name != "saved" {
		reason := map[string]string{"plan_mode": "This agent has no plan mode.", "program_died": "The agent's program ended three times while it had this message. The conversation does not have it."}[u.Reason]
		r.state = &sendState{l.at, name, capText(cmp.Or(reason, u.Reason), contracts.AgentStreamStopReasonChars)}
	}
	r.touch(l)
}

func (f *fold) dropSent(id string) {
	sent := f.sent[id]
	delete(f.sent, id)
	f.rows = slices.DeleteFunc(f.rows, func(r *row) bool { return r == sent })
}

func (f *fold) shell(l line) {
	u := l.update
	f.dropSent(u.MessageID)
	text := "!" + u.Command
	if u.Kind == legionacp.UpdateShellEnded {
		text = u.Report(text)
	}
	r := f.sentRow(l, u.MessageID)
	r.id = "u:" + u.MessageID
	r.add(textPart, "", text)
}

func (f *fold) event(l line, key, kind, heading, body string) *row {
	if body == "" {
		return nil
	}
	r := f.events[key]
	if r == nil {
		f.closeReply(l)
		r = f.newRow(l, eventPrefix)
		r.user, r.event = true, kind
		if key != "" {
			f.events[key] = r
		}
	}
	r.touch(l)
	r.parts, r.size = nil, 0
	r.add(textPart, "", heading)
	r.add(textPart, "", body)
	return r
}

var compactionSaid = map[string]string{
	"in_progress": "The earlier conversation is being shortened.",
	"completed":   "The earlier conversation was shortened.",
	"failed":      "The earlier conversation could not be shortened.",
	"cancelled":   "The earlier conversation was not shortened.",
}

func (f *fold) compaction(l line) {
	u := l.update
	key := "compaction:" + u.CompactionID
	known, body, said := f.events[key], wordsOf(u.Summary), ""
	switch {
	case u.Kind == "compaction_summary_chunk":
		body = wordsOf(readBlocks(u.Content))
		if known == nil {
			break
		}
		switch known.said {
		case "failed", "cancelled":
			return
		case "":
			known.parts[1].text.add(body, contracts.AgentStreamPartChars)
			known.size += len(body)
			known.touch(l)
			return
		}
	case u.Status == "failed" || u.Status == "cancelled",
		body == "" && (u.Status == "in_progress" || known == nil || known.said == "in_progress"):
		said = u.Status
		body = compactionSaid[said]
	}
	if r := f.event(l, key, "compaction", "Compaction:", body); r != nil {
		r.said = said
	}
}

func (f *fold) sessionMessage(l line) {
	u := l.update
	heading, other := "Message from ", u.Sender
	if u.Sender == f.session {
		heading, other = "Message to ", u.Recipient
	}
	name := cmp.Or(f.names[other], "a subagent")
	if other == f.log.root {
		name = "the main agent"
	} else if kid := f.kid(other); kid != nil && kid.title != "" {
		name = kid.title
	}
	f.event(l, "message:"+u.MessageID, "", heading+name+":", wordsOf(readBlocks(u.Content)))
}

func (f *fold) replyChunk(l line, kind string) {
	message := l.update.MessageID
	r := f.open
	if known := f.replies[message]; known != nil && f.goesOn(known) {
		r = known
	} else if r == nil || r.hasCalls() || r.size >= rowBytes {
		r = f.startReply(l)
	}
	if message != "" {
		f.replies[message] = r
	}
	r.touch(l)
	r.addContent(l, kind)
}

func (f *fold) goesOn(r *row) bool {
	return r.size < rowBytes && f.placed-r.before < rowsInAReply
}

func (r *row) hasCalls() bool {
	return slices.ContainsFunc(r.parts, func(p *part) bool { return p.call != nil })
}

func (f *fold) startReply(l line) *row {
	f.closeReply(l)
	r := f.newRow(l, "a:")
	r.streaming, r.model = f.turnID != "", f.model
	f.open, f.callEnded = r, false
	return r
}

func (f *fold) learnModel(model string) {
	if model == "" {
		return
	}
	f.model = capText(model, contracts.AgentStreamModelChars)
	if f.open != nil && f.open.model == "" {
		f.open.model = f.model
	}
}

func (f *fold) toolCall(l line, begins bool) {
	u := l.update
	if u.Meta.TaskEnded != "" {
		f.event(l, "", "notice", taskEndHeading, u.Meta.TaskEnded)
		return
	}
	c := f.calls[u.ToolCallID]
	if c == nil {
		loaded := f.log.loaded(l.came)
		c = &call{id: u.ToolCallID, first: l.number, loaded: loaded, cut: !begins && !loaded}
		f.calls[u.ToolCallID] = c
	}
	c.shown, c.said = l.number, l.number
	if begins && c.row == nil {
		c.startedAt, f.todo = l.came, nil
		r := f.open
		if r == nil || f.callEnded || r.size >= rowBytes || l.at < r.at {
			r = f.startReply(l)
		}
		c.row = r
		r.parts = append(r.parts, &part{kind: "tool-call", call: c})
		r.size += partBytes + len(c.id) + contracts.AgentStreamToolTitleChars
		r.touch(l)
	}
	ends := u.ends()
	if c.describe(u) && c.row != nil {
		c.row.touch(l)
	}
	output := c.take(l, ends || c.ended != 0)
	f.jobSaid(l, c, output)
	f.taskProgress(l, output)
	if ends {
		c.failed = c.failed || u.Status == "failed" || u.Status == "" && u.Meta.Exit.Code != nil && *u.Meta.Exit.Code != 0
		f.end(c, l)
		f.callEnded = true
		if c.kind == "plan" {
			f.todo = c
		}
	}
}

func (u update) ends() bool {
	return u.Status == "completed" || u.Status == "failed" || u.Meta.Exit != nil
}

func (u update) endsTurn() bool {
	return u.Kind == legionacp.UpdateTurnComplete || u.Kind == legionacp.UpdateSessionEnded
}

func (u update) stops() bool {
	return u.endsTurn() && u.StopReason != "end_turn"
}

func (f *fold) end(c *call, l line) {
	if c.ended == 0 {
		c.ended, c.at = l.number, l.at
		f.placed++
	}
	c.shown, c.endedAt = l.number, l.came
	if c.loaded && c.first == l.number {
		c.endedAt = 0
	}
}

func (c *call) describe(u update) bool {
	before := *c
	name := cmp.Or(u.Name, u.Meta.Claude.ToolName)
	if name == "" && c.name == "" {
		c.unnamed = true
		name = u.ToolKind
		if name == "" || name == "other" {
			name = u.Title
		}
	}
	c.name = cmp.Or(name, c.name)
	c.title = cmp.Or(capText(strings.TrimSpace(u.Title), contracts.AgentStreamToolTitleChars), c.title)
	if len(u.RawInput) > 0 && string(u.RawInput) != "null" {
		c.args = capText(indented(u.RawInput), contracts.AgentStreamToolChars)
		if c.row != nil {
			c.row.size += len(c.args) - len(before.args)
		}
	}
	c.learnView(u)
	if c.row != nil {
		c.row.size += c.view.size() - before.view.size()
	}
	return c.name != before.name || c.title != before.title || c.args != before.args || c.view != before.view
}

func (c *call) take(l line, ended bool) toolOutput {
	u := l.update
	if u.Meta.Output != nil {
		c.streamed.add(u.Meta.Output.Data, contracts.AgentStreamToolChars)
	}
	if u.Meta.Whole != nil {
		c.streamed, c.output, c.cut = capped{}, "", false
		c.streamed.add(u.Meta.Whole.Data, contracts.AgentStreamToolChars)
	}
	output, words := readToolOutput(u, ended)
	if words != "" {
		c.output = capText(words, contracts.AgentStreamToolChars)
	}
	var pictures []picture
	for index, b := range readBlocks(u.Content) {
		if shown, ok := pictureOf(b, l.number, index); ok {
			pictures = append(pictures, shown)
		}
	}
	if pictures != nil {
		c.pictures = pictures
	}
	return output
}

func (c *call) result() string {
	switch {
	case c.cut && c.output == "":
		return notShown + c.streamed.String()
	case c.cut || c.streamed.units == 0:
		return c.output
	}
	return c.streamed.String()
}

func (f *fold) turn(number int64, turn string) {
	f.turnID = turn
	number = max(number, f.state["turn"].shown)
	f.state["turn"] = stateFrame{number, turnFrame{f.head("turn", number), turn != "", turn, true, f.silent}}
}

func (f *fold) endTurn(l line, stopped bool) {
	f.closeReply(l)
	f.turn(l.number, "")
	if reason, failed := failures[l.update.StopReason]; failed {
		f.event(l, "", "notice", "The reply failed:", reason)
	}
	for _, c := range f.calls {
		if stopped && c.ended == 0 && c.row != nil && c.first >= f.began {
			c.failed, c.stopped = true, true
			if c.streamed.units == 0 {
				c.output = stoppedOutput
			}
			f.end(c, l)
		}
	}
	f.endPart(l.number)
}

func (f *fold) endPart(end int64) {
	clear(f.replies)
	clear(f.events)
	f.began, f.planned, f.todo = end+1, nil, nil
	f.turnEnds = append(f.turnEnds, end)
	for id, c := range f.calls {
		if c.ended != 0 {
			delete(f.calls, id)
			f.done = append(f.done, c)
		}
	}
}

func (f *fold) planChange(l line, entries []planEntry) {
	before := f.planned
	if f.planned = entries; before != nil && slices.Equal(before, entries) {
		return
	}
	c := f.todo
	if c == nil {
		id := "plan:" + strconv.FormatInt(l.number, 10)
		done, list := 0, make([]string, len(entries))
		for i, entry := range entries {
			if list[i] = entry.Content + ": " + strings.ReplaceAll(entry.Status, "_", " "); entry.Status == "completed" {
				done++
			}
		}
		l.update = update{
			ToolCallID: id, Name: "todo", Title: fmt.Sprintf("To-do list: %d of %d done", done, len(entries)), Status: "completed",
			RawOutput: encode(strings.Join(list, "\n")),
		}
		f.toolCall(l, true)
		c = f.calls[id]
	}
	f.todo = nil
	if c.shown = l.number; before != nil {
		c.plan = planUpdate(before, entries)
	}
}

func (f *fold) settings(l line) {
	frame := settingsFrame{head: f.head("settings", l.number), Reported: true, Settable: true, Models: []string{}}
	for _, option := range l.update.ConfigOptions {
		current, _ := option.CurrentValue.(string)
		switch option.Category {
		case acp.SessionConfigOptionCategoryModel:
			frame.Model, frame.Models = current, values(option.Options)
			f.learnModel(current)
		case acp.SessionConfigOptionCategoryThoughtLevel:
			frame.Thinking = &thinking{Level: current, Levels: values(option.Options)}
		}
	}
	frame.label(l.update.ConfigOptions)
	f.state["settings"] = stateFrame{l.number, frame}
}

func values(choices []configChoice) []string {
	found := []string{}
	for _, choice := range choices {
		if choice.Options != nil {
			found = append(found, values(choice.Options)...)
		} else {
			found = append(found, choice.Value)
		}
	}
	return found
}

func (frame *settingsFrame) label(options []configOption) {
	for _, option := range options {
		words := defaultWords(option.Options)
		if words == "" {
			continue
		}
		switch option.Category {
		case "model":
			frame.ModelLabels = map[string]string{"default": words}
		case "thought_level":
			if frame.Thinking != nil {
				frame.Thinking.Labels = map[string]string{"default": words}
			}
		}
	}
}

func defaultWords(choices []configChoice) string {
	for _, choice := range choices {
		if choice.Options != nil {
			if words := defaultWords(choice.Options); words != "" {
				return words
			}
			continue
		}
		name, _, _ := strings.Cut(choice.Description, " · ")
		if name = strings.TrimSpace(name); choice.Value == "default" && name != "" && !strings.EqualFold(name, "default") {
			return capText("default ("+name+")", contracts.AgentStreamModelChars)
		}
	}
	return ""
}

func (f *fold) commands(l line) {
	frame := commandsFrame{head: f.head("commands", l.number), Commands: []command{}}
	for _, c := range l.update.AvailableCommands {
		if c.Name == "" || len(c.Name) > contracts.AgentStreamCommandNameChars || strings.ContainsAny(c.Name, " \t\r\n") ||
			len(frame.Commands) == contracts.AgentStreamCommands {
			continue
		}
		c.Source = "prompt"
		c.Description = capText(c.Description, contracts.AgentStreamCommandDescriptionChars)
		frame.Commands = append(frame.Commands, c)
	}
	f.state["commands"] = stateFrame{l.number, frame}
}

func (f *fold) kid(id string) *subagent {
	for _, kid := range f.kids {
		if kid.id == id {
			return kid
		}
	}
	return nil
}

func (f *fold) addKid(id string, at int64) *subagent {
	kid := f.kid(id)
	if kid == nil {
		kid = &subagent{id: id, state: "pending", startedAt: at}
		f.kids = append(f.kids, kid)
	}
	return kid
}

func (f *fold) subagentUpdate(l line) {
	u := l.update
	kid := f.addKid(u.SessionID, l.came)
	kid.own = true
	kid.name(u.Title, u.Description)
	kid.call, kid.tools = cmp.Or(u.Meta.Omp.ToolCallID, kid.call), cmp.Or(u.Meta.Omp.ToolCount, kid.tools)
	var state struct {
		State      string `json:"state"`
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(u.State, &state)
	switch state.State {
	case "":
	case "running":
		kid.reported = kid.reported && !kid.ended()
		kid.set("running", l.came)
	case "idle":
		kid.set(map[string]string{"end_turn": "completed", "cancelled": "incomplete"}[state.StopReason], l.came)
	default:
		kid.set("pending", l.came)
	}
	f.subagents(l.number)
}

func (s *subagent) name(title, agent string) {
	s.title = cmp.Or(capText(title, contracts.AgentStreamWorkTextChars), s.title)
	s.agent = cmp.Or(capText(agent, contracts.AgentStreamWorkTextChars), s.agent)
}

func (s *subagent) set(state string, at int64) {
	s.state = cmp.Or(state, "failed")
	s.endedAt = 0
	if s.ended() {
		s.endedAt, s.activity = at, ""
	}
}

func (s *subagent) progress(call string, task taskProgress) {
	if s.title == "" {
		s.title = capText(strings.Join(strings.Fields(task.Assignment), " "), contracts.AgentStreamWorkTextChars)
	}
	s.call, s.tools, s.reported = call, cmp.Or(task.ToolCount, s.tools), true
	if !s.ended() {
		s.activity = task.activity()
	}
}

func (s *subagent) ended() bool { return s.state != "pending" && s.state != "running" }

func (f *fold) childLine(l line) {
	if kid := f.kid(l.session); kid != nil && !kid.reported && l.update.Kind == "tool_call" {
		kid.activity = capText(l.update.Title, contracts.AgentStreamWorkTextChars)
		f.subagents(l.number)
	}
}

func (f *fold) taskProgress(l line, output toolOutput) {
	changed := false
	for i, task := range slices.Concat(output.Details.Progress, output.Details.Jobs) {
		kid := f.kid(task.ID)
		if task.ID == "" || kid == nil && task.Agent == "" {
			continue
		}
<<<<<<< HEAD
		kid = f.addKid(task.ID, l.at)
		if !kid.own {
			kid.name(task.Description, task.Agent)
			state := map[string]string{"pending": "pending", "queued": "pending", "running": "running", "completed": "completed", "failed": "failed"}[task.Status]
			if state = cmp.Or(state, "incomplete"); state != kid.state {
				kid.set(state, l.at)
			}
		}
		if i < len(output.Details.Progress) {
			kid.progress(l.update.ToolCallID, task)
=======
		kid = f.addKid(task.ID, l.came)
		kid.name(task.Description, task.Agent)
		state := map[string]string{"pending": "pending", "queued": "pending", "running": "running", "completed": "completed", "failed": "failed"}[task.Status]
		if state = cmp.Or(state, "incomplete"); state != kid.state {
			kid.set(state, l.came)
>>>>>>> 4365eba9d8ac
		}
		changed = true
	}
	if changed {
		f.subagents(l.number)
	}
}

func (f *fold) subagents(number int64) {
	more := len(f.kids) - contracts.AgentStreamSubagents
	kept := slices.DeleteFunc(slices.Clone(f.kids), func(kid *subagent) bool {
		if more <= 0 || !kid.ended() {
			return false
		}
		more--
		return true
	})
	kept = kept[max(0, more):]
	frame := subagentsFrame{head: f.head("subagents", max(number, f.log.takenBack)), Subagents: []subagentRow{}, Omitted: len(f.kids) - len(kept)}
	for _, kid := range kept {
		shown := subagentRow{
			ID: kid.id, Title: cmp.Or(kid.title, capText(kid.id, contracts.AgentStreamWorkTextChars)), State: kid.state,
			Agent: kid.agent, Activity: kid.activity, ToolCount: kid.tools,
			ToolCallID: capText(kid.call, contracts.AgentStreamWorkTextChars),
			StartedAt:  kid.startedAt, EndedAt: kid.endedAt,
		}
		if kid.own {
			shown.TranscriptCursor = place{log: f.log.name, picture: noPicture, session: kid.id}.cursor()
		}
		frame.Subagents = append(frame.Subagents, shown)
	}
	f.state["subagents"] = stateFrame{number, frame}
}

func (f *fold) left(records []record) int {
	if f.rest == 0 {
		return len(records)
	}
	line, _ := slices.BinarySearchFunc(records, f.before-1, func(r record, line int64) int { return cmp.Compare(r.place, line) })
	return line + min(f.rest, len(records)-line)
}

func (f *fold) forget(rows int) {
	records := f.records()
	oldest, size := len(records), 0
	for kept := 0; oldest > 0 && kept < 2*rows && size < 2*contracts.AgentStreamHistoryBytes; kept++ {
		oldest--
		size += records[oldest].size()
	}
	if oldest > 0 {
		from := records[oldest].place
		for _, r := range f.replies {
			if f.goesOn(r) {
				from = min(from, r.first)
			}
		}
		if f.open != nil {
			from = min(from, f.open.first)
		}
		f.keptFrom = max(f.keptFrom, from)
	}
	shown := func(number int64) bool { return number >= f.keptFrom && (f.before == 0 || number < f.before) }
	f.rows = slices.DeleteFunc(f.rows, func(r *row) bool { return !shown(r.first) })
	maps.DeleteFunc(f.sent, func(_ string, r *row) bool { return !shown(r.first) })
	maps.DeleteFunc(f.replies, func(_ string, r *row) bool { return !f.goesOn(r) })
	for _, r := range f.events {
		if !shown(r.first) {
			r.parts, r.size = []*part{{}, {}}, 0
		}
	}
	f.done = slices.DeleteFunc(f.done, func(c *call) bool { return !shown(c.ended) })
	maps.DeleteFunc(f.jobs, func(_ string, j job) bool { return j.ended != 0 && !shown(j.ended) })
	text := 0
	for _, c := range slices.SortedFunc(maps.Values(f.calls), func(a, b *call) int { return cmp.Compare(b.said, a.said) }) {
		if c.ended == 0 || shown(c.ended) {
			continue
		}
		if c.row == nil || !shown(c.row.first) {
			c.row, c.title, c.args, c.shown = nil, "", "", 0
			c.command, c.input, c.where, c.view = "", toolInput{}, toolPlace{}, callView{}
		}
		if f.before != 0 && c.ended >= f.before {
			c.output, c.streamed, c.diff, c.plan = "", capped{}, nil, nil
		} else if text += len(c.output) + c.streamed.text.Len() + c.diff.size(); text > forgottenText {
			c.output, c.streamed, c.diff, c.plan, c.cut = "", capped{}, nil, nil, true
		}
	}
	f.turnEnds = slices.DeleteFunc(f.turnEnds, func(end int64) bool { return end < f.keptFrom })
	f.whole = f.whole && (oldest == 0 || f.keptFrom <= records[0].place)
}
