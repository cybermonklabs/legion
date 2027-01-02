package claim

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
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

// RetroTaskPrefix starts the key of each retro that is a task in Dispatch.
const RetroTaskPrefix = "generated/retro/"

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
