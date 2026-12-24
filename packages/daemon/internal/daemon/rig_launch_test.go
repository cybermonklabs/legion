package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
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

	t.Run("an owner's launch", func(t *testing.T) {
		t.Parallel()
		listener := newLaunchListener(t)
		req := rigOwnLaunch(t, listener.URL)
		got := rigLaunch(t, req)

		prompt, err := os.ReadFile(got.SystemPromptFile)
		if err != nil {
			t.Fatal(err)
		}
		if held := strings.Count(string(prompt), rigPlantedInstructions); held != 1 {
			t.Errorf("the prompt file %s holds the planted instructions %d times, want once", got.SystemPromptFile, held)
		}
		token, err := claim.NewToken("rig", req.Claim.Issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		topic := notify.RoleTopicPrefix + string(token)
		if publishes := listener.publishes(); len(publishes) != 1 || publishes[0].Topic != topic || !publishes[0].Keep || !publishes[0].OptedOut || publishes[0].Bearer != "Bearer rig-envoy-token" {
			t.Errorf("the listener received %+v, want one publish on %s, kept, opted out of the hand-off, with the run's Envoy bearer", publishes, topic)
		}
		if len(got.Published) != 1 || got.Published[0].Topic != topic || got.Published[0].Key != record.OutboxKey(req.Notices[0].Row) {
			t.Errorf("the answer's publishes = %+v, want one on %s under row %d's key", got.Published, topic, req.Notices[0].Row)
		}
		if got.Env["LEGION_PROJECT"] != "rig" || got.Env["LEGION_ROLE"] != string(claim.RoleArchitect) || got.Env["LEGION_BOOT_TOKEN_FILE"] != req.BootTokenFile {
			t.Errorf("the pane's environment = %v, want the claim's project, role and the rig's boot token file", got.Env)
		}
	})

	t.Run("the owner card's publish names the source and source session the daemon's does", func(t *testing.T) {
		t.Parallel()
		launchAt, daemonAt := newLaunchListener(t), newLaunchListener(t)
		rigLaunch(t, rigOwnLaunch(t, launchAt.URL))
		launched := launchAt.publishes()
		if len(launched) != 1 {
			t.Fatalf("the listener received %+v, want the one publish of the launch's notice", launched)
		}
		sent := launched[0]
		if _, _, err := notify.New(daemonAt.URL, "").PublishKept(context.Background(), sent.Topic, sent.Message,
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

	t.Run("a launch told to skip the publish records the notice but sends nothing", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			skip  bool
			sends int
		}{{"skipPublish", true, 0}, {"control: it publishes", false, 1}} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				listener := newLaunchListener(t)
				got := rigLaunchComposing(t, rigOwnLaunch(t, listener.URL), tc.skip)
				token, err := claim.NewToken("rig", "RIG-1", claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				topic := notify.RoleTopicPrefix + string(token)
				if len(got.Published) != 1 || got.Published[0].Topic != topic || got.Published[0].Key != record.OutboxKey(17) {
					t.Errorf("the answer records %+v, want one publish on %s under row 17's key whether or not it was sent", got.Published, topic)
				}
				if published := listener.publishes(); len(published) != tc.sends {
					t.Errorf("the listener received %+v, want %d publish(es)", published, tc.sends)
				}
			})
		}
	})

	t.Run("a controller's launch", func(t *testing.T) {
		t.Parallel()
		listener := newLaunchListener(t)
		req := rigOwnLaunch(t, listener.URL)
		controllerNotice := rigTick(t)
		req.Claim = rigLaunchClaim{Role: string(claim.RoleController)}
		req.Notices = []rigLaunchNotice{controllerNotice}
		encoded, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		req, err = decodeRigLaunchRequest(encoded)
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
		for _, line := range []string{controllerHeading, rigPlantedInstructions} {
			if held := strings.Count(string(prompt), line); held != 1 {
				t.Errorf("the prompt file %s holds %q %d times, want once", got.SystemPromptFile, line, held)
			}
		}
		for name, want := range map[string]string{
			"LEGION_CONTROLLER": "1", "LEGION_ROLE": "controller", "LEGION_SLACK_CHANNELS": "",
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
		want := rigLaunchPublish{Topic: "notifications.role.legion-rig-controller", Message: "tick on RIG", Key: record.OutboxKey(controllerNotice.Row)}
		if len(got.Published) != 1 || got.Published[0].Topic != want.Topic || got.Published[0].Message != want.Message ||
			got.Published[0].Key != want.Key || got.Published[0].Issue != controllerNotice.Issue {
			t.Errorf("the answer's publishes = %+v, want %+v of issue %s", got.Published, want, controllerNotice.Issue)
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

	t.Run("an owner's launch with planGuidanceFile holds the guidance", func(t *testing.T) {
		t.Parallel()
		guidance := filepath.Join(t.TempDir(), "guidance.md")
		if err := os.WriteFile(guidance, []byte(rigPlantedGuidance+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		unguided := rigOwnLaunch(t, newLaunchListener(t).URL)
		guided := unguided
		guided.PlanGuidanceFile = rigGuidanceFile(guidance)
		header := "# Plan guidance of this deployment ("
		for _, launch := range []struct {
			name string
			req  rigLaunchRequest
			want int
		}{{"with planGuidanceFile", guided, 1}, {"without it", unguided, 0}} {
			encoded, err := json.Marshal(launch.req)
			if err != nil {
				t.Fatal(err)
			}
			req, err := decodeRigLaunchRequest(encoded)
			if err != nil {
				t.Fatalf("the request %s is refused: %v", launch.name, err)
			}
			prompt, err := os.ReadFile(rigLaunch(t, req).SystemPromptFile)
			if err != nil {
				t.Fatal(err)
			}
			for _, phrase := range []string{header, header + req.Project + ")", rigPlantedGuidance} {
				if held := strings.Count(string(prompt), phrase); held != launch.want {
					t.Errorf("the prompt file of the request %s holds %q %d times, want %d", launch.name, phrase, held, launch.want)
				}
			}
		}
	})

	t.Run("a launch given captured role templates composes them in place of the label's own role text, and changes nothing else", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			claim rigLaunchClaim
			root  bool
		}{
			{"a root architect", rigLaunchClaim{Tree: "RIG-1", Issue: "RIG-1", Role: string(claim.RoleArchitect)}, true},
			{"a child architect", rigLaunchClaim{Tree: "RIG-1", Issue: "RIG-2", Role: string(claim.RoleArchitect)}, false},
			{"a reviewer", rigLaunchClaim{Tree: "RIG-1", Issue: "RIG-1", Role: string(claim.RoleReviewer)}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				own := rigOwnLaunch(t, newLaunchListener(t).URL)
				own.Claim, own.Notices = tc.claim, nil
				if err := os.WriteFile(own.InstructionsFile, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				template := filepath.Join(t.TempDir(), "prompts", "roles", "composed", tc.claim.Role+".md")
				if err := os.MkdirAll(filepath.Dir(template), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(template, []byte(rigCapturedTemplate+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				captured := own
				captured.RolePromptPaths = rigRolePromptPaths{template}
				launched := func(req rigLaunchRequest) (rigLaunchAnswer, string) {
					encoded, err := json.Marshal(req)
					if err != nil {
						t.Fatal(err)
					}
					decoded, err := decodeRigLaunchRequest(encoded)
					if err != nil {
						t.Fatalf("the request is refused: %v", err)
					}
					answer := rigLaunch(t, decoded)
					prompt, err := os.ReadFile(answer.SystemPromptFile)
					if err != nil {
						t.Fatal(err)
					}
					return answer, string(prompt)
				}
				ownAnswer, ownPrompt := launched(own)
				capturedAnswer, capturedPrompt := launched(captured)

				composer, err := prompts.New(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				parts, err := composer.Compose(claim.Role(tc.claim.Role), tc.root)
				if err != nil {
					t.Fatal(err)
				}
				role, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: parts.RolePromptPaths})
				if err != nil {
					t.Fatal(err)
				}
				rest, composed := strings.CutPrefix(ownPrompt, role)
				if !composed {
					t.Fatalf("the label's own launch of the %s does not open with the role text its catalog composes", tc.name)
				}
				if want := rigCapturedTemplate + rest; capturedPrompt != want {
					t.Errorf("the captured launch's prompt =\n%s\nwant the captured template, then the rest of the label's own launch:\n%s", capturedPrompt, want)
				}
				token, err := claim.NewToken("rig", tc.claim.Issue, claim.Role(tc.claim.Role))
				if err != nil {
					t.Fatal(err)
				}
				if topic := "`" + notify.RoleTopicPrefix + string(token) + "`"; !strings.Contains(rest, topic) {
					t.Errorf("the prompt after the role text =\n%s\nwant the run's addressing, which names the role topic %s", rest, topic)
				}
				if !maps.Equal(capturedAnswer.Env, ownAnswer.Env) {
					t.Errorf("the captured launch's environment = %v, want the label's own launch's, %v", capturedAnswer.Env, ownAnswer.Env)
				}
			})
		}
	})

	t.Run("a launch request whose captured role template is no readable regular file is refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		readable, unreadable, missing := filepath.Join(dir, "readable.md"), filepath.Join(dir, "unreadable.md"), filepath.Join(dir, "missing.md")
		if err := os.WriteFile(readable, []byte(rigCapturedTemplate+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(unreadable, []byte(rigCapturedTemplate+"\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name       string
			paths      any
			refused    bool
			unreadable bool
		}{
			{name: "control: a readable regular file", paths: []string{readable}},
			{name: "a missing file", paths: []string{missing}, refused: true},
			{name: "a readable file, then a missing one", paths: []string{readable, missing}, refused: true},
			{name: "a directory", paths: []string{dir}, refused: true},
			{name: "an unreadable file", paths: []string{unreadable}, refused: true, unreadable: true},
			{name: "a relative path", paths: []string{"readable.md"}, refused: true},
			{name: "no path", paths: []string{}, refused: true},
			{name: "null", paths: nil, refused: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if tc.unreadable && os.Geteuid() == 0 {
					t.Skip("root reads a 0000 file")
				}
				encoded, err := json.Marshal(rigOwnLaunch(t, "http://127.0.0.1:1"))
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(encoded, &fields); err != nil {
					t.Fatal(err)
				}
				if fields["rolePromptPaths"], err = json.Marshal(tc.paths); err != nil {
					t.Fatal(err)
				}
				if encoded, err = json.Marshal(fields); err != nil {
					t.Fatal(err)
				}
				if _, err := decodeRigLaunchRequest(encoded); (err != nil) != tc.refused {
					t.Errorf("decoding rolePromptPaths %s: err = %v, want refused %t", fields["rolePromptPaths"], err, tc.refused)
				}
			})
		}
	})
}

const rigPlantedInstructions = "rig-planted-instructions-5d1e: a line of this deployment's own instructions."

const rigPlantedGuidance = "rig-planted-guidance-8c2b: a line of this deployment's own plan guidance."

const rigCapturedTemplate = "rig-captured-template-7a3e: a line of a deployment's captured composed role template."

func rigOwnLaunch(t *testing.T, envoyURL string) rigLaunchRequest {
	t.Helper()
	dir := t.TempDir()
	file := func(name, text string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := execfile.Write(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	payload, err := json.Marshal(record.Notice{Kind: "catch-up", CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Gates: []record.CatchUpGate{},
		Issues: []record.CatchUpIssue{{Key: "RIG-1", Title: "The rig's root", Phase: phase.Admitted, Status: "in_progress"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return rigLaunchRequest{
		Project: "RIG", StateDir: filepath.Join(dir, "state"), Workspace: filepath.Join(dir, "workspace"),
		DaemonURL: "http://127.0.0.1:1", EnvoyURL: envoyURL, EnvoyTokenFile: file("envoy-token", "rig-envoy-token\n", 0o600),
		NatsURLs: []string{"nats://127.0.0.1:4222"}, BootTokenFile: file("boot-token", "rig-boot-token", 0o600),
		GHToken: "rig-gh-token", GHPath: file("gh", "#!/bin/sh\nexit 0\n", 0o755), Path: "/usr/bin:/bin",
		Claim:      rigLaunchClaim{Tree: "RIG-1", Issue: "RIG-1", Role: string(claim.RoleArchitect)},
		Repository: "rig-owner/rig-repo", DefaultBranch: "trunk",
		InstructionsFile: file("instructions.md", rigPlantedInstructions+"\n", 0o600),
		Notices:          []rigLaunchNotice{{Issue: "RIG-1", Kind: "catch-up", Row: 17, Payload: payload}},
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
	Project          string             `json:"project"`
	StateDir         string             `json:"stateDir"`
	Workspace        string             `json:"workspace"`
	DaemonURL        string             `json:"daemonUrl"`
	EnvoyURL         string             `json:"envoyUrl"`
	EnvoyTokenFile   string             `json:"envoyTokenFile"`
	NatsURLs         []string           `json:"natsUrls"`
	BootTokenFile    string             `json:"bootTokenFile"`
	GHToken          string             `json:"ghToken"`
	GHPath           string             `json:"ghPath"`
	Path             string             `json:"path"`
	Claim            rigLaunchClaim     `json:"claim"`
	Repository       string             `json:"repository"`
	DefaultBranch    string             `json:"defaultBranch"`
	InstructionsFile string             `json:"instructionsFile"`
	Notices          []rigLaunchNotice  `json:"notices"`
	PlanGuidanceFile rigGuidanceFile    `json:"planGuidanceFile,omitempty"`
	RolePromptPaths  rigRolePromptPaths `json:"rolePromptPaths,omitempty"`
}

type rigGuidanceFile string

func (f *rigGuidanceFile) UnmarshalJSON(data []byte) error {
	var path *string
	if err := json.Unmarshal(data, &path); err != nil || path == nil || !filepath.IsAbs(*path) {
		return fmt.Errorf("planGuidanceFile is %s, want an absolute path", data)
	}
	*f = rigGuidanceFile(*path)
	return nil
}

type rigRolePromptPaths []string

func (p *rigRolePromptPaths) UnmarshalJSON(data []byte) error {
	var paths *[]string
	if err := json.Unmarshal(data, &paths); err != nil || paths == nil || len(*paths) == 0 {
		return fmt.Errorf("rolePromptPaths is %s, want one absolute path or more", data)
	}
	for _, path := range *paths {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("rolePromptPaths holds %q, want an absolute path", path)
		}
	}
	*p = *paths
	return nil
}

func rigReadableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("its mode is %s", info.Mode())
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return file.Close()
}

type rigLaunchClaim struct {
	Tree  string `json:"tree,omitempty"`
	Issue string `json:"issue,omitempty"`
	Role  string `json:"role"`
}

func (c *rigLaunchClaim) UnmarshalJSON(data []byte) error {
	var wire struct {
		Tree  json.RawMessage `json:"tree"`
		Issue json.RawMessage `json:"issue"`
		Role  string          `json:"role"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	c.Role = wire.Role
	if claim.Role(c.Role) == claim.RoleController {
		if wire.Tree != nil {
			return errors.New("a controller claim must not name a tree")
		}
		if wire.Issue != nil {
			return errors.New("a controller claim must not name an issue")
		}
		return nil
	}
	if wire.Tree != nil {
		if err := json.Unmarshal(wire.Tree, &c.Tree); err != nil {
			return fmt.Errorf("claim.tree: %w", err)
		}
	}
	if wire.Issue != nil {
		if err := json.Unmarshal(wire.Issue, &c.Issue); err != nil {
			return fmt.Errorf("claim.issue: %w", err)
		}
	}
	return nil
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
}

type rigLaunchPublish struct {
	Topic   string          `json:"topic"`
	Message string          `json:"message"`
	Key     string          `json:"key"`
	Issue   string          `json:"issue,omitempty"`
	Notice  json.RawMessage `json:"notice,omitempty"`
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
	for _, path := range req.RolePromptPaths {
		if err := rigReadableFile(path); err != nil {
			return rigLaunchRequest{}, fmt.Errorf("rolePromptPaths holds %s, which is no readable regular file: %w", path, err)
		}
	}
	role := claim.Role(req.Claim.Role)
	for _, queued := range req.Notices {
		controller, architect := rigNoticeAudience(record.NoticeKind(queued.Kind))
		if (role == claim.RoleController && !controller) || (role != claim.RoleController && !architect) {
			return rigLaunchRequest{}, fmt.Errorf("notice row %d: %s is not a notice for the %s", queued.Row, queued.Kind, role)
		}
	}
	return req, nil
}

func rigNoticeAudience(kind record.NoticeKind) (controller, architect bool) {
	switch kind {
	case record.TriageNotice, record.SlotFreeNotice, record.TodoNotice, record.TickNotice,
		record.ParkedDecisionNotice, record.UpdateStalledNotice, record.TreeStalledNotice,
		record.ArchitectStalledNotice, record.MemoryGuardKillNotice, record.ProjectPausedNotice,
		record.ProjectResumedNotice, record.IntakeGaveUpNotice:
		return true, false
	case "held", "worker-died", "worker-stalled", "session-store-fault",
		record.WorkspaceKeptNotice, record.WorkspaceTakenNotice, record.ProviderErrorsNotice,
		record.ClaimWriteRefusedNotice:
		return true, true
	default:
		return false, true
	}
}

func rigLaunch(t *testing.T, req rigLaunchRequest) rigLaunchAnswer {
	t.Helper()
	return rigLaunchComposing(t, req, os.Getenv(rigSkipPublishVar) == "1")
}

const rigSkipPublishVar = "RIG_TEXTS_SKIP_PUBLISH"

func rigLaunchComposing(t *testing.T, req rigLaunchRequest, skipPublish bool) rigLaunchAnswer {
	t.Helper()
	ctx := context.Background()
	project, err := claim.ProjectToken(req.Project)
	if err != nil {
		t.Fatal(err)
	}
	role := claim.Role(req.Claim.Role)
	var token claim.Token
	if role == claim.RoleController {
		token = claim.ControllerToken(project)
	} else {
		token, err = claim.NewToken(project, req.Claim.Issue, role)
		if err != nil {
			t.Fatal(err)
		}
	}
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
	guidance := ""
	if req.PlanGuidanceFile != "" {
		contents, err := config.Config{PlanGuidancePath: string(req.PlanGuidanceFile)}.ReadPlanGuidance()
		if err != nil {
			t.Fatal(err)
		}
		if err := config.WritePlanGuidance(contents, req.StateDir, req.Project); err != nil {
			t.Fatal(err)
		}
		guidance = config.PlanGuidanceCopy(req.StateDir)
	}
	owner := strings.ToLower(repo.Owner())
	s := specs{
		stateDir: req.StateDir, project: project, prompts: composer, instructions: req.InstructionsFile,
		planGuidance: guidance,
		designSteps:  config.Gates{}.Steps(), secrets: map[string]string{"ENVOY_TOKEN": envoyToken},
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: req.DefaultBranch}, nil
		},
		appOwners:       func(appauth.AppRole) []string { return []string{owner} },
		repositoryRoles: workspaceRoles(req.Workspace),
	}
	c := supervise.Claim{Token: token, Project: project, Tree: req.Claim.Tree, Issue: req.Claim.Issue, Role: role, Generation: 1}
	spec, err := s.SpawnSpec(ctx, c)
	if err != nil {
		t.Fatalf("the spawn spec of %s: %v", token, err)
	}
	spec.Claim, spec.Project, spec.Tree, spec.Issue, spec.Role, spec.Generation = c.Token, c.Project, c.Tree, c.Issue, c.Role, c.Generation
	if req.RolePromptPaths != nil {
		spec.Prompt.RolePromptPaths = req.RolePromptPaths
	}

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
	variables, err := tmux.PaneVariables(spec, tmux.PaneInputs{StateDir: req.StateDir, Workspace: req.Workspace, DaemonURL: req.DaemonURL,
		EnvoyURL: req.EnvoyURL, NATSURLs: req.NatsURLs, GHOwnersDir: ghRoot, GHDefault: owner, GH: req.GHPath}, files)
	if err != nil {
		t.Fatal(err)
	}
	answer := rigLaunchAnswer{SystemPromptFile: promptFile, Env: map[string]string{"PATH": workerbin.Path(req.Path, req.StateDir)},
		Published: []rigLaunchPublish{}}
	for _, variable := range variables {
		name, value, _ := strings.Cut(variable, "=")
		answer.Env[name] = value
	}

	if len(req.Notices) > 0 && role != claim.RoleArchitect && role != claim.RoleController {
		t.Fatalf("the launch request gives %d notices to the %s: a notice reaches an architect or controller", len(req.Notices), role)
	}
	outboxKind := record.OutboxKindNotice
	if role == claim.RoleController {
		outboxKind = record.OutboxKindControllerNotice
	}
	for _, queued := range req.Notices {
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: queued.Row, Kind: outboxKind, Issue: queued.Issue, Payload: queued.Payload})
		if err != nil {
			t.Fatalf("notice row %d: %v", queued.Row, err)
		}
		var (
			kind      record.NoticeKind
			published any
			key       string
			retained  json.RawMessage
		)
		switch notice := decoded.(type) {
		case record.Notice:
			sent, sentKey := notice.Published(queued.Row)
			kind, published, key = sent.Kind, sent, sentKey
		case record.ControllerNotice:
			class, _ := record.ControllerNoticeClass(notice.Kind)
			if class == record.ClassAlert {
				t.Fatalf("notice row %d is a %s, an alert, which the daemon sends to its alert route and never to the controller", queued.Row, notice.Kind)
			}
			key = record.OutboxKey(queued.Row)
			marked := markedNotice{Notice: record.Notice(notice), Origin: noticeOrigin, Class: class, Key: key}
			encoded, err := json.Marshal(marked)
			if err != nil {
				t.Fatalf("encode notice row %d: %v", queued.Row, err)
			}
			kind, published, retained = notice.Kind, marked, encoded
		default:
			t.Fatalf("notice row %d holds an unexpected payload type %T", queued.Row, decoded)
		}
		if string(kind) != queued.Kind {
			t.Fatalf("notice row %d holds %+v, want a notice of kind %s", queued.Row, decoded, queued.Kind)
		}
		topic, message := notify.RoleTopicPrefix+string(token), noticeSummary(kind, queued.Issue)
		if !skipPublish {
			if err := rigPublishKept(ctx, req.EnvoyURL, envoyToken, topic, message, published, key, ""); err != nil {
				t.Fatalf("publish notice row %d: %v", queued.Row, err)
			}
		}
		publish := rigLaunchPublish{Topic: topic, Message: message, Key: key}
		if retained != nil {
			publish.Issue, publish.Notice = queued.Issue, retained
		}
		answer.Published = append(answer.Published, publish)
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

func workspaceRoles(workspace string) func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
	return func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
		dir := filepath.Join(workspace, repositoryRolesDir)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var roles []stepplan.PlanRole
		for _, entry := range entries {
			name, isFile := strings.CutSuffix(entry.Name(), ".md")
			if !entry.Type().IsRegular() || !isFile || !claim.IsRoleName(name) || stepplan.IsLegionName(name) {
				continue
			}
			text, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				return nil, err
			}
			if role, err := prompts.ParseRepositoryRoleDefinition(name, string(text)); err == nil {
				roles = append(roles, role)
			}
		}
		return roles, nil
	}
}
