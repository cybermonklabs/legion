package going

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// The read tools an answer may call beside the search (R12): each is a read Dispatch serves, made
// as the run's author, which the caller supplies by name in Request.Reads. The model asks for the
// read it needs rather than being handed every read with every question, and a block's spec names
// one of them as its source, which the server runs after the answer to fill the block, whether or
// not the run made that read (blocks.go).
const (
	// ReadRoster is GET /api/v1/agents: Dispatch's copy of the listener's session list, each
	// session with its open asks, its last activity and the claims it holds, and each gone session
	// that still holds a claim, or the sessions Dispatch's own rows name when the listener is
	// unavailable.
	ReadRoster = "read_roster"
	// ReadProgress is GET /api/v1/issues' counts: an issue's task and child progress, or a
	// project's issues by status.
	ReadProgress = "read_progress"
	// ReadArchitecture is GET /api/v1/projects/{key}/architecture's per-component counts.
	ReadArchitecture = "read_architecture"
	// ReadProjectActivity is GET /api/v1/projects/{key}/activity: the events of a project's
	// issues counted by kind per ISO week.
	ReadProjectActivity = "read_project_activity"
	// ReadDelivery is GET /api/v1/delivery/measures, /timeline and /pipeline.
	ReadDelivery = "read_delivery"
)

// readMax is the most reads one run makes across every read tool. A read's output is counted
// against the run's quota estimate like a search's, and a model that asked for more than this
// many reads to answer one question is asking for the same read again; past it the tool refuses,
// in words the model can act on, and ends no run.
const readMax = 8

// Read is what one read answered: tables of flat records, which a block's spec names by table and
// field, the facts that are no table (the project read, the roster's source and age), the items
// the read named that the answer may link, which join the run's citations as a search's hits do,
// and its page, the page of Dispatch the read reads, such as a project's progress, which an
// answer the read backs rests on (answerRun.citeSources). Every number a block shows is a value
// of one of these tables.
type Read struct {
	Facts  map[string]any              `json:"facts,omitempty"`
	Tables map[string][]map[string]any `json:"tables"`
	Items  []Hit                       `json:"-"`
	Page   Hit                         `json:"-"`
}

// readSource is a read the run made, named as a block's spec names its source: the read tool, and
// its arguments as canonicalArguments writes them, so two spellings of one object name one read.
type readSource struct {
	tool, arguments string
}

// madeRead is what one read the run made answered, which the check of the run's reply
// (answerRun.check) and the sources of its answer (answerRun.citeSources) read: the read, which a
// block whose source it is fills from, every whole number it holds, among which the answer's
// counts are looked for, and every issue key its JSON text writes (issueKeys), among which the
// keys of the run's words and of its answer are looked for.
type madeRead struct {
	answer Read
	counts map[int64]bool
	keys   map[string]bool
}

// ReadFunc makes one read with the arguments the model wrote, as the run's author. An error a
// ReadRefusal wraps is told to the model, which may call again; any other error is a store read
// that failed and ends the run, as a search's does.
type ReadFunc func(ctx context.Context, arguments json.RawMessage) (Read, error)

// ReadRefusal is a read the server refused for the arguments it was given - a project outside the
// run's, a project with no architecture source, a deployment with no delivery settings - and
// its Reason is what the model is told.
type ReadRefusal struct {
	Reason string
}

func (r *ReadRefusal) Error() string { return r.Reason }

// Refuse is a ReadRefusal for format.
func Refuse(format string, args ...any) error {
	return &ReadRefusal{Reason: fmt.Sprintf(format, args...)}
}

// readTool is one read tool as the model is offered it.
type readTool struct {
	name, description string
	schema            json.RawMessage
}

// readTools are the read tools in the order a call offers them. Each schema names only what the
// model may choose; the server holds the read to the run's project and the author's credential.
var readTools = []readTool{
	{
		name:        ReadRoster,
		description: "Read the agent sessions Dispatch knows of: each session's title, state, roles, the delivery modes it takes (capabilities: btw, aside or steer), open asks and last activity - when it was, and where: the issue and the event type of the session's newest event (last_activity_issue, last_activity_type, such as comment.created), where to read what the session last wrote - and the claims it holds (claims: each open issue it works on and since when, at); each session that is gone but still holds a claim, which no live roster lists, with state gone and its claims; and the roster's source (live, or stored when the live roster is unavailable, whose rows name no delivery modes and no gone session) and its age in milliseconds. It takes no arguments.",
		schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	},
	{
		name:        ReadProgress,
		description: "Read progress: for an issue, its task and child counts and its children; for a project, its issues counted by status and its open issues. Each issue it returns has its key, title, status and priority; it returns no links between issues, so it says nothing of which issues block or are blocked by others. Name issue, or project; with neither, the page's issue or project is read.",
		schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "project": {"type": "string", "description": "A project key such as ACME."},
    "issue": {"type": "string", "description": "An issue key such as ACME-12."}
  },
  "additionalProperties": false
}`),
	},
	{
		name:        ReadArchitecture,
		description: "Read a project's components, each with the issues counted for it (done and total, its own and with the components it contains), and the project's totals. With no project, the page's project is read.",
		schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "project": {"type": "string", "description": "A project key such as ACME."}
  },
  "additionalProperties": false
}`),
	},
	{
		name:        ReadProjectActivity,
		description: "Read the events of a project's issues counted per ISO week, in total and by kind, over the last weeks (default 8, at most 52). With no project, the page's project is read.",
		schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "project": {"type": "string", "description": "A project key such as ACME."},
    "weeks": {"type": "integer", "minimum": 1, "maximum": 52, "description": "How many weeks back, this week included."}
  },
  "additionalProperties": false
}`),
	},
	{
		name:        ReadDelivery,
		description: "Read the delivery figures: view measures (deploys, lead times, failure rates and a per-day series over a window, default the last 7 days), timeline (the window's merges and deploy runs as dated events) or pipeline (the seven days ending on to: the PR checks' and the production deploy's runs per day and the failing jobs).",
		schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "view": {"type": "string", "enum": ["measures", "timeline", "pipeline"]},
    "from": {"type": "string", "description": "The window's start, RFC3339; default seven days before to."},
    "to": {"type": "string", "description": "The window's end, RFC3339; default now."}
  },
  "required": ["view"],
  "additionalProperties": false
}`),
	},
}

// ReadSpec is one read tool as a model is offered it: its name, what it reads, and the JSON schema
// of its arguments.
type ReadSpec struct {
	Name, Description string
	Schema            json.RawMessage
}

// ReadSpecs is each read tool, in the order a call offers them: the reads the server makes for the
// command bar's agent too, by the same names (going_tools.go's goingReadTools).
func ReadSpecs() []ReadSpec {
	specs := make([]ReadSpec, len(readTools))
	for i, tool := range readTools {
		specs[i] = ReadSpec{Name: tool.name, Description: tool.description, Schema: tool.schema}
	}
	return specs
}

// readTools is every read tool request.Reads supplies, in readTools' order. Each call joins the
// run's steps by the tool's name.
func (r *answerRun) readTools() []agentloop.Tool {
	tools := make([]agentloop.Tool, 0, len(readTools))
	for _, tool := range readTools {
		read, supplied := r.request.Reads[tool.name]
		if !supplied {
			continue
		}
		tools = append(tools, agentloop.Tool{
			Name:        tool.name,
			Description: tool.description,
			Schema:      tool.schema,
			Run: func(ctx context.Context, call agentloop.ToolCall) (string, bool) {
				begun := r.steps.toolBegins()
				output, isError := r.readCall(ctx, tool.name, read, call)
				r.steps.toolCall(tool.name, begun, time.Now(), ctx.Err() != nil)
				r.toolChars.Add(int64(len(output)))
				return output, isError
			},
		})
	}
	return tools
}

// readCall answers one call of the read tool named tool. Its budget is the run's across every read
// tool, and agentloop runs a turn's calls one at a time, so it needs no lock of its own; the items
// a read names join the citations, and so does each issue its rows name by its key, as an item
// the answer may link though the read gives no item for it, such as a claim the roster names,
// until a search or a read gives that issue's own item; and the read joins the reads the run made
// (answerRun.made), under the lock the filter and the check read them by.
func (r *answerRun) readCall(ctx context.Context, tool string, read ReadFunc, call agentloop.ToolCall) (string, bool) {
	if r.readErr != nil || ctx.Err() != nil {
		return "This run has ended.", true
	}
	if r.reads >= readMax {
		return fmt.Sprintf("No read is left: one run reads Dispatch at most %d times. Answer from what you have, or say that Dispatch holds no answer.", readMax), false
	}
	r.reads++
	arguments := call.Input
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	answer, err := read(ctx, arguments)
	var refusal *ReadRefusal
	switch {
	case errors.As(err, &refusal):
		return "That read was refused: " + refusal.Reason, true
	case err != nil:
		// The run ends on this read, as on a search the store could not serve.
		r.readErr = err
		r.stop()
		return "That read could not be served. This run ends here.", true
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		r.readErr = err
		r.stop()
		return "That read could not be served. This run ends here.", true
	}
	keys := issueKeysOf(encoded)
	r.mu.Lock()
	for key := range keys {
		href := "/issues/" + key
		if _, cited := r.citations[href]; !cited {
			r.citations[href] = Hit{Kind: "issue", ID: key, Title: key, Href: href}
		}
	}
	for _, item := range answer.Items {
		r.citations[item.Href] = item
	}
	if r.made == nil {
		r.made = make(map[readSource]madeRead)
	}
	r.made[readSource{tool: tool, arguments: canonicalArguments(arguments)}] = madeRead{answer: answer, counts: wholeNumbers(encoded), keys: keys}
	r.mu.Unlock()
	return "That read answered " + storedDataNote + ":\n" + string(encoded), false
}

// canonicalArguments is a read's arguments as one JSON text for every spelling of the same
// object: decoded and encoded again, which drops the spacing and sorts the keys. Arguments that
// are no JSON are kept as they were written, past their surrounding space.
func canonicalArguments(arguments json.RawMessage) string {
	var value any
	if json.Unmarshal(arguments, &value) == nil {
		if canonical, err := json.Marshal(value); err == nil {
			return string(canonical)
		}
	}
	return string(bytes.TrimSpace(arguments))
}

// issueKeysOf is every issue key the JSON text of a read writes (issueKeys).
func issueKeysOf(encoded []byte) map[string]bool {
	keys := make(map[string]bool)
	for _, key := range issueKeys.FindAll(encoded, -1) {
		keys[string(key)] = true
	}
	return keys
}

// wholeNumbers is every whole number the JSON text of a read holds, in its facts and in its
// tables' rows alike.
func wholeNumbers(encoded []byte) map[int64]bool {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return nil
	}
	numbers := make(map[int64]bool)
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case json.Number:
			if number, err := value.Int64(); err == nil {
				numbers[number] = true
			}
		case map[string]any:
			for _, field := range value {
				walk(field)
			}
		case []any:
			for _, element := range value {
				walk(element)
			}
		}
	}
	walk(value)
	return numbers
}
