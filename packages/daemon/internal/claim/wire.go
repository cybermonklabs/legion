package claim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

type RegisterRequest struct {
	BootToken      string `json:"bootToken"`
	SessionID      string `json:"sessionId"`
	OmpSessionFile string `json:"ompSessionFile,omitempty"`
	AgentID        string `json:"agentId"`
	PluginContract int    `json:"pluginContract"`
}

type RegisterResponse struct {
	ClaimToken   Token    `json:"claimToken"`
	Tree         string   `json:"tree"`
	Issue        string   `json:"issue"`
	Role         Role     `json:"role"`
	Generation   uint64   `json:"generation"`
	Secret       string   `json:"secret"`
	PromptAgents []string `json:"promptAgents"`
	Replaces     string   `json:"replaces,omitempty"`
}

type ReadyRequest struct {
	ClaimToken   Token             `json:"claimToken"`
	SessionID    string            `json:"sessionId"`
	Secret       string            `json:"secret"`
	Generation   uint64            `json:"generation"`
	Capabilities *CapabilityReport `json:"capabilities,omitempty"`
}

type CapabilityReport struct {
	MeasuredAt time.Time       `json:"measuredAt"`
	ElapsedMs  int             `json:"elapsedMs"`
	Rows       []CapabilityRow `json:"rows"`
}

type CapabilityRow struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type ReadyForUpdateRequest struct {
	ClaimToken Token  `json:"claimToken"`
	SessionID  string `json:"sessionId"`
	Secret     string `json:"secret"`
	Generation uint64 `json:"generation"`
	Round      string `json:"round"`
	Head       string `json:"head,omitempty"`
}

type ExitRequest struct {
	ClaimToken Token  `json:"claimToken"`
	SessionID  string `json:"sessionId"`
	Secret     string `json:"secret"`
	Generation uint64 `json:"generation"`
	Reason     string `json:"reason"`
}

const (
	TurnClean   = "clean"
	TurnRefused = "refused"
)

const TurnCodeCyberPolicy = fault.CyberPolicy

type TurnOutcomeCaller interface{ isTurnOutcomeCaller() }

type AgentCaller struct {
	ClaimToken Token  `json:"claimToken,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	Secret     string `json:"secret,omitempty"`
}

type BootCaller struct {
	BootToken string `json:"bootToken,omitempty"`
}

type TaskLaunch struct {
	Issue   string `json:"issue"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Launch  uint64 `json:"launch"`
}

type TaskLaunchProof struct {
	TeamRun   string `json:"team_run"`
	BindingID string `json:"binding_id"`
}

type TaskDeliveryRequest struct {
	BootCaller
	Generation uint64     `json:"generation"`
	DeliveryID string     `json:"deliveryId"`
	TaskLaunch TaskLaunch `json:"taskLaunch"`
}

func (r TaskDeliveryRequest) Check(ctx context.Context, client *http.Client, daemonURL string) error {
	if daemonURL == "" || r.BootToken == "" || r.Generation == 0 || r.DeliveryID == "" {
		return fmt.Errorf("the daemon's task delivery authority is unavailable")
	}
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(daemonURL, "/")+"/legion/v1/claims/task", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("could not make the request for task delivery")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("the daemon did not answer the task delivery check")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the daemon refused task delivery: %s", response.Status)
	}
	var answer struct {
		DeliveryID string `json:"deliveryId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, response.Body, 8<<10)).Decode(&answer); err != nil || answer.DeliveryID != r.DeliveryID {
		return fmt.Errorf("the daemon did not authorize this task delivery")
	}
	return nil
}

func (AgentCaller) isTurnOutcomeCaller() {}
func (BootCaller) isTurnOutcomeCaller()  {}

func (c AgentCaller) named() bool {
	return c.ClaimToken != "" || c.SessionID != "" || c.Secret != ""
}

func (c BootCaller) named() bool { return c.BootToken != "" }

type TurnOutcomeRequest struct {
	AgentCaller
	BootCaller
	Generation uint64 `json:"generation"`
	Sequence   uint64 `json:"sequence"`
	Outcome    string `json:"outcome"`
	Message    string `json:"message,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Unprompted bool   `json:"unprompted,omitempty"`
	Code       string `json:"code,omitempty"`
	Carried    string `json:"carried,omitempty"`
}

func (r TurnOutcomeRequest) Caller() (TurnOutcomeCaller, bool) {
	if r.AgentCaller.named() == r.BootCaller.named() {
		return nil, false
	}
	if r.BootCaller.named() {
		return r.BootCaller, true
	}
	return r.AgentCaller, true
}

type TurnOutcomeResponse struct {
	RefusedRun int  `json:"refusedRun"`
	Failed     bool `json:"failed"`
}

type ActivityRequest struct {
	ClaimToken           Token             `json:"claimToken,omitempty"`
	SessionID            string            `json:"sessionId,omitempty"`
	Secret               string            `json:"secret,omitempty"`
	BootToken            string            `json:"bootToken,omitempty"`
	Generation           uint64            `json:"generation,omitempty"`
	Activity             SessionActivity   `json:"activity,omitzero"`
	CapacityRefusalCount uint64            `json:"capacityRefusalCount,omitempty"`
	CapacityRefusals     []CapacityRefusal `json:"capacityRefusals,omitzero"`
}

const (
	MaxCapacityRefusals   = 8
	CapacityRefusalWindow = time.Minute
)

type CapacityRefusal struct {
	Ordinal uint64 `json:"ordinal"`
	Status  int    `json:"status"`
	AgeMS   *int64 `json:"ageMs"`
}

type SessionActivity struct {
	At             time.Time      `json:"at"`
	BackgroundWork BackgroundWork `json:"backgroundWork"`
	Phase          PhaseActivity  `json:"phase"`
}

type BackgroundWork struct {
	Running bool     `json:"running"`
	Kinds   []string `json:"kinds"`
}

func (w BackgroundWork) KnownKinds() []string {
	var known []string
	for _, kind := range w.Kinds {
		switch kind {
		case "async-job", "subagent", "claude-background-task":
			known = append(known, kind)
		}
	}
	return known
}

type PhaseActivity struct {
	NextReminderAt *time.Time `json:"nextReminderAt"`
}

type Refusal struct {
	Status  int    `json:"-"`
	Message string `json:"error"`
}

func (r Refusal) Error() string { return r.Message }

const RetiredClaimCode = "CLAIM_RETIRED"

var (
	InvalidBootToken = Refusal{Status: http.StatusForbidden, Message: "Invalid boot token"}
	StaleGeneration  = Refusal{Status: http.StatusConflict, Message: "Stale generation"}
	SameAgentRefusal = Refusal{
		Status:  http.StatusConflict,
		Message: "Worker respawn must resume the same agent session",
	}
	InvalidSecret = Refusal{Status: http.StatusForbidden, Message: "Invalid session secret"}
)

func SessionHeldRefusal(session string) Refusal {
	return Refusal{Status: http.StatusConflict, Message: fmt.Sprintf(
		"session %s is recorded for another claim of this daemon; a claim registers only a session it recorded itself, or one no claim has recorded", session)}
}

const MaxSessionNameBytes = 255

var SessionIDRule = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func SessionNameTooLong(what string, bytes int) Refusal {
	return Refusal{Status: http.StatusBadRequest, Message: fmt.Sprintf(
		"the %s is %d bytes; a session id, and a session file's name, are at most %d bytes", what, bytes, MaxSessionNameBytes)}
}

func SessionFileNotClean(file string) Refusal {
	return Refusal{Status: http.StatusBadRequest, Message: fmt.Sprintf(
		"the session file %q is not a clean path; a session file is the path of the file the agent writes, as filepath.Clean writes it: no `.` part, no `..` part but at the start of a relative path, and no doubled or trailing `/`", file)}
}

func SessionFileOutsideThePanesData(file string, dirs []string) Refusal {
	return Refusal{Status: http.StatusBadRequest, Message: fmt.Sprintf(
		"the session file %q stands under none of the directories this pane keeps its own data in (%s); a pane registers the session file its own agent wrote",
		file, NamedDirs(dirs))}
}

func SessionFileUnnamed(dirs []string) Refusal {
	return Refusal{Status: http.StatusBadRequest, Message: fmt.Sprintf(
		"this registration names no session file; a pane registers the session file its own agent wrote, under %s", NamedDirs(dirs))}
}

func NamedDirs(dirs []string) string {
	if len(dirs) < 2 {
		return strings.Join(dirs, "")
	}
	return strings.Join(dirs[:len(dirs)-1], ", ") + " or " + dirs[len(dirs)-1]
}

func SessionNameUnheldRefusal(what string) Refusal {
	return Refusal{Status: http.StatusConflict, Message: fmt.Sprintf(
		"this claim records a %s this daemon cannot hold, so it takes nothing under it; an operator gives the claim a new session", what)}
}

func HeldNamesCapRefusal(max int) Refusal {
	return Refusal{Status: http.StatusConflict, Message: fmt.Sprintf(
		"this claim holds the most session names one claim may (%d), so it registers no new session: a session it records still resumes, but a new one waits until an operator frees the names of its other sessions (`legion claims release-names`, which the daemon's log names)", max)}
}

func staleContract(got, want int, remedy string) Refusal {
	if got == 0 {
		return Refusal{Status: http.StatusConflict, Message: fmt.Sprintf(
			"pi-legion registered no daemon API contract; this daemon requires %d: %s", want, remedy)}
	}
	return Refusal{Status: http.StatusConflict, Message: fmt.Sprintf(
		"pi-legion speaks daemon API contract %d; this daemon requires %d: %s", got, want, remedy)}
}

func StalePluginContract(got, want int) Refusal {
	return staleContract(got, want, "the daemon is relaunching this process onto the current plugin")
}

func StaleControllerContract(got, want int) Refusal {
	return staleContract(got, want, "run legion controller start with legion and legiond from this daemon's release")
}
