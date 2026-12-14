package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

// EffectKind names the kind of an Effect; the field of that kind carries its payload.
type EffectKind string

const (
	EffectRender         EffectKind = "render"
	EffectPrepare        EffectKind = "prepare"
	EffectPrompt         EffectKind = "prompt"
	EffectAskState       EffectKind = "ask_state"
	EffectCompact        EffectKind = "compact"
	EffectPublish        EffectKind = "publish"
	EffectTaskStarted    EffectKind = "task_started"
	EffectTaskEnded      EffectKind = "task_ended"
	EffectInvalidateWork EffectKind = "invalidate_work"
	EffectAlarm          EffectKind = "alarm"
	EffectOpen           EffectKind = "open"
	EffectClose          EffectKind = "close"
	EffectMoot           EffectKind = "moot"
	EffectNoticeCarried  EffectKind = "notice_carried"
	// The composed step turns each of these into the sessions core's event of the same name in the
	// same step.
	EffectNeed      EffectKind = "need"
	EffectNoNeed    EffectKind = "no_need"
	EffectReplace   EffectKind = "replace"
	EffectFail      EffectKind = "fail"
	EffectProgress  EffectKind = "progress"
	EffectWork      EffectKind = "work"
	EffectWaitEnded EffectKind = "wait_ended"
)

type Effect struct {
	ID            core.EffectID
	Kind          EffectKind
	Agent         string
	Render        TaskInvocation
	Prepare       Prepare
	Prompt        Prompt
	AskState      AgentLaunch
	Compact       Compact
	Publish       Publish
	Task          TaskInvocation
	TaskEnded     TaskEnded
	At            core.Time
	Open          core.Open
	Close         core.Close
	Moot          core.Moot
	NoticeCarried NoticeCarried
	Need          Need
	Replace       ReplaceAsked
	Fail          Fail
	Work          Work
	WaitEnded     WaitEnded
}

// TaskInvocation names one invocation of a task: the payload of render, task_started and
// invalidate_work.
type TaskInvocation struct {
	Agent      string
	Task       string
	Invocation int64
}

type Prepare struct {
	Agent      string
	Launch     int64
	Task       string
	Invocation int64
}

type Prompt struct {
	Agent       string
	Launch      int64
	Task        string
	Invocation  int64
	Send        int64
	Digest      string
	Interrupted bool
	Note        string
	EndToTell   string
	EndOOM      bool
	Abandoned   string
}

type AgentLaunch struct {
	Agent  string
	Launch int64
}

type Compact struct {
	Agent   string
	Launch  int64
	Request string
}

type Publish struct {
	Notice    string
	Attempt   int64
	Recipient string
	Launch    int64
	Telling   bool
	Cause     string
}

type TaskEnded struct {
	Agent      string
	Task       string
	Invocation int64
	Completed  bool
	Assignment Assignment
}

// NoticeCarried says a turn of Agent's launch carried Notice. Subject and Episode name the local
// notice obligation, or are empty and zero when this notice opened none.
type NoticeCarried struct {
	Notice  string
	Agent   string
	Launch  int64
	Subject string
	Episode int64
}

type Need struct {
	Agent string
	Ref   string
}

type ReplaceAsked struct {
	Agent  string
	Launch int64
	When   string
	Reason string
}

type Fail struct {
	Agent  string
	Launch int64
	Cause  string
}

// WaitEnded ends the agent's declared wait because the task Task came for it.
type WaitEnded struct {
	Agent string
	Cause string
	Task  string
}
