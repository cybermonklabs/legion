package cipherclient

import internal "github.com/sjawhar/envoy/internal/cipherclient"

type (
	PodKeeper       = internal.PodKeeper
	PodKeeperConfig = internal.PodKeeperConfig
)

// The files of a pod's directory that hold its key and its enrollment id, as agent-secrets enroll
// --pod and a PodKeeper write them.
const (
	PodKeyFile        = internal.PodKeyFile
	PodEnrollmentFile = internal.PodEnrollmentFile
)

// NewPodKeeper is a keeper of the pod's own enrollment at the broker: Start enrols the pod and
// keeps the enrollment alive, EnrollmentID names it, and Wait returns once the keeper stops.
func NewPodKeeper(cfg PodKeeperConfig) (*PodKeeper, error) { return internal.NewPodKeeper(cfg) }
