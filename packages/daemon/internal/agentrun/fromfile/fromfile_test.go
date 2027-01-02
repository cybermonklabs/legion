package fromfile_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/acpclient"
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

func TestTheSkillsOfAFileCanNameAnEmptyVariableOfIt(t *testing.T) {
	t.Parallel()
	of := settings()
	of.File.Environment["HELPER_PREFIX"] = ""
	of.File.Skills = "$HELPER_PREFIX/opt/skills"
	if _, directory := prepare(t, of).Skills(); directory != "/opt/skills" {
		t.Errorf("the skills go to %s, want /opt/skills", directory)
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
			of, id := onVolume(t), tc.id
			if id != "" {
				id = knownAs(t, of, tc.id)
			}
			of.Model = tc.model
			program := prepare(t, of)
			_, err := program.Open(t.Context(), connect(t, program, agent), id)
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
	for name, known := range map[string]bool{"nor does the volume of the role": false, "which the volume of the role names": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
			of, id := onVolume(t), conversation
			if known {
				id = knownAs(t, of, conversation)
			}
			program := prepare(t, of)
			if _, err := program.Open(t.Context(), connect(t, program, agent), id); !errors.Is(err, agentrun.ErrConversationGone) {
				t.Errorf("Open = %v, want ErrConversationGone", err)
			}
			if again := knownAs(t, of, conversation); again == id {
				t.Errorf("a new conversation that the program calls %s is the gone one, %s", conversation, again)
			}
		})
	}
}

func TestLegionKnowsAConversationByAnIDOfItsOwn(t *testing.T) {
	t.Parallel()
	const theirs = "20270102_1"
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(theirs, "an old message")
	of := onVolume(t)
	ours := knownAs(t, of, theirs)
	if err := uuid.Validate(ours); err != nil {
		t.Fatalf("Legion knows the conversation %s as %q: %v", theirs, ours, err)
	}
	program := prepare(t, of)
	session, err := program.Open(t.Context(), connect(t, program, agent), ours)
	if err != nil {
		t.Fatal(err)
	}
	if string(session.ID()) != ours {
		t.Errorf("the open conversation is %s, want %s", session.ID(), ours)
	}
	if _, err := session.Prompt(t.Context(), acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("Go on.")}}); err != nil {
		t.Fatal(err)
	}
	named := map[string][]string{}
	for _, request := range agent.Requests() {
		var asked struct {
			Session string `json:"sessionId"`
		}
		if err := json.Unmarshal(request.Params, &asked); err != nil {
			t.Fatal(err)
		}
		if asked.Session != "" {
			named[request.Method] = append(named[request.Method], asked.Session)
		}
	}
	for _, method := range []string{acp.AgentMethodSessionLoad, acp.AgentMethodSessionPrompt} {
		if !slices.Equal(named[method], []string{theirs}) {
			t.Errorf("%s named %q, want the program's own ID %s", method, named[method], theirs)
		}
	}
}

func onVolume(t *testing.T) fromfile.Settings {
	t.Helper()
	of := settings()
	of.Environment = []string{"PATH=/usr/bin", "XDG_STATE_HOME=" + t.TempDir()}
	return of
}

func knownAs(t *testing.T, of fromfile.Settings, theirs string) string {
	t.Helper()
	process := prepare(t, of).Translate(&said{Reader: strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"sessionId":"` + theirs + `"}}` + "\n")})
	line, err := bufio.NewReader(process).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Result struct {
			Session string `json:"sessionId"`
		} `json:"result"`
	}
	if err := json.Unmarshal(line, &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Result.Session
}

type said struct {
	agentrun.Process
	io.Reader
}

func (s *said) Read(into []byte) (int, error) { return s.Reader.Read(into) }

type piped struct{ net.Conn }

func (piped) Wait() error { return nil }

func (piped) End(context.Context) error { return nil }

func connect(t *testing.T, program *fromfile.Program, agent *agentruntest.Agent) *acpclient.Conn {
	t.Helper()
	near, far := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = agent.Serve(far)
	}()
	conn, err := acpclient.Connect(t.Context(), program.Translate(piped{near}), acpclient.Options{
		Client: acp.Implementation{Name: "legion", Version: "1"}, Handler: agentruntest.Deaf{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = far.Close()
		<-done
	})
	return conn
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
