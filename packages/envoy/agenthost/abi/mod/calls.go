package mod

import "reflect"

type Call[Params, Result any] string

const (
	CallSessionMessage        Call[SessionMessageParams, SessionMessageResult] = "session.message"
	CallSessionRecorded       Call[EventParams, RecordedResult]                = "session.recorded"
	CallSessionState          Call[NoArgs, SessionState]                       = "session.state"
	CallSessionWithdraw       Call[WithdrawParams, ArmedResult]                = "session.withdraw"
	CallSessionWithdrawCancel Call[TokenParams, CancelResult]                  = "session.withdraw-cancel"
	CallSessionTakeBack       Call[TakeBackParams, TakeBackResult]             = "session.take-back"
	CallComposerPrepare       Call[ComposerPrepareParams, DenyResult]          = "composer.prepare"
	CallComposerReady         Call[TokenParams, ReadyResult]                   = "composer.ready"
	CallComposerFinish        Call[ComposerFinishParams, ComposerAdmission]    = "composer.finish"
	CallComposerRun           Call[TokenParams, CommandResult]                 = "composer.run"
	CallCommandRun            Call[CommandParams, CommandResult]               = "command.run"
	CallModelFork             Call[ForkParams, ForkResult]                     = "model.fork"
	CallConfigSet             Call[ConfigSetParams, ConfigSetResult]           = "config.set"
	CallSessionModel          Call[NoArgs, string]                             = "session.model"
	CallConfigList            Call[NoArgs, []ConfigRow]                        = "config.list"
	CallCommandList           Call[NoArgs, []CommandInfo]                      = "command.list"
	CallSetEffort             Call[EffortParams, EffortParams]                 = "set-effort"
)

type NoArgs struct{}

type SessionMessageParams struct {
	EventID              string         `json:"eventId,omitempty"`
	Content              []ContentBlock `json:"content"`
	Message              Message        `json:"message"`
	AttributionToken     string         `json:"attributionToken,omitempty"`
	RecordName           string         `json:"recordName,omitempty"`
	ServerVerifiedAbsent True           `json:"serverVerifiedAbsent,omitempty"`
	SessionID            string         `json:"sessionId,omitempty"`
}

type Message struct {
	Kind              string `json:"kind"`
	Text              string `json:"text"`
	MessageID         string `json:"messageId,omitempty" variant:"person"`
	Attempt           int    `json:"attempt,omitempty" variant:"person?"`
	DispatchMessageID string `json:"dispatchMessageId,omitempty" variant:"card?"`
}

type SessionMessageResult struct {
	As        string `json:"as"`
	UUID      string `json:"uuid,omitempty"`
	Waits     True   `json:"waits,omitempty"`
	MayBeSeen True   `json:"mayBeSeen,omitempty"`
	Deny      string `json:"deny,omitempty"`
	Withdrawn True   `json:"withdrawn,omitempty"`
}

type EventParams struct {
	EventID string `json:"eventId"`
}

type RecordedResult struct {
	UUID string `json:"uuid,omitempty"`
}

type SessionState struct {
	Interactive bool     `json:"interactive"`
	TurnID      string   `json:"turnId,omitempty"`
	Idle        bool     `json:"idle"`
	Unread      []string `json:"unread"`
}

type WithdrawParams struct {
	TurnID   string   `json:"turnId"`
	Token    string   `json:"token"`
	Deadline int64    `json:"deadline"`
	Waiting  []string `json:"waiting"`
}

type ArmedResult struct {
	Armed bool `json:"armed"`
}

type TokenParams struct {
	Token string `json:"token"`
}

type CancelResult struct {
	Cancelled bool        `json:"cancelled"`
	Stop      *Withdrawal `json:"stop,omitempty"`
}

type TakeBackParams struct {
	EventID    string `json:"eventId"`
	MessageID  string `json:"messageId,omitempty"`
	RecordName string `json:"recordName,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	ForRepeat  True   `json:"forRepeat,omitempty"`
}

type TakeBackResult struct {
	End string `json:"end"`
}

type ComposerPrepareParams struct {
	Token    string           `json:"token"`
	Deadline int64            `json:"deadline"`
	Recovery ComposerRecovery `json:"recovery"`
}

type ComposerRecovery struct {
	Kind             string `json:"kind"`
	Text             string `json:"text"`
	Marker           string `json:"marker,omitempty" variant:"prompt"`
	MessageID        string `json:"messageId,omitempty" variant:"prompt"`
	Attempt          int    `json:"attempt,omitempty" variant:"prompt?"`
	EventID          string `json:"eventId,omitempty" variant:"prompt?"`
	AttributionToken string `json:"attributionToken,omitempty" variant:"prompt?"`
	Command          string `json:"command,omitempty" variant:"command"`
	Args             string `json:"args,omitempty" variant:"command"`
}

type DenyResult struct {
	Deny string `json:"deny,omitempty"`
}

type ReadyResult struct {
	Ready bool `json:"ready"`
}

type ComposerFinishParams struct {
	Token string `json:"token"`
	Sent  bool   `json:"sent"`
}

type ComposerAdmission struct {
	Kind   string `json:"kind"`
	UUID   string `json:"uuid,omitempty" variant:"prompt"`
	Waits  True   `json:"waits,omitempty" variant:"prompt?"`
	Reason string `json:"reason,omitempty" variant:"refused"`
}

type CommandParams struct {
	Command string `json:"command"`
	Args    string `json:"args,omitempty"`
	Token   string `json:"token,omitempty"`
}

type CommandResult struct {
	Text    string   `json:"text,omitempty"`
	Context []string `json:"context,omitzero"`
	Stopped True     `json:"stopped,omitempty"`
}

type ForkParams struct {
	Prompt string `json:"prompt"`
}

type ForkResult struct {
	IsAnswered bool   `json:"isAnswered"`
	Text       string `json:"text,omitempty" variant:"true"`
	Reason     string `json:"reason,omitempty" variant:"false"`
}

type ConfigSetParams struct {
	Key   string      `json:"key"`
	Value ConfigValue `json:"value"`
}

type ConfigSetResult struct {
	Value ConfigValue `json:"value,omitzero"`
	Deny  string      `json:"deny,omitempty"`
}

type ConfigRow struct {
	Key         string      `json:"key"`
	Label       string      `json:"label"`
	Description string      `json:"description,omitempty"`
	Kind        string      `json:"kind"`
	Value       ConfigValue `json:"value"`
	Options     []string    `json:"options,omitzero"`
	Provider    Provider    `json:"provider"`
	IsLocked    bool        `json:"isLocked"`
}

type Provider struct {
	Plugin string `json:"plugin"`
	Tier   string `json:"tier"`
}

type CommandInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	Plugin      string `json:"plugin,omitempty"`
}

type EffortParams struct {
	Effort Effort `json:"effort"`
}

type Declaration struct {
	Name   string
	Params reflect.Type
	Result reflect.Type
}

func Declarations() []Declaration {
	return []Declaration{
		declareCall(CallSessionMessage), declareCall(CallSessionRecorded), declareCall(CallSessionState),
		declareCall(CallSessionWithdraw), declareCall(CallSessionWithdrawCancel), declareCall(CallSessionTakeBack),
		declareCall(CallComposerPrepare), declareCall(CallComposerReady), declareCall(CallComposerFinish), declareCall(CallComposerRun),
		declareCall(CallCommandRun), declareCall(CallModelFork), declareCall(CallConfigSet), declareCall(CallSessionModel),
		declareCall(CallConfigList), declareCall(CallCommandList), declareCall(CallSetEffort),
	}
}

func declareCall[P, R any](call Call[P, R]) Declaration {
	return Declaration{Name: string(call), Params: reflect.TypeFor[P](), Result: reflect.TypeFor[R]()}
}
