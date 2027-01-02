package acpview

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	linesPerMillisecond = 1000
	incomplete          = "incomplete"
)

type head struct {
	V    int    `json:"v"`
	Kind string `json:"kind"`
	Seq  int64  `json:"seq"`
}

type messageFrame struct {
	head
	Message shownMessage `json:"message"`
}

type shownMessage struct {
	ID              string         `json:"id"`
	Role            string         `json:"role"`
	At              int64          `json:"at"`
	HistoryTie      string         `json:"historyTie"`
	Parts           []any          `json:"parts"`
	Streaming       bool           `json:"streaming"`
	EventKind       string         `json:"eventKind,omitempty"`
	DeliveryID      string         `json:"dispatchMessageId,omitempty"`
	Author          *shownAuthor   `json:"author,omitempty"`
	State           *sendState     `json:"state,omitempty"`
	Model           string         `json:"model,omitempty"`
	TakeBackCursor  string         `json:"takeBackCursor,omitempty"`
	Pictures        []shownPicture `json:"images,omitempty"`
	PicturesOmitted int            `json:"imagesOmitted,omitempty"`
	Jobs            []shownJob     `json:"backgroundJobs,omitempty"`
}

type shownAuthor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type sendState struct {
	At     int64  `json:"at"`
	Name   string `json:"name"`
	Reason string `json:"reason,omitempty"`
}

type shownText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type shownCall struct {
	Type  string `json:"type"`
	ID    string `json:"toolCallId"`
	Tool  string `json:"toolName"`
	Args  string `json:"argsText"`
	Title string `json:"title,omitempty"`

	ToolKind  string    `json:"kind,omitempty"`
	Status    string    `json:"status,omitempty"`
	StartedAt int64     `json:"startedAt,omitempty"`
	View      *callView `json:"view,omitempty"`
}

type shownPicture struct {
	MimeType string `json:"mimeType"`
	Bytes    int    `json:"bytes"`
	Cursor   string `json:"cursor"`
}

type resultFrame struct {
	head
	Result shownResult `json:"result"`
}

type shownResult struct {
	ID              string         `json:"toolCallId"`
	Tool            string         `json:"toolName"`
	At              int64          `json:"at"`
	Output          string         `json:"output"`
	IsError         bool           `json:"isError"`
	Status          string         `json:"status,omitempty"`
	EndedAt         int64          `json:"endedAt,omitempty"`
	View            *resultView    `json:"view,omitempty"`
	Pictures        []shownPicture `json:"images,omitempty"`
	PicturesOmitted int            `json:"imagesOmitted,omitempty"`
}

type turnFrame struct {
	head
	Running   bool   `json:"running"`
	TurnID    string `json:"turnId,omitempty"`
	Stoppable bool   `json:"stoppable"`
	Silent    bool   `json:"silent,omitempty"`
}

type planFrame struct {
	head
	plan
}

type subagentsFrame struct {
	head
	Subagents []subagentRow `json:"subagents"`
	Omitted   int           `json:"omitted,omitempty"`
}

type subagentRow struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	State            string `json:"state"`
	Agent            string `json:"agent,omitempty"`
	Activity         string `json:"activity,omitempty"`
	StartedAt        int64  `json:"startedAt,omitempty"`
	EndedAt          int64  `json:"endedAt,omitempty"`
	ToolCount        *int64 `json:"toolCount,omitempty"`
	TranscriptCursor string `json:"transcriptCursor,omitempty"`
	ToolCallID       string `json:"toolCallId,omitempty"`
}

type contextFrame struct {
	head
	Tokens int64 `json:"tokens"`
	Window int64 `json:"contextWindow"`
}

type settingsFrame struct {
	head
	Reported bool      `json:"reported"`
	Settable bool      `json:"settable"`
	Model    string    `json:"model,omitempty"`
	Models   []string  `json:"models"`
	Thinking *thinking `json:"thinking"`

	ModelLabels map[string]string `json:"modelLabels,omitempty"`
}

type thinking struct {
	Level  string            `json:"level"`
	Levels []string          `json:"levels"`
	Labels map[string]string `json:"labels,omitempty"`
}

type commandsFrame struct {
	head
	Commands []command `json:"commands"`
}

func (f *fold) head(kind string, number int64) head {
	return head{V: contracts.AgentStreamProtocol, Kind: kind, Seq: f.log.start*linesPerMillisecond + number}
}

func encode(frame any) json.RawMessage {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(frame); err != nil {
		panic(fmt.Sprintf("acpview: a frame that does not encode: %v", err))
	}
	return bytes.TrimSuffix(text.Bytes(), []byte("\n"))
}

type record struct {
	place int64
	shown int64
	row   *row
	call  *call
}

func (f *fold) records() []record {
	records := make([]record, 0, len(f.rows)+len(f.calls)+len(f.done))
	for _, r := range f.rows {
		records = append(records, record{place: r.first, shown: r.shown, row: r})
	}
	for _, c := range slices.AppendSeq(slices.Clone(f.done), maps.Values(f.calls)) {
		if c.ended != 0 && c.shown != 0 && (f.before == 0 || c.ended < f.before) {
			records = append(records, record{place: c.ended, shown: c.shown, call: c})
		}
	}
	slices.SortStableFunc(records, func(a, b record) int { return cmp.Or(cmp.Compare(a.place, b.place), cmp.Compare(a.id(), b.id())) })
	return records
}

func (r record) id() string {
	if r.row != nil {
		return ""
	}
	return r.call.id
}

func (r record) size() int {
	if r.row == nil {
		return len(r.call.result()) + r.call.diff.size()
	}
	size := 0
	for _, p := range r.row.parts {
		size += p.text.text.Len()
		if p.call != nil {
			size += len(p.call.args) + p.call.view.size()
		}
	}
	return size
}

func (r record) at() int64 {
	if r.row != nil {
		return r.row.at
	}
	return r.call.at
}

func (f *fold) frame(r record) json.RawMessage {
	if r.row != nil {
		return f.rowFrame(r.row)
	}
	c := r.call
	pictures, omitted := f.pictures(c.pictures)
	shown := shownResult{
		ID: c.id, Tool: cmp.Or(c.name, "tool"), At: c.at, Output: c.result(), IsError: c.failed, EndedAt: c.endedAt, View: c.resultView(),
		Pictures: pictures, PicturesOmitted: omitted,
	}
	if c.stopped {
		shown.Status = incomplete
	}
	return encode(resultFrame{f.head("tool-result", c.shown), shown})
}

func (f *fold) rowFrame(r *row) json.RawMessage {
	for limit := contracts.AgentStreamPartChars; ; limit /= 2 {
		if frame := encode(f.shownRow(r, limit)); len(frame) <= rowFrameBytes || limit == 0 {
			return frame
		}
	}
}

func (f *fold) shownRow(r *row, limit int) messageFrame {
	message := shownMessage{
		ID: r.id, Role: "assistant", At: r.at, HistoryTie: fmt.Sprintf("%042dA", r.first), Parts: make([]any, 0, len(r.parts)),
		Streaming: r.streaming, EventKind: r.event, DeliveryID: r.deliveryID, Author: r.author, State: r.state, Model: r.model, TakeBackCursor: r.takeBack, Jobs: r.jobs,
	}
	if r.user {
		message.Role = "user"
	}
	for _, p := range r.parts {
		if p.call == nil {
			message.Parts = append(message.Parts, shownText{p.kind, capText(p.text.String(), limit)})
			continue
		}
		c := p.call
		call := shownCall{
			Type: p.kind, ID: c.id, Tool: cmp.Or(c.name, "tool"), Args: capText(c.args, limit), Title: c.title, ToolKind: c.kind, StartedAt: c.startedAt,
		}
		if limit == contracts.AgentStreamPartChars {
			call.View = c.shownView()
		}
		if c.startedAt == 0 {
			call.Status = incomplete
		}
		if call.Title == call.Tool || c.unnamed && c.view.Path != "" {
			call.Title = ""
		}
		message.Parts = append(message.Parts, call)
	}
	message.Pictures, message.PicturesOmitted = f.pictures(r.pictures)
	return messageFrame{f.head("message", r.shown), message}
}

func (f *fold) pictures(pictures []picture) (shown []shownPicture, omitted int) {
	for _, p := range pictures {
		cursor := place{log: f.log.nameFor(f.session), line: p.line, picture: p.index, session: f.session}.cursor()
		if len(shown) == contracts.AgentStreamImages || cursor == "" || p.mimeType == "" || len(p.mimeType) > contracts.AgentStreamImageTypeChars {
			omitted++
			continue
		}
		shown = append(shown, shownPicture{p.mimeType, p.bytes, cursor})
	}
	return shown, omitted
}

func (f *fold) since(number int64) []json.RawMessage {
	var frames []json.RawMessage
	for _, r := range f.records() {
		if r.shown > number {
			frames = append(frames, f.frame(r))
		}
	}
	return append(frames, f.stateSince(number)...)
}

func (f *fold) stateSince(number int64) []json.RawMessage {
	var frames []json.RawMessage
	for _, kind := range slices.Sorted(maps.Keys(f.state)) {
		if state := f.state[kind]; state.shown > number {
			frames = append(frames, encode(state.frame))
		}
	}
	return frames
}
