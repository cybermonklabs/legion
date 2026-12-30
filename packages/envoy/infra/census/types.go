package census

import (
	"errors"
	"time"
)

const (
	jobName          = "nats-census-read"
	cronJobName      = "nats-census"
	holdAnnotation   = "envoy-infra.sjawhar.dev/census-hold-id"
	readBound        = 15 * time.Minute
	terminalGrace    = 2 * time.Minute
	pollInterval     = time.Second
	maxEnvelopeBytes = 450 * 1024
	maxExpandedBytes = 64 * 1024 * 1024
)

type Request struct {
	Kubeconfig      string
	HubNamespace    string
	CensusNamespace string
	StatefulSetName string
	BrokerURL       string
	Credential      Credential
	HoldID          string
	DropKinds       []string
	DropUsers       []string
}

type Reason struct {
	Code    ReasonCode `json:"code"`
	Message string     `json:"message"`
}
type Result struct {
	Reading   *Reading
	NoReading *Reason
	Health    map[string]Health
}

func Success(reading Reading) Result { return Result{Reading: &reading} }
func Refused(code ReasonCode, message string) Result {
	return Result{NoReading: &Reason{Code: code, Message: message}}
}
func (result Result) Validate() error {
	if (result.Reading == nil) == (result.NoReading == nil) {
		return errors.New("census result must contain exactly one reading or reason")
	}
	if result.NoReading != nil && !reasonCode(result.NoReading.Code) {
		return errors.New("census result has an invalid no-reading reason")
	}
	return nil
}
func reasonCode(code ReasonCode) bool {
	switch code {
	case ReasonInvalidInput, ReasonReadFailed, ReasonRunningCensus, ReasonJobFailed, ReasonJobDeadline, ReasonHoldUnreadable, ReasonHoldActive,
		ReasonHoldInactive, ReasonHoldChanged, ReasonHoldRecentRelease, ReasonTokenMint, ReasonTokenExpiry, ReasonCensusOutput, ReasonServerMissing,
		ReasonServerRecentChange, ReasonClosedRecent, ReasonClosedWindow, ReasonServerBuild:
		return true
	default:
		return false
	}
}

type Provenance struct{ RunID, Attempt, Commit string }

// Hub is the hub that a census read: the namespace and the name of its StatefulSet, and which object of
// that name it was, at which generation.
type Hub struct {
	Namespace   string `json:"namespace"`
	StatefulSet string `json:"statefulSet"`
	UID         string `json:"uid"`
	Generation  int64  `json:"generation"`
}

func (h Hub) String() string { return h.Namespace + "/" + h.StatefulSet }

type Reading struct {
	Hub                Hub             `json:"hub,omitzero"`
	StartedAt          string          `json:"startedAt"`
	FinishedAt         string          `json:"finishedAt"`
	GuardLookbackNanos string          `json:"guardLookbackNanos"`
	Servers            []ServerReading `json:"servers"`
	Hold               *HoldReading    `json:"hold,omitempty"`
}
type ServerReading struct {
	Name         string        `json:"name"`
	ID           string        `json:"id"`
	VarzBefore   *Varz         `json:"varzBefore"`
	VarzAfter    *Varz         `json:"varzAfter"`
	Healthz      Health        `json:"healthz"`
	ClosedWindow ClosedWindow  `json:"closedWindow"`
	Connections  []Connection  `json:"connections"`
	Login        *LoginReading `json:"login,omitempty"`
}
type Varz struct {
	Version        string `json:"version"`
	GitCommit      string `json:"gitCommit"`
	Now            string `json:"now"`
	Start          string `json:"start"`
	ConfigLoadTime string `json:"configLoadTime"`
	ConfigDigest   string `json:"configDigest"`
}
type Health struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}
type ClosedWindow struct {
	Complete bool   `json:"complete"`
	Since    string `json:"since"`
}
type Connection struct {
	CID            string          `json:"cid"`
	State          string          `json:"state"`
	AuthorizedUser string          `json:"authorizedUser"`
	Class          ConnectionClass `json:"class"`
	Kind           string          `json:"kind"`
	User           string          `json:"user"`
	Lang           string          `json:"lang"`
	Type           string          `json:"type"`
	Start          string          `json:"start"`
	Stop           string          `json:"stop"`
	Reason         string          `json:"reason"`
	LoginLevel     *int            `json:"loginLevel,omitempty"`
	Named          bool            `json:"named,omitempty"`
}
