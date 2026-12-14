package sessions

import "github.com/sjawhar/legion/daemon/internal/core"

// EffectKind names the kind of an Effect; the field of that kind carries its payload.
type EffectKind string

const (
	EffectStartSession EffectKind = "start_session"
	EffectStopSession  EffectKind = "stop_session"
	EffectFreezePod    EffectKind = "freeze_pod"
	EffectThawPod      EffectKind = "thaw_pod"
	EffectSaveWork     EffectKind = "save_work"
	EffectReleasePod   EffectKind = "release_pod"
	EffectRestoreWork  EffectKind = "restore_work"
	EffectDropSaved    EffectKind = "drop_saved"
	EffectReturnSlot   EffectKind = "return_slot"
	EffectTellReady    EffectKind = "tell_ready"
	EffectAlarm        EffectKind = "alarm"
	EffectOpen         EffectKind = "open"
	EffectClose        EffectKind = "close"
	EffectMoot         EffectKind = "moot"
	EffectRefused      EffectKind = "refused"
	// The composed step turns each of these into the delivery core's event of the same name (tell
	// into notice_ready, wake into task_ready) in the same step.
	EffectUp    EffectKind = "up"
	EffectDown  EffectKind = "down"
	EffectFacts EffectKind = "facts"
	EffectTell  EffectKind = "tell"
	EffectWake  EffectKind = "wake"
)

type Effect struct {
	ID           core.EffectID
	Kind         EffectKind
	StartSession StartSession
	StopSession  StopSession
	PodWork      PodWork
	SavedWork    SavedWork
	ReturnSlot   Admitted
	Launch       AgentLaunch
	At           core.Time
	Open         core.Open
	Close        core.Close
	Moot         core.Moot
	Up           Up
	Down         Down
	Facts        AgentFacts
	Tell         Tell
	Wake         Wake
	Refused      Refusal
}

type StartSession struct {
	Agent           string
	Launch          int64
	Issue           string
	Role            string
	Pod             string
	Mode            string
	Resume          Conversation
	FreshWhy        string
	InPlaceOfResume bool
	Head            string
}

type StopSession struct {
	Agent   string
	Launch  int64
	Why     string
	Release bool
}

// PodWork is the payload of freeze_pod, thaw_pod, save_work and release_pod; Final is save_work's.
type PodWork struct {
	Issue  string
	Epoch  int64
	Target Target
	Final  bool
}

// SavedWork is the payload of restore_work and drop_saved.
type SavedWork struct {
	Issue    string
	Epoch    int64
	Manifest []SavedCopy
}

type Up struct {
	Agent     string
	Launch    int64
	Abandoned string
}

type Down struct {
	Agent  string
	Launch int64
	Cause  string
	OOM    bool
	Cut    bool
}

type AgentFacts struct {
	Agent string
	Facts Facts
}

// Tell asks the delivery core to tell To of Cause: a notice the delivery core owes until a turn of
// its recipient carries it.
type Tell struct {
	Notice string
	To     string
	Issue  string
	Cause  string
}

// Wake is a declared wait whose time came: the delivery core owes the agent the task Task.
type Wake struct {
	Task  string
	Agent string
	Run   string
	Wait  string
}

// Refusal is an event from outside the core that it refused, as received: it changed nothing.
type Refusal struct {
	Event EventKind
	Agent string
	Wait  string
	Cause string
}
