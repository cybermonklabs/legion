package mod

import "encoding/json"

const (
	HealthMarker = "claude-envoy-mod"
	PollHoldMS   = 5_000

	MinClaudeVersion        = "2.1.310"
	NotedRowClaudeVersion   = "2.1.326"
	TurnPromptClaudeVersion = "2.1.333"
	URLBase                 = "http://claude-envoy"

	RouteHealth         = "/healthz"
	RouteEvents         = "/events"
	RouteResults        = "/results"
	RouteRequests       = "/requests"
	RouteRowAttribution = "/row-attribution"
	RouteLeave          = "/leave"

	PostCharsMax        = 4_194_304
	SocketPathMaxBytes  = 100
	StatusTaken         = 409
	StatusUnnamed       = 428
	InstanceHeader      = "x-claude-envoy-mod"
	NumberHeader        = "x-claude-envoy-number"
	AnswerMS            = 10_000
	PollAnswerMS        = PollHoldMS + AnswerMS
	EventQueueMax       = 2_048
	EventBuffer         = 2 * EventQueueMax
	PluginName          = "claude-envoy"
	RecoverMarkerPrefix = "claude-envoy-recovery-"
	WithdrawableLimit   = 100
	HostStopped         = "the session was stopped and nobody has sent input since"
)

type True bool

type AppendDoor string

const (
	DoorPrompt      AppendDoor = "prompt"
	DoorCommand     AppendDoor = "command"
	DoorResponse    AppendDoor = "response"
	DoorToolResult  AppendDoor = "tool-result"
	DoorToolMessage AppendDoor = "tool-message"
	DoorDelivery    AppendDoor = "delivery"
	DoorNote        AppendDoor = "note"
	DoorNotice      AppendDoor = "notice"
)

func AppendDoors() []AppendDoor {
	return []AppendDoor{DoorPrompt, DoorCommand, DoorResponse, DoorToolResult, DoorToolMessage, DoorDelivery, DoorNote, DoorNotice}
}

type EventKind string

const (
	EventHello           EventKind = "hello"
	EventSessionID       EventKind = "session-id"
	EventSessionEnd      EventKind = "session-end"
	EventTurnStart       EventKind = "turn-start"
	EventStep            EventKind = "step"
	EventTurnComplete    EventKind = "turn-complete"
	EventCommandComplete EventKind = "command-complete"
	EventRowsRead        EventKind = "rows-read"
	EventRowsLetGo       EventKind = "rows-let-go"
	EventRowsWaiting     EventKind = "rows-waiting"
	EventRowsGivenBack   EventKind = "rows-given-back"
	EventAppend          EventKind = "append"
	EventModel           EventKind = "model"
)

func EventKinds() []EventKind {
	return []EventKind{
		EventHello, EventSessionID, EventSessionEnd, EventTurnStart, EventStep, EventTurnComplete, EventCommandComplete,
		EventRowsRead, EventRowsLetGo, EventRowsWaiting, EventRowsGivenBack, EventAppend, EventModel,
	}
}

type Effort struct{ json.RawMessage }

type StopReason struct{ json.RawMessage }

type ConfigValue struct{ json.RawMessage }

type ContentBlock map[string]json.RawMessage

type AppendMessage struct {
	Type    string         `json:"type"`
	Name    string         `json:"name,omitempty"`
	Role    string         `json:"role,omitempty"`
	IsMeta  True           `json:"isMeta,omitempty"`
	Content []ContentBlock `json:"content"`
}

type AppendOrigin struct {
	Kind   string `json:"kind"`
	AsUser *bool  `json:"asUser,omitempty"`
	Name   string `json:"name,omitempty"`
	Model  string `json:"model,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Event  string `json:"event,omitempty"`
	Server string `json:"server,omitempty"`
}

type StepPart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty" variant:"text,reasoning"`
	ID   string `json:"id,omitempty" variant:"tool-call"`
	Name string `json:"name,omitempty" variant:"tool-call"`
	Args string `json:"args,omitempty" variant:"tool-call"`
}

type Withdrawal struct {
	Token     string   `json:"token"`
	Withdrawn []string `json:"withdrawn"`
	Error     string   `json:"error,omitempty"`
}

type Event struct {
	Kind              EventKind      `json:"kind"`
	SessionID         string         `json:"sessionId,omitempty" variant:"hello,session-id"`
	ClaudeVersion     string         `json:"claudeVersion,omitempty" variant:"hello"`
	Interactive       *bool          `json:"interactive,omitempty" variant:"hello"`
	Reason            string         `json:"reason,omitempty" variant:"session-end"`
	TurnID            string         `json:"turnId,omitempty" variant:"turn-start,step,turn-complete"`
	Index             *int           `json:"index,omitempty" variant:"step"`
	At                *int64         `json:"at,omitempty" variant:"step?,append?"`
	Model             string         `json:"model,omitempty" variant:"step,model"`
	Effort            Effort         `json:"effort,omitzero" variant:"step?"`
	Parts             []StepPart     `json:"parts,omitzero" variant:"step"`
	Done              *bool          `json:"done,omitempty" variant:"step"`
	StopReason        StopReason     `json:"stopReason,omitzero" variant:"step?,turn-complete"`
	Stop              *Withdrawal    `json:"stop,omitempty" variant:"turn-complete?"`
	Token             string         `json:"token,omitempty" variant:"command-complete"`
	UUIDs             []string       `json:"uuids,omitzero" variant:"rows-read,rows-let-go,rows-waiting,rows-given-back"`
	MessageIDs        []string       `json:"messageIds,omitzero" variant:"rows-given-back"`
	Tokens            []string       `json:"tokens,omitzero" variant:"rows-given-back?"`
	MayBeSeen         True           `json:"mayBeSeen,omitempty" variant:"rows-given-back?"`
	UUID              string         `json:"uuid,omitempty" variant:"append"`
	Door              AppendDoor     `json:"door,omitempty" variant:"append"`
	Origin            *AppendOrigin  `json:"origin,omitempty" variant:"append"`
	Message           *AppendMessage `json:"message,omitempty" variant:"append"`
	Wrote             string         `json:"wrote,omitempty" variant:"append?"`
	DispatchMessageID string         `json:"dispatchMessageId,omitempty" variant:"append?"`
	IsCard            True           `json:"isCard,omitempty" variant:"append?"`
	Submitted         True           `json:"submitted,omitempty" variant:"append?"`
}

type Request struct {
	ID   string          `json:"id"`
	Call string          `json:"call"`
	Args json.RawMessage `json:"args,omitempty"`
}

type Result struct {
	ID    string          `json:"id"`
	OK    bool            `json:"ok"`
	Value json.RawMessage `json:"value,omitempty" variant:"true"`
	Error string          `json:"error,omitempty" variant:"false"`
}

type HealthBody struct {
	Link      string `json:"link"`
	SessionID string `json:"sessionId,omitempty"`
}

type EventsBody struct {
	Events []Event `json:"events"`
}

type ResultsBody struct {
	Results []Result `json:"results"`
}

type RowAttribution struct {
	Token     string     `json:"token"`
	Phase     string     `json:"phase"`
	UUID      string     `json:"uuid,omitempty" variant:"before-next,after-write"`
	Door      AppendDoor `json:"door"`
	Submitted *bool      `json:"submitted,omitempty" variant:"before-next"`
}

type RowAttributionAnswer struct {
	Saved   bool `json:"saved"`
	Ended   True `json:"ended,omitempty"`
	Stopped True `json:"stopped,omitempty"`
}

type RequestsBody struct {
	Requests   []Request `json:"requests"`
	SocketPath string    `json:"socketPath,omitempty"`
}

type LeaveBody struct {
	SessionID string `json:"sessionId"`
}

type AckBody struct {
	OK True `json:"ok"`
}
