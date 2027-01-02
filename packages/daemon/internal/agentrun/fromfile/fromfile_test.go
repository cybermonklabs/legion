package fromfile_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/fromfile"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func settings() fromfile.Settings {
	return fromfile.Settings{
		Command: []string{"/usr/local/bin/helper", "acp"},
		File: &shimwire.LauncherProgramFile{
			Environment: map[string]string{"HELPER_ROOT": "$XDG_STATE_HOME/helper", "HELPER_PRICE": "5$$"},
			RoleText:    "HELPER_ROLE", Skills: "${HELPER_ROOT}/skills",
		},
		Environment: []string{"PATH=/usr/bin", "XDG_STATE_HOME=/state/implementer"},
		Directory:   "/work",
		Socket:      "/run/agent.sock",
		RoleText:    "/run/role.md",
	}
}

func prepare(t *testing.T, settings fromfile.Settings) *fromfile.Program {
	t.Helper()
	program, err := fromfile.Prepare(settings)
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func TestTheProgramStartsWithWhatItsFileSays(t *testing.T) {
	t.Parallel()
	program := prepare(t, settings())
	command := program.Command()
	if !slices.Equal(command.Argv, []string{"/usr/local/bin/helper", "acp"}) || command.Directory != "/work" {
		t.Errorf("the program starts with %q in %s", command.Argv, command.Directory)
	}
	for name, want := range map[string]string{
		"PATH":                      "/usr/bin",
		"HELPER_ROOT":               "/state/implementer/helper",
		"HELPER_PRICE":              "5$",
		"HELPER_ROLE":               "/run/role.md",
		launcherwire.SocketVariable: "/run/agent.sock",
	} {
		if got := shimwire.EnvValue(command.Environment, name); got != want {
			t.Errorf("the program gets %s=%q, want %q", name, got, want)
		}
	}
	if _, directory := program.Skills(); directory != "/state/implementer/helper/skills" {
		t.Errorf("the skills go to %s, want the directory of the file", directory)
	}
}

func TestAFileThatNamesWhatTheRoleLacksStopsTheStart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*shimwire.LauncherProgramFile)
		want   string
	}{
		"a variable of the environment": {func(f *shimwire.LauncherProgramFile) { f.Environment["HELPER_ROOT"] = "$HELPER_HOME/x" }, "HELPER_HOME"},
		"a variable of the skills":      {func(f *shimwire.LauncherProgramFile) { f.Skills = "$NO_SUCH/skills" }, "NO_SUCH"},
		"skills in no absolute path":    {func(f *shimwire.LauncherProgramFile) { f.Skills = "${HELPER_PRICE}/skills" }, `"5$/skills"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wrong := settings()
			tc.change(wrong.File)
			if _, err := fromfile.Prepare(wrong); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Prepare = %v, want an error that names %s", err, tc.want)
			}
		})
	}
}

const conversation = "01a2c573-8b4a-7872-a8e5-fb75faff5c7a"

func TestTheModelOfTheRoleIsChosenInEachConversation(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id, model string
		settings  map[string]string
		chosen    []string
		want      string
	}{
		"in a new conversation":           {model: "large", settings: map[string]string{"model": "small", "mode": "auto"}, chosen: []string{"model=large"}},
		"in an old conversation":          {id: conversation, model: "large", settings: map[string]string{"model": "small"}, chosen: []string{"model=large"}},
		"not when the program has it":     {model: "large", settings: map[string]string{"model": "large"}},
		"not when the role names none":    {settings: map[string]string{"model": "small"}},
		"and a program without a choice":  {model: "large", settings: map[string]string{"mode": "auto"}, want: "the role names large"},
		"and none is needed without both": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Settings: tc.settings, Unchanged: true}
			if tc.id != "" {
				agent.Put(tc.id, "an old message")
			}
			of := settings()
			of.Model = tc.model
			_, err := prepare(t, of).Open(t.Context(), agentruntest.Connect(t, agent), tc.id)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Open = %v, want an error with %q", err, tc.want)
			}
			var chosen []string
			for _, request := range agent.Requests() {
				var option struct {
					ID    string `json:"configId"`
					Value string `json:"value"`
				}
				if request.Method != acp.AgentMethodSessionSetConfigOption {
					continue
				}
				if err := json.Unmarshal(request.Params, &option); err != nil {
					t.Fatal(err)
				}
				chosen = append(chosen, option.ID+"="+option.Value)
			}
			if !slices.Equal(chosen, tc.chosen) {
				t.Errorf("the program was told to change %q, want %q", chosen, tc.chosen)
			}
		})
	}
}

func TestOpenOfAConversationThatTheProgramDoesNotKnow(t *testing.T) {
	t.Parallel()
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	if _, err := prepare(t, settings()).Open(t.Context(), agentruntest.Connect(t, agent), conversation); !errors.Is(err, agentrun.ErrConversationGone) {
		t.Errorf("Open = %v, want ErrConversationGone", err)
	}
}

func TestEndingOfATurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stop    acp.StopReason
		failure error
		want    launcherwire.EndReason
		code    string
		says    string
		final   bool
	}{
		"the turn completes":    {stop: acp.StopReasonEndTurn, want: launcherwire.EndReasonCompleted},
		"the turn is cancelled": {stop: acp.StopReasonCancelled, want: launcherwire.EndReasonStopped},
		"the model refuses":     {stop: acp.StopReasonRefusal, want: launcherwire.EndReasonFailed, code: journal.CodeModelRefused, final: true},
		"the program answers with an error": {failure: acp.NewRequestError(-32603, "Internal error", "the key is wrong"),
			want: launcherwire.EndReasonFailed, code: "-32603", says: "the key is wrong"},
		"the answer does not come": {failure: errors.New("no answer"), want: launcherwire.EndReasonFailed, says: "no answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := prepare(t, settings()).Ending(acp.PromptResponse{StopReason: tc.stop}, tc.failure)
			final := got.Error.Retryable != nil && !*got.Error.Retryable
			if got.Reason != tc.want || got.Error.Code != tc.code || !strings.Contains(got.Error.Message, tc.says) || final != tc.final {
				t.Errorf("Ending = %+v, want %s with the code %q, the words %q and no new try: %t", got, tc.want, tc.code, tc.says, tc.final)
			}
		})
	}
}
