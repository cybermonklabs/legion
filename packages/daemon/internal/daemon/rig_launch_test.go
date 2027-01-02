package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/supervise"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestRigLaunch(t *testing.T) {
	t.Parallel()
	request, answer := os.Getenv("RIG_TEXTS_REQUEST"), os.Getenv("RIG_TEXTS_ANSWER")
	if (request == "") != (answer == "") {
		t.Fatalf("RIG_TEXTS_REQUEST is %q and RIG_TEXTS_ANSWER is %q: give both or neither", request, answer)
	}
	if request != "" {
		data, err := os.ReadFile(request)
		if err != nil {
			t.Fatal(err)
		}
		req, err := decodeRigLaunchRequest(data)
		if err != nil {
			t.Fatalf("the launch request %s: %v", request, err)
		}
		encoded, err := json.MarshalIndent(rigLaunch(t, req), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(answer, append(encoded, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	t.Run("the tick's publish names the source and source session the daemon's does", func(t *testing.T) {
		t.Parallel()
		launchAt, daemonAt := newLaunchListener(t), newLaunchListener(t)
		rigLaunch(t, rigOwnLaunch(t, launchAt.URL, rigTick(t)))
		launched := launchAt.publishes()
		if len(launched) != 1 {
			t.Fatalf("the listener received %+v, want the one publish of the launch's notice", launched)
		}
		sent := launched[0]
		if _, err := notify.New(daemonAt.URL, "").PublishKept(context.Background(), sent.Topic, sent.Message,
			json.RawMessage(sent.Payload), sent.Key); err != nil {
			t.Fatalf("publish the launch's notice with the daemon's publisher: %v", err)
		}
		daemons := daemonAt.publishes()
		if len(daemons) != 1 {
			t.Fatalf("the daemon's listener received %+v, want one publish", daemons)
		}
		if sent.Source != daemons[0].Source || sent.SourceSession != daemons[0].SourceSession || sent.Source != "" || sent.SourceSession != "" {
			t.Errorf("the launch's publish names source %q and source session %q, want the daemon's, %q and %q, both empty",
				sent.Source, sent.SourceSession, daemons[0].Source, daemons[0].SourceSession)
		}
	})

	t.Run("a controller's launch", func(t *testing.T) {
		t.Parallel()
		listener := newLaunchListener(t)
		notice := rigTick(t)
		encoded, err := json.Marshal(rigOwnLaunch(t, listener.URL, notice))
		if err != nil {
			t.Fatal(err)
		}
		req, err := decodeRigLaunchRequest(encoded)
		if err != nil {
			t.Fatalf("decode controller request: %v", err)
		}
		got := rigLaunch(t, req)

		prompt, err := os.ReadFile(got.SystemPromptFile)
		if err != nil {
			t.Fatal(err)
		}
		part, err := os.ReadFile(filepath.Join(req.StateDir, "prompts", "roles", "controller.md"))
		if err != nil {
			t.Fatal(err)
		}
		controllerHeading, _, _ := strings.Cut(string(part), "\n")
		if !strings.Contains(string(prompt), "`legion controller state`") {
			t.Errorf("the prompt file %s is not the text of a controller that works by command: it names no `legion controller state`", got.SystemPromptFile)
		}
		for _, line := range []string{controllerHeading, rigPlantedInstructions} {
			if held := strings.Count(string(prompt), line); held != 1 {
				t.Errorf("the prompt file %s holds %q %d times, want once", got.SystemPromptFile, line, held)
			}
		}
		for name, want := range map[string]string{
			"LEGION_CONTROLLER": "1", "LEGION_ROLE": "controller",
			"LEGION_PROJECT": "rig", "LEGION_BOOT_TOKEN_FILE": req.BootTokenFile,
		} {
			if value, present := got.Env[name]; !present || value != want {
				t.Errorf("the pane's %s = %q (present: %t), want %q", name, value, present, want)
			}
		}
		for _, name := range []string{"LEGION_ISSUE", "LEGION_TREE"} {
			if value, present := got.Env[name]; present {
				t.Errorf("the pane has %s=%q, want no %s in a controller's pane", name, value, name)
			}
		}
		want := rigLaunchPublish{Topic: "notifications.role.legion-rig-controller", Message: "tick on RIG", Key: record.OutboxKey(notice.Row)}
		if len(got.Published) != 1 || got.Published[0].Topic != want.Topic || got.Published[0].Message != want.Message ||
			got.Published[0].Key != want.Key || got.Published[0].Issue != notice.Issue {
			t.Errorf("the answer's publishes = %+v, want %+v of issue %s", got.Published, want, notice.Issue)
		}
		publishes := listener.publishes()
		if len(publishes) != 1 || publishes[0].Topic != want.Topic || !publishes[0].Keep ||
			!publishes[0].OptedOut || publishes[0].Bearer != "Bearer rig-envoy-token" ||
			publishes[0].Message != want.Message || publishes[0].Key != want.Key {
			t.Fatalf("the listener received %+v, want %+v, kept, opted out of the hand-off, with the run's Envoy bearer", publishes, want)
		}
		if publishes[0].SourceSession != "" {
			t.Errorf("the listener's publish names source session %q, want none, as the daemon's does", publishes[0].SourceSession)
		}
		var tick markedNotice
		if err := json.Unmarshal([]byte(publishes[0].Payload), &tick); err != nil || tick.Kind != record.TickNotice ||
			tick.Origin != noticeOrigin || tick.Class != record.ClassWake || tick.Key != want.Key {
			t.Errorf("the listener's payload = %q, want the tick notice marked as the outbox marks it: %v", publishes[0].Payload, err)
		}
		if string(got.Published[0].Notice) != publishes[0].Payload {
			t.Errorf("the answer's notice = %s, want the payload the listener received, %s", got.Published[0].Notice, publishes[0].Payload)
		}
	})
}

const rigPlantedInstructions = "rig-planted-instructions-5d1e: a line of this deployment's own instructions."

func rigOwnLaunch(t *testing.T, envoyURL string, notice rigLaunchNotice) rigLaunchRequest {
	t.Helper()
	dir := t.TempDir()
	file := func(name, text string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := execfile.Write(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	return rigLaunchRequest{
		Project: "RIG", StateDir: filepath.Join(dir, "state"), Workspace: filepath.Join(dir, "workspace"),
		DaemonURL: "http://127.0.0.1:1", EnvoyURL: envoyURL, EnvoyTokenFile: file("envoy-token", "rig-envoy-token\n", 0o600),
		NatsURLs: []string{"nats://127.0.0.1:4222"}, BootTokenFile: file("boot-token", "rig-boot-token", 0o600),
		GHToken: "rig-gh-token", GHPath: file("gh", "#!/bin/sh\nexit 0\n", 0o755), Path: "/usr/bin:/bin",
		Claim:            rigLaunchClaim{Role: string(claim.RoleController)},
		Repository:       "rig-owner/rig-repo",
		InstructionsFile: file("instructions.md", rigPlantedInstructions+"\n", 0o600),
		Notices:          []rigLaunchNotice{notice},
	}
}

func rigTick(t *testing.T) rigLaunchNotice {
	t.Helper()
	payload, err := json.Marshal(record.ControllerNotice{Kind: record.TickNotice})
	if err != nil {
		t.Fatal(err)
	}
	return rigLaunchNotice{Issue: "RIG", Kind: string(record.TickNotice), Row: 18, Payload: payload}
}

type rigLaunchRequest struct {
	Project          string            `json:"project"`
	StateDir         string            `json:"stateDir"`
	Workspace        string            `json:"workspace"`
	DaemonURL        string            `json:"daemonUrl"`
	EnvoyURL         string            `json:"envoyUrl"`
	EnvoyTokenFile   string            `json:"envoyTokenFile"`
	NatsURLs         []string          `json:"natsUrls"`
	BootTokenFile    string            `json:"bootTokenFile"`
	GHToken          string            `json:"ghToken"`
	GHPath           string            `json:"ghPath"`
	Path             string            `json:"path"`
	Claim            rigLaunchClaim    `json:"claim"`
	Repository       string            `json:"repository"`
	InstructionsFile string            `json:"instructionsFile"`
	Notices          []rigLaunchNotice `json:"notices"`
}

type rigLaunchClaim struct {
	Role string `json:"role"`
}

type rigLaunchNotice struct {
	Issue   string          `json:"issue"`
	Kind    string          `json:"kind"`
	Row     int64           `json:"row"`
	Payload json.RawMessage `json:"payload"`
}

type rigLaunchAnswer struct {
	SystemPromptFile string             `json:"systemPromptFile"`
	Env              map[string]string  `json:"env"`
	Published        []rigLaunchPublish `json:"published"`
	Start            string             `json:"start"`
}

type rigLaunchPublish struct {
	Topic   string          `json:"topic"`
	Message string          `json:"message"`
	Key     string          `json:"key"`
	Issue   string          `json:"issue"`
	Notice  json.RawMessage `json:"notice"`
}

func decodeRigLaunchRequest(data []byte) (rigLaunchRequest, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var req rigLaunchRequest
	if err := decoder.Decode(&req); err != nil {
		return rigLaunchRequest{}, err
	}
	if decoder.More() {
		return rigLaunchRequest{}, errors.New("the request holds more than one JSON value")
	}
	for name, path := range map[string]string{"stateDir": req.StateDir, "workspace": req.Workspace, "envoyTokenFile": req.EnvoyTokenFile,
		"bootTokenFile": req.BootTokenFile, "ghPath": req.GHPath, "instructionsFile": req.InstructionsFile} {
		if !filepath.IsAbs(path) {
			return rigLaunchRequest{}, fmt.Errorf("%s is %q, want an absolute path", name, path)
		}
	}
	if req.Claim.Role != string(claim.RoleController) {
		return rigLaunchRequest{}, fmt.Errorf("the claim's role is %q, want the controller's", req.Claim.Role)
	}
	return req, nil
}

func rigLaunch(t *testing.T, req rigLaunchRequest) rigLaunchAnswer {
	t.Helper()
	ctx := context.Background()
	project, err := claim.ProjectToken(req.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	repo, err := ghrepo.Parse("the launch request's repository", req.Repository)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(req.GHPath); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("ghPath %s is no executable file: %v", req.GHPath, err)
	}
	if err := os.MkdirAll(req.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	composer, err := prompts.New(req.StateDir)
	if err != nil {
		t.Fatalf("compose the label's prompts: %v", err)
	}
	envoyToken, err := config.ReadSecretPointer("envoyTokenFile", req.EnvoyTokenFile)
	if err != nil {
		t.Fatal(err)
	}
	owner := strings.ToLower(repo.Owner())
	s := specs{
		stateDir: req.StateDir, project: project, prompts: composer, instructions: req.InstructionsFile,
		backendFor:  func(claim.Role) runtime.Backend { return runtime.BackendOmp },
		designSteps: config.Gates{}.Steps(), secrets: map[string]string{"ENVOY_TOKEN": envoyToken},
		appOwners: func(appauth.AppRole) []string { return []string{owner} },
	}
	c := supervise.Claim{Token: token, Project: project, Role: claim.RoleController, Generation: 1}
	spec, err := s.SpawnSpec(ctx, c)
	if err != nil {
		t.Fatalf("the spawn spec of %s: %v", token, err)
	}
	spec.Claim, spec.Project, spec.Role, spec.Generation = c.Token, c.Project, c.Role, c.Generation

	text, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		t.Fatal(err)
	}
	promptFile, err := runtime.WriteSystemPrompt(req.StateDir, string(token), text, paneuser.Modes{})
	if err != nil {
		t.Fatal(err)
	}
	files := []runtime.SecretFile{{Variable: "LEGION_BOOT_TOKEN", Path: req.BootTokenFile}}
	names := make([]string, 0, len(spec.Secrets))
	for name := range spec.Secrets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		files = append(files, runtime.SecretFile{Variable: name, Value: spec.Secrets[name],
			Path: filepath.Join(runtime.SecretsDir(req.StateDir), string(token)+"-"+strings.ToLower(name))})
	}
	if err := runtime.WriteSecretFiles(req.StateDir, files[1:], paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	ghRoot := runtime.GHConfigDir(req.StateDir, token)
	bundle := ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{owner: ghconfig.Render(req.GHToken, "", time.Time{})}}
	if _, err := ghconfig.WriteBundle(ghRoot, bundle, paneuser.Modes{}); err != nil {
		t.Fatalf("write the claim's gh files: %v", err)
	}
	settingsFile, err := runtime.WriteOMPWorkerSettings(req.StateDir, spec, paneuser.Modes{})
	if err != nil {
		t.Fatal(err)
	}
	variables, err := tmux.PaneVariables(spec, tmux.PaneInputs{StateDir: req.StateDir, Workspace: req.Workspace, DaemonURL: req.DaemonURL, OMPSettingsFile: settingsFile,
		EnvoyURL: req.EnvoyURL, NATSURLs: req.NatsURLs, GHOwnersDir: ghRoot, GHDefault: owner, GH: req.GHPath}, files)
	if err != nil {
		t.Fatal(err)
	}
	answer := rigLaunchAnswer{SystemPromptFile: promptFile, Env: map[string]string{"PATH": workerbin.Path(req.Path, req.StateDir)},
		Published: []rigLaunchPublish{}, Start: ControllerStartMessage}
	for _, variable := range variables {
		name, value, _ := strings.Cut(variable, "=")
		answer.Env[name] = value
	}
	for _, queued := range req.Notices {
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: queued.Row, Kind: record.OutboxKindControllerNotice, Issue: queued.Issue, Payload: queued.Payload})
		if err != nil {
			t.Fatalf("notice row %d: %v", queued.Row, err)
		}
		notice, ok := decoded.(record.ControllerNotice)
		if !ok || string(notice.Kind) != queued.Kind {
			t.Fatalf("notice row %d holds %+v, want a controller's notice of kind %s", queued.Row, decoded, queued.Kind)
		}
		class, _ := record.ControllerNoticeClass(notice.Kind)
		if class == record.ClassAlert {
			t.Fatalf("notice row %d is a %s, an alert, which the daemon sends to its alert route and never to the controller", queued.Row, notice.Kind)
		}
		key := record.OutboxKey(queued.Row)
		marked := markedNotice{Notice: record.Notice(notice), Origin: noticeOrigin, Class: class, Key: key}
		encoded, err := json.Marshal(marked)
		if err != nil {
			t.Fatalf("encode notice row %d: %v", queued.Row, err)
		}
		topic, message := notify.RoleTopicPrefix+string(token), noticeSummary(notice.Kind, queued.Issue)
		if err := rigPublishKept(ctx, req.EnvoyURL, envoyToken, topic, message, marked, key, ""); err != nil {
			t.Fatalf("publish notice row %d: %v", queued.Row, err)
		}
		answer.Published = append(answer.Published, rigLaunchPublish{Topic: topic, Message: message, Key: key, Issue: queued.Issue, Notice: encoded})
	}
	return answer
}

const rigLaunchSession = "rig-launch"

func rigPublishKept(ctx context.Context, envoyURL, envoyToken, topic, message string, payload any, key, sourceSession string) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode the notice payload for %s: %w", topic, err)
	}
	text := string(encoded)
	keep := true
	body, err := json.Marshal(listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Message: message, Payload: &text, DedupeKey: key, SourceSession: sourceSession, Handoff: new(false)},
		Topic:       topic,
		Keep:        &keep,
	})
	if err != nil {
		return fmt.Errorf("encode the notice for %s: %w", topic, err)
	}
	route := strings.TrimRight(envoyURL, "/") + "/v1/messages/publish"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build the publish of %s: %w", topic, err)
	}
	request.Header.Set("Content-Type", "application/json")
	if envoyToken != "" {
		request.Header.Set("Authorization", "Bearer "+envoyToken)
	}
	answer, err := (&http.Client{Timeout: time.Minute}).Do(request)
	if err != nil {
		return fmt.Errorf("publish %s: %w", topic, err)
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK && answer.StatusCode != http.StatusAccepted {
		said, _ := io.ReadAll(io.LimitReader(answer.Body, 2048))
		return fmt.Errorf("publish %s: listener returned %s: %s", topic, answer.Status, strings.TrimSpace(string(said)))
	}
	return nil
}

type launchListener struct {
	*httptest.Server
	mu   sync.Mutex
	seen []launchListenerPublish
}

type launchListenerPublish struct {
	Topic         string
	Keep          bool
	OptedOut      bool
	Bearer        string
	Message       string
	Key           string
	Payload       string
	Source        string
	SourceSession string
}

func newLaunchListener(t *testing.T) *launchListener {
	t.Helper()
	l := &launchListener{}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body listenerwire.PublishRequest
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "not a publish", http.StatusBadRequest)
			return
		}
		var payload string
		if body.Payload != nil {
			payload = *body.Payload
		}
		l.mu.Lock()
		l.seen = append(l.seen, launchListenerPublish{Topic: body.Topic, Keep: body.Keep != nil && *body.Keep,
			OptedOut: body.Handoff != nil && !*body.Handoff, Bearer: r.Header.Get("Authorization"),
			Message: body.Message, Key: body.DedupeKey, Payload: payload, Source: body.Source, SourceSession: body.SourceSession})
		l.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(l.Close)
	return l
}

func (l *launchListener) publishes() []launchListenerPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.seen)
}
