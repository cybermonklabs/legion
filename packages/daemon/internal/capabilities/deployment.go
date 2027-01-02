package capabilities

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

type Deployment struct {
	Decided map[Name]string
	Runtime string
	// AgentSecretsBroker is the origin of the agent-secrets broker that the deployment gives its
	// actors, or "" where it gives none.
	AgentSecretsBroker string
	Probed             bool
	ModelFallback      string
	Sessions           []Session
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
		case d.AgentSecretsBroker == "":
			return false, SourceConfiguration, "the deployment names no agent-secrets broker for its actors (runtime.actors.egress.cipher_api)"
		default:
			return true, SourceConfiguration, "each actor is given the agent-secrets broker at " + d.AgentSecretsBroker + " (runtime.actors.egress.cipher_api)"
		}
	case ModelFallback:
		where, reader := "the worker image's Oh My Pi settings (read by the probe)", "no probe has reported"
		if tmux {
			where, reader = "the host's Oh My Pi settings (read by the plugin gate)", "the plugin gate could not read"
		}
		switch d.ModelFallback {
		case bootprobe.ModelFallbackOn:
			return true, SourceBoot, "retry.modelFallback is true under " + where
		case bootprobe.ModelFallbackOff:
			return false, SourceBoot, "retry.modelFallback is false under " + where
		case bootprobe.ModelFallbackUnread:
			return false, SourceBoot, "not read: the probe could not read retry.modelFallback under the worker image's Oh My Pi settings (the probe's log says why)"
		default:
			return false, SourceBoot, "not read: " + reader + " retry.modelFallback"
		}
	case ResourceLimits:
		if tmux {
			return false, SourceConfiguration, "the tmux runtime sets no requests or limits on a pane"
		}
		return false, SourceConfiguration, "Legion's configuration gives an actor no CPU or memory requests or limits"
	}
	return false, "", "no measurement"
}
