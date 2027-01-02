package actors

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// launchSource is one name or text that a launch holds: where the reader found it, the name it has
// there (a variable, a file, a header, a field), and its text.
type launchSource struct {
	where, name, text string
}

// The parts of a launch that the reader must read at least one of, or it cannot pass.
const (
	readActor     = "the actor"
	readTemplate  = "its template"
	readDisk      = "its volume, share and metadata"
	readPolicy    = "its egress policy"
	readAdoption  = "its adoption frames"
	readRoleStart = "its role-start frames"
)

// launchSources is every credential-source name and text of one actor's launch: the actor that
// Agent Substrate holds (its template's name, its worker pool, its volumes), the template that the
// fake Agent Substrate server holds for it, each file in the actor's volume, share and metadata
// directories, each header of its egress policy, each adoption frame the daemon sent the actor's
// launcher, and each role-start frame the daemon sent the role launchers of claims. read counts
// what it read of each part.
func (g *rig) launchSources(owner Owner, claims []claim.Token) (sources []launchSource, read map[string]int) {
	g.t.Helper()
	read = map[string]int{}
	add := func(part, where, name, text string) {
		read[part]++
		sources = append(sources, launchSource{where: where, name: name, text: text})
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	actor, err := g.client.GetActor(g.ctx, ref)
	if err != nil {
		g.t.Fatalf("read the actor %s: %v", owner.Name, err)
	}
	add(readActor, "the actor "+actor.Name, "template", actor.Template)
	add(readActor, "the actor "+actor.Name, "worker pool", actor.WorkerPool)
	for _, volume := range actor.Volumes {
		add(readActor, "the actor "+actor.Name, "volume", volume)
	}
	if template, ok := rigTemplates[actor.Template]; ok {
		add(readTemplate, "the template "+actor.Template, "command", strings.Join(template.Command, " "))
		for key, value := range template.WorkerSelector {
			add(readTemplate, "the template "+actor.Template, "worker selector "+key, value)
		}
	}
	paths, err := g.ate.Paths(&ateapi.ObjectRef{Atespace: owner.Atespace, Name: owner.Name})
	if err != nil {
		g.t.Fatalf("the directories of the actor %s: %v", owner.Name, err)
	}
	for _, dir := range []string{paths.Volume, paths.Share, paths.Metadata} {
		if dir == "" {
			continue
		}
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			read[readDisk]++ // the directory itself counts: an empty volume is one the reader read
			if entry.IsDir() {
				return nil
			}
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			add(readDisk, "the actor's directory "+dir, strings.TrimPrefix(path, dir+"/"), string(text))
			return nil
		})
		if err != nil {
			g.t.Fatalf("read the actor's directory %s: %v", dir, err)
		}
	}
	rules, ok, err := g.client.EgressPolicy(g.ctx, ref)
	if err != nil || !ok {
		g.t.Fatalf("the egress policy of %s: held %t, %v", owner.Name, ok, err)
	}
	for _, rule := range rules {
		add(readPolicy, "the egress rule "+describeRule(rule), "hostnames", strings.Join(rule.Hostnames, ","))
		for _, header := range rule.Headers {
			exchange := ""
			if header.TokenExchange != nil {
				exchange = header.TokenExchange.URL
			}
			add(readPolicy, "the egress rule "+describeRule(rule), "header "+header.Header,
				header.Prefix+" "+strings.Join(header.ActorJWTAudiences, ",")+" "+exchange)
		}
	}
	g.mu.Lock()
	adoptions := slices.Clone(g.adoptions[owner.UID])
	var starts []shimwire.LauncherStart
	for _, token := range claims {
		for _, frame := range g.commands[token] {
			if start, ok := frame.(shimwire.LauncherStart); ok {
				starts = append(starts, start)
			}
		}
	}
	g.mu.Unlock()
	for _, adoption := range adoptions {
		where := "the adoption " + adoption.ID + " of " + owner.Name
		for _, arg := range adoption.InitArgv {
			add(readAdoption, where, "init argument", arg)
		}
		for _, entry := range adoption.InitEnv {
			name, value, _ := strings.Cut(entry, "=")
			add(readAdoption, where, "init variable "+name, value)
		}
		for key, value := range adoption.Provision {
			add(readAdoption, where, "provision "+key, value)
		}
		for slot, role := range adoption.Roles {
			add(readAdoption, where, "role "+slot+" launcher token", role.LauncherToken)
			for key, value := range role.GH {
				add(readAdoption, where, "role "+slot+" gh "+key, value)
			}
		}
		add(readAdoption, where, "cipher token route", adoption.CipherTokenURL)
	}
	for _, start := range starts {
		where := fmt.Sprintf("the role-start frame of %s generation %d", start.Claim, start.Generation)
		for _, arg := range start.Argv {
			add(readRoleStart, where, "argument", arg)
		}
		for _, entry := range start.Env {
			name, value, _ := strings.Cut(entry, "=")
			add(readRoleStart, where, "variable "+name, value)
		}
		for name, text := range start.Files {
			add(readRoleStart, where, "file "+name, text)
		}
		add(readRoleStart, where, "session store DSN", string(start.SessionDSN))
		if c := start.GitHubCredential; c != nil {
			add(readRoleStart, where, "GitHub hosts file", c.HostsFile)
		}
		if order := start.Agent; order != nil {
			add(readRoleStart, where, "agent provider variables directory", order.ProviderEnvDir)
			add(readRoleStart, where, "agent executable", order.Executable)
		}
	}
	return sources, read
}

var (
	// gatewayKeyName is a variable or file name that carries a model provider's or the model
	// gateway's key, or a command that prints one, with or without its _FILE pointer.
	gatewayKeyName = regexp.MustCompile(`(?i)(?:^|[ /])(?:[A-Z0-9_]*_API_KEY|ANTHROPIC_AUTH_TOKEN|LITELLM_[A-Z0-9_]*KEY|[A-Z0-9_]*MODEL_KEY[A-Z0-9_]*)(?:_FILE)?$`)
	// gatewayKeyText is a key in the shape that Anthropic's, OpenAI's and the LiteLLM gateway's
	// keys share.
	gatewayKeyText = regexp.MustCompile(`(?:^|[^A-Za-z0-9])sk-[A-Za-z0-9_-]{8,}`)
	// serviceAccountToken is the path of a Kubernetes service-account token, projected or mounted,
	// or the name of the volume that mounts one.
	serviceAccountToken = regexp.MustCompile(`/var/run/secrets/(?:kubernetes\.io|tokens)|/run/secrets/kubernetes\.io|(?:^|[^a-z])kube-api-access-`)
)

// launchFindings is each source that names or holds a model-gateway key or a Kubernetes
// service-account token.
func launchFindings(sources []launchSource) []string {
	var findings []string
	for _, s := range sources {
		switch {
		case gatewayKeyName.MatchString(s.name):
			findings = append(findings, fmt.Sprintf("%s, %s: its name is that of a model-gateway key", s.where, s.name))
		case s.name == "argument" && s.text == "--provider-env-dir",
			s.name == "agent provider variables directory" && s.text != "":
			findings = append(findings, fmt.Sprintf("%s, %s: it names the providers' key directory %q, a model-gateway key source", s.where, s.name, s.text))
		case gatewayKeyText.MatchString(s.text):
			findings = append(findings, fmt.Sprintf("%s, %s: it holds a model-gateway key %q", s.where, s.name, gatewayKeyText.FindString(s.text)))
		}
		if at := serviceAccountToken.FindString(s.name + " " + s.text); at != "" {
			findings = append(findings, fmt.Sprintf("%s, %s: it names a Kubernetes service-account token (%s)", s.where, s.name, at))
		}
	}
	slices.Sort(findings)
	return findings
}

// v-credentials-legion, the CI block: an actor's launch holds no model-gateway key and no
// Kubernetes service-account token. The daemon launches issue A's tester in its issue actor and
// the project's controller in its controller actor, each told the model gateway's token route and
// the secrets broker as the daemon tells them. The reader lists each credential-source name and
// text of each launch: the actor that Agent Substrate holds, the template that the fake Agent
// Substrate server holds for it, the files of its volume, share and metadata directories, its
// egress policy, the adoption frames and the role-start frames. It finds neither. A reader that
// read nothing of a part cannot pass. The controls are fixture launches: one with a disposable
// gateway-key entry in the tester's spawn spec, which its role-start frame carries, and one whose
// spec names a path to the service-account token; the reader finds each.
func TestAnActorsLaunchHoldsNoModelGatewayKeyAndNoServiceAccountToken(t *testing.T) {
	t.Parallel()
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	disposable := "sk-ant-disposable-" + hex.EncodeToString(nonce)
	t.Logf("%d", disposable)
	for _, tc := range []struct {
		name  string
		plant func(*runtime.SpawnSpec)
		want  []string
	}{
		{"an issue actor's tester and the controller actor", nil, nil},
		{"control: a fixture launch with a disposable gateway-key entry", func(spec *runtime.SpawnSpec) {
			spec.Secrets = map[string]string{"ANTHROPIC_API_KEY": disposable}
		}, []string{
			"file ANTHROPIC_API_KEY: its name is that of a model-gateway key",
			"variable ANTHROPIC_API_KEY_FILE: its name is that of a model-gateway key",
		}},
		{"control: a fixture launch that names the service-account token", func(spec *runtime.SpawnSpec) {
			spec.Env = map[string]string{"LEGION_PROBE_PATH": "/var/run/secrets/kubernetes.io/serviceaccount/token"}
		}, []string{
			"variable LEGION_PROBE_PATH: it names a Kubernetes service-account token (/var/run/secrets/kubernetes.io)",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, func(o *Options) {
				o.Start.ModelToken = actorstart.ModelToken{Route: o.Actors.TokenRoutes.ModelGateway}
				o.Start.AgentSecretsURL = o.Actors.CipherAudience()
				o.Start.AgentSecretsKeyDir = launcher.FixedRoot + "/" + launcher.RoleAgentSecretsDir
			})
			tester := g.spec(testIssue, claim.RoleTester, 1)
			if tc.plant != nil {
				tc.plant(&tester)
			}
			controller := g.controllerSpec(1)
			for _, spec := range []runtime.SpawnSpec{tester, controller} {
				if _, err := g.r.Spawn(g.ctx, spec); err != nil {
					t.Fatalf("spawn %s: %v", spec.Claim, err)
				}
			}
			var all []launchSource
			for _, launch := range []struct {
				owner Owner
				claim claim.Token
			}{{g.owner(testIssue), tester.Claim}, {g.controllerOwner(), controller.Claim}} {
				g.rolesConnected(launch.owner.UID)
				if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
					_, ok := g.launcherStart(launch.claim, 1)
					return ok
				}) {
					t.Fatalf("the daemon sent %s no role-start frame", launch.claim)
				}
				sources, read := g.launchSources(launch.owner, []claim.Token{launch.claim})
				for _, part := range []string{readActor, readTemplate, readDisk, readPolicy, readAdoption, readRoleStart} {
					if read[part] == 0 {
						t.Fatalf("UNKNOWN: the reader read nothing of %s of %s, so it cannot pass", part, launch.owner.Name)
					}
				}
				t.Logf("the reader read %d sources of the launch of %s: %v", len(sources), launch.owner.Name, read)
				all = append(all, sources...)
			}
			findings := launchFindings(all)
			if tc.want == nil {
				if len(findings) != 0 {
					t.Fatalf("the launches hold credential sources they must not:\n%s", strings.Join(findings, "\n"))
				}
				return
			}
			for _, want := range tc.want {
				if !slices.ContainsFunc(findings, func(f string) bool { return strings.Contains(f, want) }) {
					t.Errorf("the reader's findings %q, want one that says %q", findings, want)
				}
			}
		})
	}
}
