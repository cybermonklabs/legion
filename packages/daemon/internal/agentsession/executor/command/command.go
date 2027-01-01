package command

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Program runs a call: exactly one of Argv (looked up on the session's PATH) and File
// (a built-in file tool) is set. Stdin supplies its input.
type Program struct {
	Argv  []string
	File  string
	Stdin []byte
}

// Resolver turns a call's tool name and arguments into the process that runs it. An error means
// the call cannot run here: nothing starts and nothing is written.
type Resolver func(name string, args json.RawMessage) (Program, error)

// Run is the driver's command to run one planned call under the epoch of its lease. Deadline 0
// sets none; Env is the tool process's whole environment.
type Run struct {
	Session   uuid.UUID         `json:"session"`
	Call      string            `json:"call"`
	Reply     int64             `json:"reply"`
	Epoch     int64             `json:"epoch"`
	Name      string            `json:"name"`
	Args      json.RawMessage   `json:"args,omitempty"`
	Dir       string            `json:"dir"`
	Deadline  time.Duration     `json:"deadline"`
	Env       map[string]string `json:"env,omitempty"`
	SecretEnv []string          `json:"secret_env,omitempty"`
	ToolUser  string            `json:"tool_user,omitempty"`
}

// EndProcesses asks the executor to end every process of a session's incarnation(s) for the
// given stop request. The executor validates the exact pending request, pins each covered
// instance, retires and reports evidence, and answers the outcome per incarnation.
type EndProcesses struct {
	Session    uuid.UUID `json:"session"`
	RequestSeq int64     `json:"request_seq"`
}

// OutcomeStatus is an incarnation's answer to EndProcesses.
type OutcomeStatus string

const (
	OutcomeEnded   OutcomeStatus = "ended"
	OutcomeLost    OutcomeStatus = "lost"
	OutcomeUnknown OutcomeStatus = "unknown"
)

// IncarnationOutcome is one incarnation's result from EndProcesses.
type IncarnationOutcome struct {
	Incarnation uuid.UUID     `json:"incarnation"`
	Status      OutcomeStatus `json:"status"`
}

// Kill stops the named call, or every call in the session when All is set.
type Kill struct {
	Session uuid.UUID `json:"session"`
	Call    string    `json:"call"`
	Epoch   int64     `json:"epoch"`
	All     bool      `json:"all,omitempty"`
}

// Reconcile asks where each of a session's unfinished calls stands.
type Reconcile struct {
	Session uuid.UUID `json:"session"`
	Epoch   int64     `json:"epoch"`
	Calls   []string  `json:"calls"`
}

// Reconciliation sorts the calls of a Reconcile as the core's Recovered takes them: Live calls
// run still and their results will come, Exited calls ended and their results are in the log or
// on their way, and Missing calls have no record, so the driver shows them as may-have-run.
type Reconciliation struct {
	Live    []string `json:"live"`
	Exited  []string `json:"exited"`
	Missing []string `json:"missing"`
}

var (
	// ErrStale is a command whose epoch is older than the newest this executor has seen for the
	// session: a driver that lost its lease.
	ErrStale = errors.New("executor: the epoch is older than the newest this executor has seen for the session")
	// ErrHasRecord is a Run of a call this executor already has a record of.
	ErrHasRecord = errors.New("executor: the call already has a record")
	// ErrRecordDirLost means the records were removed, replaced or could not be read; the executor
	// must restart.
	ErrRecordDirLost = errors.New("executor: the record directory was removed, replaced or damaged; restart the executor")
	// ErrNoEvidence means this executor cannot collect the evidence a stop request needs. An
	// empty outcome list would read as "no incarnation owes evidence" and settle a stop whose
	// processes were never examined, so the refusal is explicit.
	ErrNoEvidence = errors.New("executor: this executor cannot collect process evidence for the stop request")
	// ErrStaleGeneration is the log refusing to open this executor's generation, because the
	// previous one is neither lost nor discharged. It arrives before the reaper is bound and so
	// before any tool can fork: no process of this generation exists, and none ever did. The
	// driver settles the call as not started and claims no evidence for the generation.
	ErrStaleGeneration = errors.New("executor: the log refused this generation; the previous one is neither lost nor discharged")
	// ErrNotStarted means the held child could not run and the executor did not release it.
	ErrNotStarted = errors.New("executor: the tool did not start")
)
