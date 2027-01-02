package tmux

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (l *launcherPaneRig) ompSpec(issue string, role claim.Role) runtime.SpawnSpec {
	spec := l.agentSpecOf(issue, role)
	spec.Backend, spec.AgentProgram = runtime.BackendOmp, shimwire.AgentProgramOhMyPi
	return spec
}

// give gives a message to the agent below the launcher of loc, as the program beside the agent does.
func give(t *testing.T, loc runtime.Locator, program, conversation, message, text string) launcherwire.TurnStarted {
	t.Helper()
	agent := descendant(t, panePid(t, loc), filepath.Base(program))
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "unix", procEnviron(t, agent)[launcherwire.SocketVariable])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	request, err := json.Marshal(launcherwire.TurnRequest{
		ID: "request-" + message, Conversation: conversation, Message: message, Blocks: []acp.ContentBlock{acp.TextBlock(text)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(append(request, '\n')); err != nil {
		t.Fatal(err)
	}
	if deadline, set := testwait.Context(t).Deadline(); set {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("the answer to message %s: %v", message, err)
	}
	answer, err := launcherwire.DecodeTurnAnswer(line)
	if err != nil {
		t.Fatal(err)
	}
	started, ok := answer.(launcherwire.TurnStarted)
	if !ok {
		t.Fatalf("the launcher answered message %s with %s, want a turn", message, line)
	}
	return started
}

// ompPaneRig is a launcherPaneRig whose panes run Oh My Pi itself, in one home with one profile, on a model that
// answers by rules.
type ompPaneRig struct {
	*launcherPaneRig
	omp, agentDir string
	model         *modelfake.Fake
}

func newOMPPaneRig(t *testing.T, rules ...modelfake.Rule) *ompPaneRig {
	t.Helper()
	l := &ompPaneRig{launcherPaneRig: newLauncherPaneRig(t), omp: testbin.OMP(t), model: modelfake.Start(t, modelfake.Options{})}
	home := filepath.Join(l.dir, "home")
	l.agentDir = filepath.Join(home, ".omp", "profiles", "legion", "agent")
	testbin.OMPHome(t, l.omp, home)
	untitled := modelfake.Rule{Match: func(r modelfake.Request) bool { return len(r.Tools) == 0 }, Turn: modelfake.Turn{Text: "a title"}}
	l.model.Script(append([]modelfake.Rule{untitled}, rules...)...)
	testbin.WriteOMPFakeModel(t, home, l.model.BaseURL(modelfake.Chat, ""), "modelRoles:\n  default: "+testbin.OMPFakeModel+"\n")
	elsewhere := "http://" + testport.Refused(t)
	l.environ = append(l.environ, "OMP_PROFILE=legion", "AWS_EC2_METADATA_DISABLED=true", "HTTP_PROXY="+elsewhere, "HTTPS_PROXY="+elsewhere, "NO_PROXY=127.0.0.1")
	installer := filepath.Join(l.dir, "activate-role")
	if err := execfile.Write(installer, []byte(ompSkillInstaller), 0o700); err != nil {
		t.Fatal(err)
	}
	l.adjust = append(l.adjust, func(o *Options) {
		o.Launchers[runtime.BackendOmp] = NewOmpAgentLauncher(nil, shellprefix.Word(l.omp), l.omp, installer)
	})
	l.restart(t)
	return l
}

// ompSkillInstaller stands for activate-role: it gives each role a skill and a task agent that name the role.
const ompSkillInstaller = `#!/bin/sh
set -e
[ "$1 $3 $4 $5" = "--role --host omp --target" ]
agents=$(dirname "$6")/agents
mkdir -p "$6/$2-notes" "$agents"
printf -- '---\nname: %s-notes\ndescription: skill made for the %s\n---\nRead them.\n' "$2" "$2" >"$6/$2-notes/SKILL.md"
printf -- '---\nname: %s-helper\ndescription: helper made for the %s\n---\nHelp.\n' "$2" "$2" >"$agents/$2-helper.md"
`

// The roles of one person share the home of Oh My Pi. Each gets the skills and the task agents of its own role and
// none of the other's, a skill of the role stands in for one of the same name in the home, and the home stays as it is.
func TestRealTmuxEachOhMyPiPaneHasTheSkillsAndTaskAgentsOfItsOwnRole(t *testing.T) {
	t.Parallel()
	l := newOMPPaneRig(t, modelfake.Rule{Contains: []string{"Begin as the"}, Turn: modelfake.Turn{Text: "begun"}})
	ctx := testwait.Context(t)
	for _, name := range []string{"tester-notes", "own-notes"} {
		path := filepath.Join(l.agentDir, "skills", name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: "+name+" of the person\n---\nRead them.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	roles := []claim.Role{claim.RoleTester, claim.RoleReviewer}
	agents := map[claim.Role]runtime.Locator{}
	conversations := map[claim.Role]string{}
	for _, role := range roles {
		spec := l.ompSpec("LEGION-36", role)
		spec.Model = testbin.OMPFakeModel
		loc, err := l.rt.Spawn(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if conversations[role] = l.conversationOf(t, spec, loc); conversations[role] == "" {
			t.Fatalf("the launcher of the %s ended before it had a conversation", role)
		}
		agents[role] = loc
	}
	for _, role := range roles {
		first := "Begin as the " + string(role) + "."
		give(t, agents[role], l.omp, conversations[role], "m-"+string(role), first)
		asked := testwait.Until(t, "the first request of the "+string(role), func() (string, bool) {
			for _, request := range l.model.Requests() {
				if len(request.Tools) > 0 && strings.Contains(request.Text, first) {
					return string(request.Body), true
				}
			}
			return "", false
		})
		wanted := []string{"own-notes of the person"}
		for _, of := range roles {
			for _, text := range []string{"skill made for the " + string(of), "helper made for the " + string(of)} {
				if of == role {
					wanted = append(wanted, text)
				} else if strings.Contains(asked, text) {
					t.Errorf("the %s was offered %q", role, text)
				}
			}
		}
		for _, text := range wanted {
			if !strings.Contains(asked, text) {
				t.Errorf("the %s was not offered %q", role, text)
			}
		}
		if role == claim.RoleTester && strings.Contains(asked, "tester-notes of the person") {
			t.Error("the tester was offered the skill of the home in place of its role's")
		}
	}
	for directory, want := range map[string][]string{"skills": {"own-notes", "tester-notes"}, "agents": nil} {
		entries, err := os.ReadDir(filepath.Join(l.agentDir, directory))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		if !slices.Equal(names, want) {
			t.Errorf("the home has the %s %q, want %q", directory, names, want)
		}
	}
	for _, loc := range agents {
		if err := l.rt.Stop(ctx, loc); err != nil {
			t.Error(err)
		}
	}
}

// The worker shim's conversation goes on under the launcher, also after the end of the agent. The launcher reads the
// file of the conversation, so it gives no message a second time.
func TestRealTmuxOhMyPiGoesOnUnderTheLauncherWithTheConversationOfTheWorkerShim(t *testing.T) {
	t.Parallel()
	l := newOMPPaneRig(t,
		modelfake.Rule{Contains: []string{"Say one."}, Once: true, Turn: modelfake.Turn{Text: "one-is-said"}},
		modelfake.Rule{Contains: []string{"Say one.", "one-is-said", "Say two."}, Once: true, Turn: modelfake.Turn{Text: "two-is-said"}},
		modelfake.Rule{Contains: []string{"Say one.", "two-is-said", "Say three."}, Once: true, Turn: modelfake.Turn{Text: "three-is-said"}},
	)
	ctx, omp := testwait.Context(t), l.omp

	spec := l.ompSpec("LEGION-34", claim.RoleTester)
	spec.Model = testbin.OMPFakeModel
	if err := os.MkdirAll(l.workspace(spec.Issue), 0o700); err != nil {
		t.Fatal(err)
	}
	shim := exec.CommandContext(ctx, omp, "--model", testbin.OMPFakeModel, "-p", "Say one.")
	shim.Dir, shim.Env = l.workspace(spec.Issue), slices.Concat(l.environ, []string{"TMPDIR=" + l.dir})
	if said, err := shim.CombinedOutput(); err != nil {
		t.Fatalf("the run before the launcher's: %v: %s", err, said)
	}
	sessions := filepath.Join(l.agentDir, "sessions")
	files := testbin.SessionFiles(t, sessions)
	if len(files) != 1 {
		t.Fatalf("the run before the launcher's wrote the conversations %q, want one", files)
	}
	says := func(text string) func() bool {
		return func() bool {
			raw, err := os.ReadFile(files[0])
			return err == nil && strings.Contains(string(raw), text)
		}
	}

	conversation := sessionFileID(filepath.Base(files[0]))
	spec.ResumeSessionFile, spec.ResumeSessionID = files[0], conversation
	first, err := l.rt.Resume(ctx, nil, spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.conversationOf(t, spec, first); got != conversation {
		t.Fatalf("the launcher has the conversation %q, want the worker shim's %s", got, conversation)
	}
	turn := give(t, first, omp, conversation, "m-two", "Say two.")
	testwait.Eventually(t, "the answer to the second message", says("two-is-said"))

	if err := syscall.Kill(descendant(t, panePid(t, first), filepath.Base(omp)), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the end of the launcher", func() bool { return probe(t, l.rt, first).Kind == runtime.Gone })
	next := l.nextRun(spec, 2, shimwire.AgentProgramOhMyPi)
	next.Backend, next.Model, next.ResumeSession = runtime.BackendOmp, testbin.OMPFakeModel, conversation
	l.runs.forget()
	second, err := l.rt.Resume(ctx, &first, next)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.conversationOf(t, spec, second); got != conversation {
		t.Fatalf("the next launcher has the conversation %q, want %s", got, conversation)
	}
	if again := give(t, second, omp, conversation, "m-two", "Say two."); again.Turn != turn.Turn {
		t.Errorf("the repeated message has the turn %+v, want the one of its first run, %+v", again, turn)
	}
	give(t, second, omp, conversation, "m-three", "Say three.")
	testwait.Eventually(t, "the answer to the third message", says("three-is-said"))
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(raw), "two-is-said"); count != 1 {
		t.Errorf("the conversation has %d answers to the message that was given twice, want 1:\n%s", count, raw)
	}
	if now := testbin.SessionFiles(t, sessions); !slices.Equal(now, files) {
		t.Errorf("the conversations are %q, want the one that the worker shim began, %q", now, files)
	}
	if err := l.rt.Stop(ctx, second); err != nil {
		t.Fatal(err)
	}
}

// The scripted agent stands for Oh My Pi and leaves a background job in a session of its own.
func TestRealTmuxAStopEndsOhMyPiAndItsBackgroundWorkWithItsLauncher(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, seen := filepath.Join(l.dir, "program"), filepath.Join(l.dir, "environment")
	script := "#!/bin/sh\nenv >" + shellprefix.Word(seen) + "\nexport CLAUDE_CONFIG_DIR=" + shellprefix.Word(filepath.Join(l.dir, "scripted")) +
		"\nexec " + shellprefix.Word(l.launch.Adapter[0]) + "\n"
	if err := execfile.Write(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	const stateHome = "/home/operator/the-state"
	l.environ = append(l.environ, "XDG_STATE_HOME="+stateHome)
	l.dispatchURL, l.dispatchTokenFile = "http://127.0.0.1:18766", filepath.Join(l.dir, "dispatch-token")
	l.adjust = append(l.adjust, func(o *Options) {
		o.Launchers[runtime.BackendOmp] = NewOmpAgentLauncher(nil, shellprefix.Word(program), self, "/bin/true")
	})
	l.restart(t)
	spec := l.ompSpec("LEGION-35", claim.RoleImplementer)
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	job, lines := l.writer(t, spec)
	if l.conversationOf(t, spec, loc) == "" {
		t.Fatal("the launcher ended before it had a conversation")
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"XDG_STATE_HOME=" + stateHome, "OMP_SESSION_STORAGE=file", "DISPATCH_TOKEN_FILE=" + l.dispatchTokenFile} {
		if !slices.Contains(strings.Split(string(raw), "\n"), want) {
			t.Errorf("the environment of the agent lacks %s", want)
		}
	}
	key := filepath.Join(l.stateDir, "agents", string(spec.Claim), processKeyFile)
	if info, err := os.Stat(key); err != nil || info.Mode().Perm() != 0o600 || !slices.Contains(strings.Split(string(raw), "\n"), shimwire.ProcessKeyFileVariable+"="+key) {
		t.Errorf("the agent's own key is %v (%v), want a file at %s that it is told and that only its user reads", info, err, key)
	}
	l.restart(t)
	if obs := probe(t, l.rt, loc); obs.Kind != runtime.Alive {
		t.Fatalf("after a restart of the daemon the running agent reads %+v, want it alive", obs)
	}
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatal(err)
	}
	l.wantNoWork(t, loc, job, lines)
}
