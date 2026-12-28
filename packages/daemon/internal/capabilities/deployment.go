package capabilities

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
)

type Deployment struct {
	Decided             map[Name]string
	Runtime             string
	Probed              bool
	SecretsLogin        string
	UnreservedPods      []Pod
	BurstablePods       []Pod
	ModelFallback       string
	ProbeCapacityWaits  int
	ProbeCapacityReason string
	Sessions            []Session
	Caches              []Cache
}

type Cache struct {
	Repo               string
	Claim              string
	Read               bool
	Reported           bool
	VolumeBytes        uint64
	AvailableBytes     uint64
	VolumeError        string
	Bytes              int64
	FetchOutOfSpaceAt  time.Time
	RepackOutOfSpaceAt time.Time
}

const (
	StatusPresent    = "present"
	StatusMissing    = "missing"
	StatusReported   = "reported"
	StatusWithheld   = "withheld"
	StatusUnchecked  = "unchecked"
	StatusUnanswered = "unanswered"
	StatusDecided    = "decided"
	StatusOpen       = "open"
)

type Source string

const (
	SourceConfiguration Source = "configuration"
	SourceBoot          Source = "boot"
	SourceCaches        Source = "caches"
)

type State struct {
	Name       Name
	Status     string
	Detail     string
	Decision   string
	ConfigLine string
	Source     Source
}

func (s State) String() string {
	return fmt.Sprintf("probe-image: capability %s: %s (%s)", s.Name, s.Status, s.Detail)
}

func (s State) OpenLine() string {
	if s.ConfigLine == "" {
		return fmt.Sprintf("capability %s is open: %s", s.Name, s.Detail)
	}
	return fmt.Sprintf("capability %s is open: %s; to record a decision, add to legion.yaml: %s", s.Name, s.Detail, s.ConfigLine)
}

func (d Deployment) Report() []State {
	return render(context.Background(), renderer{image: d.image, live: d.live, deployment: d.deployment})
}

func (d Deployment) Open() []Name {
	var open []Name
	for _, state := range d.openStates() {
		open = append(open, state.Name)
	}
	return open
}

func (d Deployment) OpenFromConfiguration() []State {
	var open []State
	for _, state := range d.openStates() {
		if state.Source == SourceConfiguration {
			open = append(open, state)
		}
	}
	return open
}

func (d Deployment) Log(log *slog.Logger) {
	for _, state := range d.openStates() {
		log.Warn(state.OpenLine(), "capability", string(state.Name), "detail", state.Detail, "configLine", state.ConfigLine, "source", string(state.Source))
	}
}

func (d Deployment) openStates() []State {
	var open []State
	for _, state := range d.Report() {
		if state.Status == StatusOpen {
			open = append(open, state)
		}
	}
	return open
}

func (d Deployment) image(row Capability) State {
	switch {
	case d.Probed:
		return State{Name: row.Name, Status: StatusPresent, Detail: "checked by the daemon's probe of the worker image, which passed"}
	case d.Runtime == "tmux":
		return State{Name: row.Name, Status: StatusUnchecked, Detail: "the tmux runtime runs the host's tools, which no probe checks"}
	default:
		return State{Name: row.Name, Status: StatusUnchecked, Detail: "no probe has reported yet"}
	}
}

func (d Deployment) live(row Capability) State {
	state := State{Name: row.Name}
	var named []string
	failed, proved, latest := 0, 0, -1
	for i, session := range d.Sessions {
		measured, ok := session.row(row.Name)
		switch {
		case !ok:
			continue
		case !measured.OK:
			if failed++; failed <= maxFailingNamed {
				named = append(named, session.label()+": "+measured.Detail)
			}
			continue
		}
		proved++
		if latest < 0 || session.Report.MeasuredAt.After(d.Sessions[latest].Report.MeasuredAt) {
			latest = i
		}
	}
	switch {
	case failed > 0:
		state.Status, state.Detail = StatusOpen, strings.Join(named, "; ")
		if more := failed - len(named); more > 0 {
			state.Detail += fmt.Sprintf(" +%d more", more)
		}
	case proved > 0:
		session := d.Sessions[latest]
		measured, _ := session.row(row.Name)
		state.Status = StatusPresent
		state.Detail = fmt.Sprintf("proved by %d live session(s); latest %s measured %s: %s",
			proved, session.label(), session.Report.MeasuredAt.Format(time.RFC3339), measured.Detail)
	default:
		state.Status, state.Detail = StatusUnchecked, "no session has reported yet ("+row.Citation+"): "+row.Summary
	}
	return state
}

const maxFailingNamed = 3

func (s Session) row(name Name) (Row, bool) {
	for _, row := range s.Report.Rows {
		if row.Name == name {
			return row, true
		}
	}
	return Row{}, false
}

func (s Session) label() string {
	return fmt.Sprintf("%s (%s, %s)", s.Report.Locator.Label(), s.Role, s.Issue)
}

func withheldDetail(row Capability) string { return row.Citation + ": " + row.Summary }

func (d Deployment) deployment(row Capability) State {
	satisfied, source, detail := d.measure(row.Name)
	state := State{Name: row.Name, Detail: detail, Source: source}
	switch {
	case satisfied:
		state.Status = StatusPresent
	case d.Decided[row.Name] != "":
		state.Status, state.Decision = StatusDecided, d.Decided[row.Name]
	default:
		state.Status, state.ConfigLine = StatusOpen, configLine(row.Name)
	}
	return state
}

func configLine(name Name) string {
	return fmt.Sprintf("capabilities.decided.%s: \"<reason>\"", name)
}

func (d Deployment) measure(name Name) (bool, Source, string) {
	tmux := d.Runtime == "tmux"
	switch name {
	case Secrets:
		switch {
		case tmux:
			return false, SourceConfiguration, "the tmux runtime enrolls no process with the secrets broker"
		case d.SecretsLogin == "issued":
			return true, SourceBoot, "every pod is enrolled with the agent-secrets broker runtime.kubernetes.agent_secrets names, and the daemon's login is issued"
		case d.SecretsLogin == "":
			return false, SourceBoot, "the agent-secrets login has not run: the daemon's boot measures it"
		default:
			return false, SourceBoot, fmt.Sprintf("the agent-secrets login is %s, not issued", d.SecretsLogin)
		}
	case ModelFallback:
		where, reader := "the pod's Oh My Pi settings (read by the probe)", "no probe has reported"
		if tmux {
			where, reader = "the host's Oh My Pi settings (read by the plugin gate)", "the plugin gate could not read"
		}
		switch d.ModelFallback {
		case bootprobe.ModelFallbackOn:
			return true, SourceBoot, "retry.modelFallback is true under " + where
		case bootprobe.ModelFallbackOff:
			return false, SourceBoot, "retry.modelFallback is false under " + where
		case bootprobe.ModelFallbackUnread:
			return false, SourceBoot, "not read: the probe could not read retry.modelFallback under the pod's Oh My Pi settings (the probe pod's log says why)"
		default:
			return false, SourceBoot, "not read: " + reader + " retry.modelFallback"
		}
	case ResourceLimits:
		switch {
		case tmux:
			return false, SourceConfiguration, "the tmux runtime sets no requests or limits on a pane"
		case len(d.UnreservedPods) > 0:
			return false, SourceConfiguration, "no CPU and memory requests and limits under runtime.kubernetes.resources for " + joinPods(d.UnreservedPods)
		case len(d.BurstablePods) == 0:
			return true, SourceConfiguration, "every pod has CPU and memory requests and limits under runtime.kubernetes.resources, each request equal to its limit, so every pod is Guaranteed"
		default:
			return true, SourceConfiguration, "every pod has CPU and memory requests and limits under runtime.kubernetes.resources; " + d.BurstableLine()
		}
	case PoolCapacity:
		switch {
		case tmux:
			return true, SourceConfiguration, "the tmux runtime runs no probe pod"
		case d.ProbeCapacityWaits == 0:
			return true, SourceBoot, "the image probe pod scheduled at its first attempt"
		default:
			return false, SourceBoot, fmt.Sprintf("the image probe pod was Unschedulable %d time(s) at boot before it scheduled: %s; the pool had no room for its 500m / 1Gi reservation",
				d.ProbeCapacityWaits, d.ProbeCapacityReason)
		}
	case RepositoryCacheRoom:
		satisfied, detail := d.cacheRoom()
		return satisfied, SourceCaches, detail
	}
	return false, "", "no measurement"
}

func (d Deployment) cacheRoom() (bool, string) {
	if d.Runtime == "tmux" {
		return true, "the tmux runtime runs no repository cache"
	}
	if len(d.Caches) == 0 {
		return true, "no repository cache is running"
	}
	var failing []string
	read, silent, unread := 0, 0, 0
	for _, cache := range d.Caches {
		switch {
		case !cache.Read:
			unread++
			continue
		case !cache.Reported:
			silent++
		}
		read++
		if !cache.FetchOutOfSpaceAt.IsZero() || !cache.RepackOutOfSpaceAt.IsZero() {
			failing = append(failing, cache.outOfRoom())
		}
	}
	if len(failing) > 0 {
		return false, fmt.Sprintf("%d of %d repository caches ran out of room: %s. Room comes from growing the cache's claim in place and raising runtime.kubernetes.repository_cache.volume",
			len(failing), len(d.Caches), strings.Join(failing, ". "))
	}
	counts := []string{counted(read, "cache read", "caches read")}
	if silent > 0 {
		counts = append(counts, counted(silent, "sends no room figures", "send no room figures"))
	}
	if unread > 0 {
		counts = append(counts, fmt.Sprintf("%d unread", unread))
	}
	return true, "no repository cache reports a failure for lack of space (" + strings.Join(counts, ", ") + ")"
}

func (c Cache) outOfRoom() string {
	volume := fmt.Sprintf("on a %s volume (claim %s) with %s available", gib(float64(c.VolumeBytes)), c.Claim, gib(float64(c.AvailableBytes)))
	if c.VolumeError != "" {
		volume = fmt.Sprintf("on a volume (claim %s) whose room it could not read (%s)", c.Claim, cleanDetail(c.VolumeError))
	}
	var steps []string
	for _, step := range []struct {
		name string
		at   time.Time
	}{{"fetch", c.FetchOutOfSpaceAt}, {"repack", c.RepackOutOfSpaceAt}} {
		if !step.at.IsZero() {
			steps = append(steps, "its "+step.name+" failed for lack of space at "+step.at.UTC().Format(time.RFC3339))
		}
	}
	return fmt.Sprintf("%s %s, its clone %s; %s", c.Repo, volume, gib(float64(c.Bytes)), strings.Join(steps, " and "))
}

func gib(bytes float64) string { return fmt.Sprintf("%.1f GiB", bytes/(1<<30)) }

func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

type Pod string

const (
	PodIssue      Pod = "the issue pod"
	PodController Pod = "the controller's pod"
)

func (d Deployment) BurstableLine() string {
	if len(d.BurstablePods) == 0 {
		return ""
	}
	line := "Burstable (a request below the limit): " + joinPods(d.BurstablePods) + "; every other pod is Guaranteed"
	if slices.Contains(d.BurstablePods, PodIssue) {
		line += ". A Burstable issue pod also asks GKE Autopilot for no extended run time: it carries no cluster-autoscaler.kubernetes.io/safe-to-evict annotation, so it shares a node instead of holding one of its own"
	}
	return line
}

func joinPods(pods []Pod) string {
	names := make([]string, len(pods))
	for i, pod := range pods {
		names[i] = string(pod)
	}
	return strings.Join(names, " and ")
}
