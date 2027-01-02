package cipherclient

import internal "github.com/sjawhar/envoy/internal/cipherclient"

type (
	PodKeeper       = internal.PodKeeper
	PodKeeperConfig = internal.PodKeeperConfig
	// PodEnrolError is the enrolment's failure that Start answers, and Wait after it, with the
	// line the keeper logged.
	PodEnrolError = internal.PodEnrolError
	// PodRenewalRefused is the broker's refusal of a renewal for good, which Wait answers, and
	// BrokerAnswer what it reads of that refusal.
	PodRenewalRefused = internal.PodRenewalRefused
	BrokerAnswer      = internal.BrokerAnswer
)

// ErrNoPodLock is what Start answers on a platform with no flock, where nothing serializes the
// enrolments of a pod's directory.
var ErrNoPodLock = internal.ErrNoPodLock

// The files of a pod's directory that hold its key and its enrollment id, as agent-secrets enroll
// --pod and a PodKeeper write them.
const (
	PodKeyFile        = internal.PodKeyFile
	PodEnrollmentFile = internal.PodEnrollmentFile
)

// NewPodKeeper is a keeper of the pod's own enrollment at the broker: Start enrols the pod and
// keeps the enrollment alive, EnrollmentID names it, Lease answers it and its lease's end only
// while the keeper holds a live lease, Key is the key it enrols, which signs for that lease
// whatever PodKeyFile holds by then, and Wait returns once the keeper stops. Callers tell
// Start's and Wait's failures apart with errors.As on *PodEnrolError and *PodRenewalRefused, and
// errors.Is on ErrNoPodLock and the context's error.
func NewPodKeeper(cfg PodKeeperConfig) (*PodKeeper, error) { return internal.NewPodKeeper(cfg) }
