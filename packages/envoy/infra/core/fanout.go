package core

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	// FanoutSuffix ends the name of every object of fan-out, and the alerts find its Deployment by it.
	FanoutSuffix = "-fanout"

	// FanoutCPU and FanoutMemory are what one replica gets where the operator names nothing else.
	FanoutCPU    = "2"
	FanoutMemory = "8Gi"

	fanoutReplicas      = 2
	fanoutHealthPort    = 8080
	fanoutGraceSeconds  = 35
	fanoutSettleSeconds = 30
)

// FanoutConfig is what an operator says about fan-out. A nil field takes its default.
type FanoutConfig struct {
	Name, Image      string
	Replicas         *int
	CPU, Memory      *string
	InstructionsFrom *string
	QuietCopies      *int
	SourceCheck      bool
}

// FanoutWorkload is fan-out as a setup runs it. The values of a safe rollout and stop stand here and
// not in a setup, so that no two setups can differ in them.
type FanoutWorkload struct {
	Name, Image string
	Replicas    int

	// CPU and Memory are both the request and the limit of a replica.
	CPU, Memory string

	HealthPort int

	// GraceSeconds leaves the program the time of its own stop, after which another replica takes the slices at once.
	GraceSeconds int

	// SettleSeconds is how long a new replica has to be ready before it counts, because the program can
	// end by itself in its first seconds where it can take no slice.
	SettleSeconds int

	// MaxUnavailable is 0, so that a build that never gets ready replaces no replica that works.
	MaxUnavailable, MaxSurge int

	instructionsFrom string
	quietCopies      int
	sourceCheck      bool
}

// Workload checks the config and fills in its defaults.
func (c FanoutConfig) Workload() (FanoutWorkload, error) {
	w := FanoutWorkload{
		Name: c.Name + FanoutSuffix, Image: c.Image,
		Replicas: fanoutReplicas, CPU: FanoutCPU, Memory: FanoutMemory,
		HealthPort: fanoutHealthPort, GraceSeconds: fanoutGraceSeconds, SettleSeconds: fanoutSettleSeconds,
		MaxUnavailable: 0, MaxSurge: 1, sourceCheck: c.SourceCheck,
	}
	if c.Replicas != nil {
		if *c.Replicas < 1 || *c.Replicas > native.FanoutSlices {
			return FanoutWorkload{}, InputErrorf("replicas", "replicas %d must be between 1 and %d: fan-out has %d slices, and a replica without one copies nothing",
				*c.Replicas, native.FanoutSlices, native.FanoutSlices)
		}
		w.Replicas = *c.Replicas
	}
	if c.CPU != nil {
		w.CPU = *c.CPU
	}
	if c.Memory != nil {
		w.Memory = *c.Memory
	}
	if c.InstructionsFrom != nil {
		if bus.HoldsSeed(*c.InstructionsFrom) {
			return FanoutWorkload{}, InputErrorf("instructionsFrom", "%w", SeedRefusal("instructionsFrom"))
		}
		if _, err := time.Parse(time.RFC3339, *c.InstructionsFrom); err != nil {
			return FanoutWorkload{}, InputErrorf("instructionsFrom", "instructionsFrom %q must be one RFC 3339 time, such as 2030-01-31T09:00:00Z; leave it unset to copy no instruction", *c.InstructionsFrom)
		}
		w.instructionsFrom = *c.InstructionsFrom
	}
	if c.QuietCopies != nil {
		if *c.QuietCopies < 1 || *c.QuietCopies > math.MaxInt32 {
			return FanoutWorkload{}, InputErrorf("quietCopies", "quietCopies %d must be between 1 and %d", *c.QuietCopies, math.MaxInt32)
		}
		w.quietCopies = *c.QuietCopies
	}
	return w, nil
}

// Env is the settings of a replica. natsURLs names the servers of the log and nativeURLs those of the
// mailboxes, and an empty nativeURLs leaves the mailboxes on the servers of the log.
func (w FanoutWorkload) Env(natsURLs, nativeURLs []string, tokenFile string) ([]string, error) {
	if len(natsURLs) == 0 {
		return nil, InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	if err := CheckTokenURLs("natsUrls", natsURLs); err != nil {
		return nil, err
	}
	if err := CheckTokenURLs("nativeNatsUrls", nativeURLs); err != nil {
		return nil, err
	}
	env := []string{"NATS_URLS=" + strings.Join(natsURLs, ",")}
	if len(nativeURLs) > 0 {
		env = append(env, "NATIVE_NATS_URLS="+strings.Join(nativeURLs, ","))
	}
	env = append(env, "ENVOY_FANOUT_NATS_TOKEN_FILE="+tokenFile, "ENVOY_FANOUT_HEALTH_PORT="+strconv.Itoa(w.HealthPort))
	if w.instructionsFrom != "" {
		env = append(env, "ENVOY_FANOUT_INSTRUCTIONS_FROM="+w.instructionsFrom)
	}
	if w.quietCopies > 0 {
		env = append(env, "ENVOY_FANOUT_QUIET_COPIES="+strconv.Itoa(w.quietCopies))
	}
	if w.sourceCheck {
		env = append(env, "ENVOY_FANOUT_SOURCE_CHECK=true")
	}
	return env, nil
}

// CheckTokenURLs checks the hub's addresses of a service that signs in with its own token alone, and refuses an
// address that holds a credential.
func CheckTokenURLs(input string, urls []string) error {
	for i, server := range urls {
		at := fmt.Sprintf("%s[%d]", input, i)
		switch {
		case bus.HoldsSeed(server):
			return InputErrorf(input, "%w", SeedRefusal(at))
		case server == "":
			return InputErrorf(input, "%s is empty", at)
		case strings.ContainsFunc(server, unicode.IsSpace) || strings.ContainsFunc(server, unicode.IsControl):
			return InputErrorf(input, "%s holds whitespace or a control character (not echoed)", at)
		case strings.Contains(server, "@"):
			return InputErrorf(input, "%s holds a credential (not echoed), and the service signs in with its own token alone", at)
		case strings.Contains(server, ","):
			return InputErrorf(input, "%s: %s", at, natsurl.CommaReason)
		}
	}
	if _, position, reason := natsurl.CheckEntries(urls); reason != "" {
		return InputErrorf(input, "%s[%d]: %s", input, position-1, reason)
	}
	return nil
}
