package daemon

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

//go:embed testdata/claude-plugin-layout/head testdata/claude-plugin-layout/control
var layoutEvidenceFixtures embed.FS

func TestClaudePluginLayoutEvidence(t *testing.T) {
	t.Parallel()
	fixture := func(t *testing.T, arm string) (fs.FS, string, *layoutLaunchCapture) {
		t.Helper()
		files, err := fs.Sub(layoutEvidenceFixtures, "testdata/claude-plugin-layout/"+arm)
		if err != nil {
			t.Fatal(err)
		}
		var run struct {
			HeadImage string `json:"headImage"`
		}
		var first layoutLaunchCapture
		for name, into := range map[string]any{"run.json": &run, "launches/A-new-older/capture.json": &first} {
			body, err := fs.ReadFile(files, name)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(body, into); err != nil {
				t.Fatal(err)
			}
		}
		return files, run.HeadImage, &first
	}
	assert := func(t *testing.T, got layoutEvidenceVerdict, want ...string) {
		t.Helper()
		var fields []string
		for _, problem := range got.Problems {
			field, _, _ := strings.Cut(problem, ": ")
			fields = append(fields, field)
		}
		if got.Pass != (len(want) == 0) || !slices.Equal(fields, want) {
			t.Fatalf("%s: pass=%v, problems=%v; want fields %v", got.Name, got.Pass, got.Problems, want)
		}
	}
	for _, arm := range []string{"head", "control"} {
		for _, name := range []string{"A-new-older", "B-deployment-older", "A-resumed-older", "C-new-head", "D-deployment-head"} {
			t.Run(arm+"/"+name, func(t *testing.T) {
				files, image, first := fixture(t, arm)
				var previous *layoutLaunchCapture
				if name != "A-new-older" {
					previous = first
				}
				got := readLayoutEvidence(files, name, image, previous)
				if arm == "control" && name != "C-new-head" && name != "D-deployment-head" {
					assert(t, got, "argv/layout", "hooks/load", "hooks/Stop", "activity/API", "activity/store")
				} else {
					assert(t, got)
				}
			})
		}
	}

	files, image, first := fixture(t, "head")
	mutate := func(t *testing.T, name, file string, change func([]byte) []byte) fs.FS {
		t.Helper()
		key := "launches/" + name + "/" + file
		body, err := fs.ReadFile(files, key)
		if err != nil {
			t.Fatal(err)
		}
		return layoutEvidenceOverlay{FS: files, name: key, body: change(body)}
	}
	mutateCapture := func(t *testing.T, name string, change func(*layoutLaunchCapture)) fs.FS {
		return mutate(t, name, "capture.json", func(body []byte) []byte {
			var c layoutLaunchCapture
			if err := json.Unmarshal(body, &c); err != nil {
				t.Fatal(err)
			}
			change(&c)
			out, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			return out
		})
	}
	for _, row := range []struct {
		name, launch, file string
		change             func([]byte) []byte
		want               []string
	}{
		{"duplicate-load", "C-new-head", "debug.log", func(b []byte) []byte {
			for _, line := range bytes.SplitAfter(b, []byte("\n")) {
				if bytes.Contains(line, []byte("Read hooks.json for plugin legion ")) {
					return bytes.Replace(b, line, append(bytes.Clone(line), line...), 1)
				}
			}
			t.Fatal("fixture has no Legion load")
			return nil
		}, []string{"hooks/load"}},
		{"wrong-load-path", "C-new-head", "debug.log", func(b []byte) []byte {
			return bytes.ReplaceAll(b, []byte("/legion/roles/implementer/legion/hooks/hooks.json"), []byte("/legion/hooks/hooks.json"))
		}, []string{"hooks/load"}},
		{"extra-root-plugin", "C-new-head", "argv.nul", func(b []byte) []byte {
			return append(b, []byte("--plugin-dir\x00/opt/legion/claude-envoy/legion\x00")...)
		}, []string{"argv/layout"}},
		{"deployment-community-plugin", "D-deployment-head", "argv.nul", func(b []byte) []byte {
			return append(b, []byte("--plugin-dir\x00/opt/legion/claude-envoy/legion/roles/implementer/superpowers\x00")...)
		}, []string{"argv/layout"}},
		{"reordered-current-plugins", "C-new-head", "argv.nul", func(b []byte) []byte {
			a := []byte("/opt/legion/claude-envoy/legion/roles/implementer/superpowers\x00--plugin-dir\x00/opt/legion/claude-envoy/legion/roles/implementer/compound-engineering")
			z := []byte("/opt/legion/claude-envoy/legion/roles/implementer/compound-engineering\x00--plugin-dir\x00/opt/legion/claude-envoy/legion/roles/implementer/superpowers")
			if !bytes.Contains(b, a) {
				t.Fatal("fixture lacks ordered community plugins")
			}
			return bytes.Replace(b, a, z, 1)
		}, []string{"argv/layout"}},
		{"unterminated-argv", "C-new-head", "argv.nul", func(b []byte) []byte { return b[:len(b)-1] }, []string{"argv/layout"}},
		{"incomplete-plugin-flag", "C-new-head", "argv.nul", func(b []byte) []byte { return append(b, []byte("--plugin-dir\x00")...) }, []string{"argv/layout"}},
		{"empty-argv-word", "C-new-head", "argv.nul", func(b []byte) []byte { return append(b, 0) }, []string{"argv/layout"}},
		{"incomplete-other-flag", "C-new-head", "argv.nul", func(b []byte) []byte { return append(b, []byte("--permission-mode\x00")...) }, []string{"argv/layout"}},
		{"debug-cut-before-hook", "C-new-head", "debug.log", func(b []byte) []byte {
			at := bytes.Index(b, []byte("Read hooks.json for plugin legion "))
			if at < 0 {
				t.Fatal("fixture has no Legion load")
			}
			return b[:bytes.LastIndexByte(b[:at], '\n')+1]
		}, []string{"hooks/load", "hooks/Stop"}},
		{"UserPromptSubmit-is-not-Stop", "C-new-head", "debug.log", func(b []byte) []byte {
			var out []byte
			for _, line := range bytes.SplitAfter(b, []byte("\n")) {
				if bytes.Contains(line, []byte("legion_phase_hook with 4 arg(s)")) || bytes.Contains(line, []byte(`"Hook Stop (Stop) success:\n{}"`)) {
					continue
				}
				out = append(out, line...)
			}
			return out
		}, []string{"hooks/Stop"}},
		{"another-generation-debug", "A-resumed-older", "debug.log", func([]byte) []byte {
			b, err := fs.ReadFile(files, "launches/A-new-older/debug.log")
			if err != nil {
				t.Fatal(err)
			}
			return b
		}, []string{"hooks/epoch", "hooks/Stop"}},
		{"another-generation-pod-turn", "A-resumed-older", "pod.log", func(b []byte) []byte {
			old, err := fs.ReadFile(files, "launches/A-new-older/pod.log")
			if err != nil {
				t.Fatal(err)
			}
			var c layoutLaunchCapture
			capture, err := fs.ReadFile(files, "launches/A-resumed-older/capture.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(capture, &c); err != nil {
				t.Fatal(err)
			}
			return append(bytes.Clone(b[:c.PodLogBeforeBytes]), old...)
		}, []string{"turn/raw", "hooks/Stop"}},
		{"wrong-metadata-session", "C-new-head", "metadata.json", func(b []byte) []byte {
			var m layoutWrapperCapture
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			m.Session = "another-session"
			out, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}, []string{"metadata"}},
		{"wrong-wrapper-role", "D-deployment-head", "metadata.json", func(b []byte) []byte {
			var m layoutWrapperCapture
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			m.Env["LEGION_ROLE"] = "implementer"
			out, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}, []string{"metadata"}},
		{"wrong-effective-stall", "C-new-head", "metadata.json", func(b []byte) []byte {
			var m layoutWrapperCapture
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			m.Env["LEGION_STALL_RESUME_MS"] = "1"
			out, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}, []string{"metadata"}},
		{"late-json-junk", "C-new-head", "metadata.json", func(b []byte) []byte { return append(b, []byte("garbage")...) }, []string{"read/metadata.json"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := mutate(t, row.launch, row.file, row.change)
			assert(t, readLayoutEvidence(changed, row.launch, image, first), row.want...)
		})
	}
	for _, row := range []struct {
		name, launch string
		change       func(*layoutLaunchCapture)
		want         []string
	}{
		{"incomplete-capture", "C-new-head", func(c *layoutLaunchCapture) { c.Complete = false }, []string{"launch"}},
		{"wrong-captured-role", "D-deployment-head", func(c *layoutLaunchCapture) { c.Role = claim.RoleImplementer }, []string{"launch"}},
		{"wrong-claim-role", "D-deployment-head", func(c *layoutLaunchCapture) {
			c.Claim = claim.Token(c.Pod.Name + "-implementer")
			for i := range c.API {
				c.API[i].Claim = c.Claim
			}
		}, []string{"launch"}},
		{"unread-activity", "C-new-head", func(c *layoutLaunchCapture) { c.Activity.ReadAt = time.Time{} }, []string{"activity/read"}},
		{"known-absent-activity", "C-new-head", func(c *layoutLaunchCapture) { c.Activity.Found = false }, []string{"activity/store"}},
		{"stale-stored-activity", "C-new-head", func(c *layoutLaunchCapture) { c.Activity.Report.At = first.Activity.Report.At }, []string{"activity/store"}},
		{"wrong-ready-generation", "C-new-head", func(c *layoutLaunchCapture) {
			for i := range c.API {
				if strings.HasSuffix(c.API[i].Route, "/ready") {
					c.API[i].RequestGeneration++
				}
			}
		}, []string{"ready"}},
		{"wrong-ready-status", "C-new-head", func(c *layoutLaunchCapture) {
			for i := range c.API {
				if strings.HasSuffix(c.API[i].Route, "/ready") {
					c.API[i].Status = 409
				}
			}
		}, []string{"ready"}},
		{"wrong-registration-session", "C-new-head", func(c *layoutLaunchCapture) {
			for i := range c.API {
				if strings.HasSuffix(c.API[i].Route, "/register") {
					c.API[i].Session = "another-session"
				}
			}
		}, []string{"ready"}},
		{"wrong-activity-generation", "C-new-head", func(c *layoutLaunchCapture) {
			for i := range c.API {
				if strings.HasSuffix(c.API[i].Route, "/activity") {
					c.API[i].Generation++
				}
			}
		}, []string{"activity/API"}},
		{"wrong-activity-secret-fence", "C-new-head", func(c *layoutLaunchCapture) {
			for i := range c.API {
				if strings.HasSuffix(c.API[i].Route, "/activity") {
					c.API[i].GenerationSource = "request"
				}
			}
		}, []string{"activity/API"}},
		{"different-kept-pod", "A-resumed-older", func(c *layoutLaunchCapture) { c.Pod.UID = "another-pod" }, []string{"image/pod"}},
		{"corrupt-prefix", "A-resumed-older", func(c *layoutLaunchCapture) { c.PodLogBeforeHash = strings.Repeat("0", 64) }, []string{"turn/prefix"}},
		{"missing-prefix", "A-resumed-older", func(c *layoutLaunchCapture) { c.PodLogBeforeBytes = 0; c.PodLogBeforeHash = "" }, []string{"turn/prefix"}},
		{"stale-marker-turn", "A-resumed-older", func(c *layoutLaunchCapture) { c.LastTurnStart = first.LastTurnStart; c.LastTurnEnd = first.LastTurnEnd }, []string{"turn/typed", "turn/raw", "hooks/Stop", "activity/API", "activity/store"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			assert(t, readLayoutEvidence(mutateCapture(t, row.launch, row.change), row.launch, image, first), row.want...)
		})
	}
	// A capture wraps the binary of the per-platform package of its pod's machine, and its bridge
	// line names that binary or the generation's link to it (claudeCodeBinary,
	// internal/runtime/sandbox): the recorded launch retargeted to the link, to linux-arm64, or to
	// both still passes; a bridge line naming another generation's link or the other platform's
	// binary, or a wrapped package of a machine the image does not run on, does not.
	headCapture, err := fs.ReadFile(files, "launches/C-new-head/capture.json")
	if err != nil {
		t.Fatal(err)
	}
	var head layoutLaunchCapture
	if err := json.Unmarshal(headCapture, &head); err != nil {
		t.Fatal(err)
	}
	headDir := layoutClaudeGenDir(claim.RoleImplementer, head.Generation)
	x64, arm64 := headDir+"/node_modules/@anthropic-ai/claude-code-linux-x64/claude", headDir+"/node_modules/@anthropic-ai/claude-code-linux-arm64/claude"
	retarget := func(t *testing.T, base fs.FS, file, from, to string) fs.FS {
		t.Helper()
		key := "launches/C-new-head/" + file
		body, err := fs.ReadFile(base, key)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(body, []byte(from)) {
			t.Fatalf("%s names no %s", key, from)
		}
		return layoutEvidenceOverlay{FS: base, name: key, body: bytes.ReplaceAll(body, []byte(from), []byte(to))}
	}
	for _, row := range []struct {
		name, bridge, wrapped string
		want                  []string
	}{
		{"bridge-started-the-generation-link", headDir + "/claude", x64, nil},
		{"aarch64-capture", arm64, arm64, nil},
		{"aarch64-capture-through-the-link", headDir + "/claude", arm64, nil},
		{"bridge-started-another-generations-link", layoutClaudeGenDir(claim.RoleImplementer, head.Generation-1) + "/claude", x64, []string{"turn/raw"}},
		{"bridge-started-the-other-platforms-binary", arm64, x64, []string{"turn/raw"}},
		{"capture-of-another-platform", headDir + "/node_modules/@anthropic-ai/claude-code-linux-riscv64/claude", headDir + "/node_modules/@anthropic-ai/claude-code-linux-riscv64/claude", []string{"metadata"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := retarget(t, files, "pod.log", x64+" (pid", row.bridge+" (pid")
			if row.wrapped != x64 {
				changed = retarget(t, changed, "metadata.json", x64+".real", row.wrapped+".real")
			}
			assert(t, readLayoutEvidence(changed, "C-new-head", image, first), row.want...)
		})
	}
	// Keep the control's own epoch and argv association while isolating its missing-hook guard.
	t.Run("actual-control-with-correct-legacy-argv", func(t *testing.T) {
		control, controlImage, _ := fixture(t, "control")
		key := "launches/A-new-older/argv.nul"
		body, err := fs.ReadFile(control, key)
		if err != nil {
			t.Fatal(err)
		}
		words := bytes.Split(body[:len(body)-1], []byte{0})
		var kept [][]byte
		plugins := 0
		for i := 0; i < len(words); i++ {
			if string(words[i]) == "--plugin-dir" {
				i++
				plugins++
				if plugins == 1 {
					kept = append(kept, []byte("--plugin-dir"), []byte("/opt/legion/claude-envoy"))
				}
				if plugins == 2 {
					kept = append(kept, []byte("--plugin-dir"), []byte("/opt/legion/claude-envoy/legion"))
				}
			} else {
				kept = append(kept, words[i])
			}
		}
		fixed := layoutEvidenceOverlay{FS: control, name: key, body: append(bytes.Join(kept, []byte{0}), 0)}
		assert(t, readLayoutEvidence(fixed, "A-new-older", controlImage, nil), "hooks/load", "hooks/Stop", "activity/API", "activity/store")
	})
	for _, file := range []string{"capture.json", "metadata.json", "argv.nul", "debug.log", "pod.log"} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("failed-read/%s/late=%v", file, late), func(t *testing.T) {
				key := "launches/C-new-head/" + file
				broken := layoutEvidenceOverlay{FS: files, name: key, readErr: errors.New("fixture read failed"), late: late}
				assert(t, readLayoutEvidence(broken, "C-new-head", image, first), "read/"+file)
			})
		}
	}
	t.Run("failed-close-after-good-debug", func(t *testing.T) {
		key := "launches/C-new-head/debug.log"
		broken := layoutEvidenceOverlay{FS: files, name: key, closeErr: errors.New("fixture close failed")}
		assert(t, readLayoutEvidence(broken, "C-new-head", image, first), "read/debug.log")
	})
	t.Run("failed-image-identity-read", func(t *testing.T) {
		broken := layoutEvidenceOverlay{FS: files, name: "images/head/cri-identity.json", readErr: errors.New("image identity read failed")}
		assert(t, readLayoutEvidence(broken, "C-new-head", image, first), "read/images/head/cri-identity.json")
	})
	t.Run("NUL-preserves-one-word-with-spaces", func(t *testing.T) {
		changed := mutate(t, "C-new-head", "argv.nul", func(b []byte) []byte { return append(b, []byte("--model\x00a model with spaces\x00")...) })
		assert(t, readLayoutEvidence(changed, "C-new-head", image, first))
	})
}

type layoutEvidenceOverlay struct {
	fs.FS
	name     string
	body     []byte
	readErr  error
	closeErr error
	late     bool
}

func (f layoutEvidenceOverlay) Open(name string) (fs.File, error) {
	if name != f.name {
		return f.FS.Open(name)
	}
	if f.readErr == nil && f.closeErr == nil {
		return fstest.MapFS{name: &fstest.MapFile{Data: f.body}}.Open(name)
	}
	if f.readErr != nil && !f.late {
		return nil, f.readErr
	}
	original, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return &layoutLateReadError{File: original, err: f.readErr, closeErr: f.closeErr}, nil
}

type layoutLateReadError struct {
	fs.File
	err, closeErr error
}

func (f *layoutLateReadError) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	if err == io.EOF && f.err != nil {
		err = f.err
	}
	return n, err
}

func (f *layoutLateReadError) Close() error { return errors.Join(f.File.Close(), f.closeErr) }

const layoutOlderImage = "ghcr.io/cybermonklabs/legion-worker@sha256:fda4e706d26a5b15a9a5b5dd8bf4f644e3c09fd6605c28ee2607d3fc8d632632"
const layoutPodCaptureRoot = "/legion/scratch/claude-plugin-layout"
const layoutLogLimit = 32 << 20
const layoutStallTimer = "7200000"

var layoutStallTimers = []string{"LEGION_STALL_RESUME_MS", "LEGION_STALL_REMINDER_MS", "LEGION_STALL_WAITING_MS"}

type layoutLaunchCapture struct {
	Name              string                `json:"name"`
	Claim             claim.Token           `json:"claim"`
	Role              claim.Role            `json:"role"`
	Generation        uint64                `json:"generation"`
	Session           string                `json:"session"`
	ConfiguredImage   string                `json:"configuredImage"`
	Pod               layoutPodCapture      `json:"pod"`
	TaskMarker        string                `json:"taskMarker"`
	DeliveredAt       time.Time             `json:"deliveredAt"`
	MarkerRequests    int                   `json:"markerRequests"`
	LastTurnStart     *time.Time            `json:"lastTurnStart"`
	LastTurnEnd       *time.Time            `json:"lastTurnEnd"`
	ClaimState        string                `json:"claimState"`
	API               []layoutAPIAnswer     `json:"api"`
	Activity          layoutActivityCapture `json:"activity"`
	PodLogBeforeBytes int64                 `json:"podLogBeforeBytes,omitempty"`
	PodLogBeforeHash  string                `json:"podLogBeforeSHA256,omitempty"`
	CapturedAt        time.Time             `json:"capturedAt"`
	Complete          bool                  `json:"complete"`
}

type layoutPodCapture struct {
	Name         string    `json:"name"`
	UID          string    `json:"uid"`
	Created      time.Time `json:"created"`
	Phase        string    `json:"phase"`
	RuntimeClass string    `json:"runtimeClass"`
	Image        string    `json:"image"`
	ImageID      string    `json:"imageID"`
	Restarts     int32     `json:"restarts"`
}

// ReadAt distinguishes a successful absent snapshot from an activity read that never ran.
type layoutActivityCapture struct {
	ReadAt time.Time            `json:"readAt"`
	Found  bool                 `json:"found"`
	Report layoutActivityReport `json:"report"`
}

type layoutActivityReport struct {
	At         time.Time
	Background bool
	Kinds      []string
}

// Activity has no generation on its wire; the live recorder associates its registration secret
// in memory and persists only the resulting generation, never the secret or its hash.
type layoutAPIAnswer struct {
	At                time.Time   `json:"at"`
	Route             string      `json:"route"`
	Method            string      `json:"method"`
	Status            int         `json:"status"`
	Claim             claim.Token `json:"claim,omitempty"`
	Session           string      `json:"session,omitempty"`
	Generation        uint64      `json:"generation,omitempty"`
	RequestGeneration uint64      `json:"requestGeneration,omitempty"`
	GenerationSource  string      `json:"generationSource,omitempty"`
	PluginContract    int         `json:"pluginContract,omitempty"`
	Unparsed          bool        `json:"unparsed,omitempty"`
}

type layoutWrapperCapture struct {
	Generation      string            `json:"generation"`
	Session         string            `json:"session"`
	Env             map[string]string `json:"env"`
	RealClaude      string            `json:"realClaude"`
	RealClaudeBytes int64             `json:"realClaudeBytes"`
	RealClaudeMode  uint32            `json:"realClaudeMode"`
	AddedArgv       []string          `json:"addedArgv"`
	DebugLog        string            `json:"debugLog"`
	DebugBoundary   string            `json:"debugBoundary"`
	StartedAt       time.Time         `json:"startedAt"`
}

type layoutImageIdentity struct {
	ID          string   `json:"id"`
	RepoDigests []string `json:"repoDigests"`
}

type layoutEvidenceVerdict struct {
	Name     string   `json:"name"`
	Pass     bool     `json:"pass"`
	Problems []string `json:"problems,omitempty"`
}

// The reader consumes the same directory shape from an artifact or embedded real excerpts.
// It reads every file to EOF before judging a good prefix, including stream and close errors.
func readLayoutEvidence(files fs.FS, name, headImage string, first *layoutLaunchCapture) layoutEvidenceVerdict {
	v := layoutEvidenceVerdict{Name: name}
	add := func(field string, err error) {
		if err != nil {
			v.Problems = append(v.Problems, field+": "+err.Error())
		}
	}
	dir := path.Join("launches", name)
	var c layoutLaunchCapture
	var m layoutWrapperCapture
	var identity layoutImageIdentity
	raw := make(map[string][]byte)
	for _, file := range []string{"capture.json", "metadata.json", "argv.nul", "debug.log", "pod.log"} {
		body, err := layoutEvidenceRead(files, path.Join(dir, file))
		if err == nil {
			switch file {
			case "capture.json":
				err = json.Unmarshal(body, &c)
			case "metadata.json":
				err = json.Unmarshal(body, &m)
			default:
				raw[file] = body
			}
		}
		add("read/"+file, err)
	}
	arm := "older"
	if name == "C-new-head" || name == "D-deployment-head" {
		arm = "head"
	}
	imageFile := "images/" + arm + "/cri-identity.json"
	body, err := layoutEvidenceRead(files, imageFile)
	if err == nil {
		err = json.Unmarshal(body, &identity)
	}
	add("read/"+imageFile, err)
	if len(v.Problems) != 0 {
		return v
	}

	require := func(field string, ok bool, detail string) {
		if !ok {
			add(field, errors.New(detail))
		}
	}
	var role claim.Role
	switch name {
	case "A-new-older", "A-resumed-older", "C-new-head":
		role = "implementer"
	case "B-deployment-older", "D-deployment-head":
		role = "checker"
	}
	require("launch", role != "" && c.Role == role && c.Claim == claim.Token(c.Pod.Name+"-"+string(role)) &&
		c.Name == name && c.Complete && c.Claim != "" && c.Generation > 0 && c.Session != "" &&
		!c.CapturedAt.IsZero() && !c.DeliveredAt.IsZero() && c.CapturedAt.After(c.DeliveredAt) &&
		strings.HasPrefix(c.TaskMarker, "claude-layout-"+name+"-") && len(c.TaskMarker) > len("claude-layout-"+name+"-") &&
		c.MarkerRequests > 0 && c.ClaimState == "idle", "incomplete launch, marker, claim, role, generation or session association")
	require("image/pod", layoutEvidencePod(c, name, headImage, first, identity), "image identity, configured image or new/kept pod/session/generation association differs")
	require("metadata", layoutEvidenceMetadata(c, m, role), "wrapper role/generation/session, executable, explicit debug boundary, epoch or effective stall values differ")
	add("argv/layout", layoutEvidenceArgv(raw["argv.nul"], c))

	typedTurn := c.LastTurnStart != nil && c.LastTurnEnd != nil &&
		!c.LastTurnStart.IsZero() && !c.LastTurnEnd.IsZero() &&
		!c.LastTurnStart.Before(c.DeliveredAt) && !c.LastTurnEnd.Before(*c.LastTurnStart) &&
		!c.LastTurnEnd.After(c.CapturedAt)
	require("turn/typed", typedTurn, "marker has no fresh completed typed turn")
	pod := raw["pod.log"]
	prefixOK := c.PodLogBeforeBytes == 0 && c.PodLogBeforeHash == ""
	if name == "A-resumed-older" {
		prefixOK = c.PodLogBeforeBytes > 0 && c.PodLogBeforeBytes < int64(len(pod))
		if prefixOK {
			prefix := pod[:c.PodLogBeforeBytes]
			prefixOK = prefix[len(prefix)-1] == '\n' && fmt.Sprintf("%x", sha256.Sum256(prefix)) == c.PodLogBeforeHash
			pod = pod[c.PodLogBeforeBytes:]
		}
	}
	require("turn/prefix", prefixOK, "pre-resume cumulative log byte boundary or SHA-256 differs")
	turn, turnErr := layoutEvidenceTurn(pod, c, m, first, role)
	add("turn/raw", turnErr)
	epoch, load, stop := layoutEvidenceHooks(raw["debug.log"], c, m, turn)
	add("hooks/epoch", epoch)
	add("hooks/load", load)
	add("hooks/Stop", stop)

	var registered, ready bool
	var registrationAt time.Time
	for _, answer := range c.API {
		if layoutEvidenceAPI(answer, c, m) && answer.Route == "/legion/v1/claims/register" && answer.Status == 200 &&
			answer.GenerationSource == "registration-response" && answer.RequestGeneration == 0 && answer.PluginContract > 0 &&
			!answer.At.After(c.DeliveredAt) {
			registered, registrationAt = true, answer.At
		}
	}
	for _, answer := range c.API {
		if layoutEvidenceAPI(answer, c, m) && answer.Route == "/legion/v1/claims/ready" && answer.Status == 204 &&
			answer.GenerationSource == "request" && answer.RequestGeneration == c.Generation &&
			!answer.At.Before(registrationAt) && !answer.At.After(c.DeliveredAt) {
			ready = true
		}
	}
	require("ready", registered && ready, "no associated registration 200 and request-generation ready 204 before marker delivery")
	activityRead := !c.Activity.ReadAt.IsZero() && !c.Activity.ReadAt.Before(c.DeliveredAt) && !c.Activity.ReadAt.After(c.CapturedAt) &&
		(c.LastTurnEnd == nil || !c.Activity.ReadAt.Before(*c.LastTurnEnd))
	require("activity/read", activityRead, "activity snapshot read time is unknown or outside the completed capture")
	activityAPI := false
	for _, answer := range c.API {
		if layoutEvidenceAPI(answer, c, m) && answer.Route == "/legion/v1/claims/activity" && answer.Status == 204 &&
			answer.GenerationSource == "registration-secret" && answer.RequestGeneration == 0 && typedTurn &&
			!answer.At.Before(*c.LastTurnStart) && !answer.At.After(*c.LastTurnEnd) {
			activityAPI = true
		}
	}
	require("activity/API", activityAPI, "no marker-turn activity 204 fenced to this claim/session/registration generation")
	stored := c.Activity.Found && typedTurn && !c.Activity.Report.At.IsZero() &&
		!c.Activity.Report.At.Before(*c.LastTurnStart) && !c.Activity.Report.At.After(*c.LastTurnEnd)
	require("activity/store", stored, "no stored activity report for the captured generation's marker turn")
	v.Pass = len(v.Problems) == 0
	return v
}

func layoutEvidenceRead(files fs.FS, name string) ([]byte, error) {
	file, err := files.Open(name)
	if err != nil {
		return nil, err
	}
	body, readErr := io.ReadAll(io.LimitReader(file, layoutLogLimit+1))
	err = errors.Join(readErr, file.Close())
	if len(body) > layoutLogLimit {
		err = errors.Join(err, fmt.Errorf("input exceeds %d bytes", layoutLogLimit))
	}
	return body, err
}

func layoutImageDigest(image string) string {
	if _, digest, ok := strings.Cut(image, "@"); ok {
		return digest
	}
	if _, digest, ok := strings.Cut(image, "://"); ok {
		return digest
	}
	return image
}

func layoutEvidenceDigest(image string) bool {
	digest := layoutImageDigest(image)
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		return false
	}
	for _, c := range strings.TrimPrefix(digest, "sha256:") {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func layoutEvidencePod(c layoutLaunchCapture, name, headImage string, first *layoutLaunchCapture, identity layoutImageIdentity) bool {
	image, configured := layoutOlderImage, headImage
	if name == "A-new-older" || name == "B-deployment-older" {
		configured = layoutOlderImage
	}
	if name == "C-new-head" || name == "D-deployment-head" {
		image = headImage
	}
	p := c.Pod
	if !layoutEvidenceDigest(headImage) || headImage == layoutOlderImage || c.ConfiguredImage != configured ||
		p.Name == "" || p.UID == "" || p.Created.IsZero() || p.Created.After(c.DeliveredAt) ||
		p.Phase != "Running" || p.RuntimeClass != "gvisor" || p.Restarts != 0 || p.Image != image || !layoutEvidenceDigest(p.ImageID) {
		return false
	}
	named, matches := false, layoutImageDigest(p.ImageID) == layoutImageDigest(identity.ID)
	for _, candidate := range identity.RepoDigests {
		named = named || candidate == image
		matches = matches || layoutImageDigest(p.ImageID) == layoutImageDigest(candidate)
	}
	if !named || !matches {
		return false
	}
	switch name {
	case "A-new-older":
		return first == nil
	case "A-resumed-older":
		return first != nil && c.Claim == first.Claim && c.Session == first.Session && c.Generation > first.Generation &&
			p.Name == first.Pod.Name && p.UID == first.Pod.UID && p.Created.Equal(first.Pod.Created) &&
			layoutImageDigest(p.ImageID) == layoutImageDigest(first.Pod.ImageID) && c.DeliveredAt.After(first.CapturedAt)
	case "B-deployment-older", "C-new-head", "D-deployment-head":
		return first != nil && c.Claim != first.Claim && c.Session != first.Session && p.Name != first.Pod.Name && p.UID != first.Pod.UID
	}
	return false
}

// layoutClaudeGenDir is the directory a role's generation installs Claude Code into in a capture's
// pod (claudeCodeGenDir, internal/runtime/sandbox).
func layoutClaudeGenDir(role claim.Role, generation uint64) string {
	return "/legion/scratch/state/" + string(role) + "/legion-claude-code/g" + strconv.FormatUint(generation, 10)
}

// The wrapper wraps the binary of the per-platform package of the pod's machine: linux-x64 on an
// x86_64 node, linux-arm64 on an aarch64 one.
func layoutEvidenceMetadata(c layoutLaunchCapture, m layoutWrapperCapture, role claim.Role) bool {
	generation := strconv.FormatUint(c.Generation, 10)
	debug := layoutPodCaptureRoot + "/" + string(role) + "/g" + generation + "/debug.log"
	state := "/legion/scratch/state/" + string(role)
	packages := layoutClaudeGenDir(role, c.Generation) + "/node_modules/@anthropic-ai/"
	realClaude := m.RealClaude == packages+"claude-code-linux-x64/claude.real" || m.RealClaude == packages+"claude-code-linux-arm64/claude.real"
	if m.Generation != generation || m.Session != c.Session || m.Env["LEGION_GENERATION"] != generation ||
		m.Env["LEGION_CLAUDE_SESSION_ID"] != c.Session || m.Env["LEGION_ROLE"] != string(role) ||
		m.Env["XDG_STATE_HOME"] != state || m.Env["CLAUDE_CONFIG_DIR"] != state+"/claude" ||
		!realClaude || m.RealClaudeBytes <= 0 ||
		m.RealClaudeMode&0170000 != 0100000 || m.RealClaudeMode&0111 == 0 ||
		m.DebugLog != debug || m.DebugBoundary != "generation-local-explicit-file" ||
		!slices.Equal(m.AddedArgv, []string{"--debug", "--debug-file", debug}) ||
		m.StartedAt.IsZero() || m.StartedAt.Before(c.Pod.Created) || m.StartedAt.After(c.DeliveredAt) {
		return false
	}
	for _, variable := range layoutStallTimers {
		if m.Env[variable] != layoutStallTimer {
			return false
		}
	}
	return true
}

func layoutEvidenceArgv(body []byte, c layoutLaunchCapture) error {
	if len(body) == 0 || body[len(body)-1] != 0 {
		return errors.New("argv is empty or lacks its final NUL")
	}
	words := strings.Split(string(body[:len(body)-1]), "\x00")
	var plugins []string
	sessionFlags, mcpFlags, promptFlags := 0, 0, 0
	generation := strconv.FormatUint(c.Generation, 10)
	for i := 0; i < len(words); i++ {
		word := words[i]
		if word == "" {
			return errors.New("argv contains an empty word")
		}
		if strings.HasPrefix(word, "--plugin-dir=") {
			return errors.New("plugin flag is not a complete NUL-delimited flag/value pair")
		}
		switch word {
		case "--plugin-dir", "--session-id", "--resume", "--mcp-config", "--append-system-prompt-file",
			"--input-format", "--output-format", "--thinking-display", "--permission-mode", "--model":
			if i+1 == len(words) || words[i+1] == "" || strings.HasPrefix(words[i+1], "-") {
				return fmt.Errorf("incomplete %s flag", word)
			}
			i++
			value := words[i]
			switch word {
			case "--plugin-dir":
				plugins = append(plugins, value)
			case "--session-id", "--resume":
				sessionFlags++
				if value != c.Session || (word == "--resume") != (c.Name == "A-resumed-older") {
					return errors.New("argv session or resume flag differs")
				}
			case "--mcp-config":
				mcpFlags++
				if value != "/var/run/legion/private/g"+generation+"/claude-mcp.json" {
					return errors.New("argv MCP generation differs")
				}
			case "--append-system-prompt-file":
				promptFlags++
				if value != "/var/run/legion/private/g"+generation+"/system-prompt.md" {
					return errors.New("argv prompt generation differs")
				}
			}
		case "-p", "--verbose", "--replay-user-messages", "--strict-mcp-config":
		default:
			return fmt.Errorf("unrecognized or unpaired argv word %q", word)
		}
	}
	expected := []string{"/opt/legion/claude-envoy", "/opt/legion/claude-envoy/legion"}
	if c.Name == "C-new-head" {
		expected = []string{"/opt/legion/claude-envoy", "/opt/legion/claude-envoy/legion/roles/implementer/legion",
			"/opt/legion/claude-envoy/legion/roles/implementer/superpowers", "/opt/legion/claude-envoy/legion/roles/implementer/compound-engineering"}
	} else if c.Name == "D-deployment-head" {
		expected = []string{"/opt/legion/claude-envoy", "/opt/legion/claude-envoy/legion/roles/implementer/legion"}
	}
	if !slices.Equal(plugins, expected) || sessionFlags != 1 || mcpFlags != 1 || promptFlags != 1 {
		return fmt.Errorf("plugin directories %q, want exactly %q in order; session/MCP/prompt counts %d/%d/%d", plugins, expected, sessionFlags, mcpFlags, promptFlags)
	}
	return nil
}

type layoutEvidenceTurnSpan struct{ start, end time.Time }

func layoutEvidenceTimed(line string) (time.Time, string, error) {
	stamp, text, ok := strings.Cut(line, " ")
	if !ok {
		return time.Time{}, "", errors.New("line has no timestamp separator")
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	return at, text, err
}

// The bridge's line names the path it started: the generation's `claude` link to the binary the
// wrapper wraps (claudeCodeBinary, internal/runtime/sandbox), or that binary itself, as the
// captures under testdata/claude-plugin-layout name it; either starts this generation's wrapped
// binary.
func layoutEvidenceTurn(body []byte, c layoutLaunchCapture, m layoutWrapperCapture, first *layoutLaunchCapture, role claim.Role) (layoutEvidenceTurnSpan, error) {
	var turn layoutEvidenceTurnSpan
	var start time.Time
	bridge, completed := false, 0
	bridgePrefix := string(role) + ": [claude-bridge] started "
	link, wrapped := layoutClaudeGenDir(role, c.Generation)+"/claude", strings.TrimSuffix(m.RealClaude, ".real")
	startEvent, endEvent := string(role)+": agent_start", string(role)+": agent_end"
	startSuffix, endSuffix := " "+startEvent, " "+endEvent
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.Contains(line, bridgePrefix) && !strings.HasSuffix(line, startSuffix) && !strings.HasSuffix(line, endSuffix) {
			continue
		}
		at, text, err := layoutEvidenceTimed(line)
		if err != nil {
			return turn, fmt.Errorf("pod event timestamp: %w", err)
		}
		if strings.HasPrefix(text, bridgePrefix) {
			binary, rest, ok := strings.Cut(strings.TrimPrefix(text, bridgePrefix), " (pid ")
			_, session, sessionOK := strings.Cut(rest, ") for session ")
			if ok && sessionOK && (binary == link || binary == wrapped) && session == c.Session &&
				!at.Before(c.Pod.Created) && !at.After(m.StartedAt) &&
				(c.Name != "A-resumed-older" || first != nil && at.After(first.CapturedAt)) {
				bridge = true
			}
			continue
		}
		if at.Before(c.DeliveredAt) || at.After(c.CapturedAt) {
			continue
		}
		if text == startEvent {
			if !start.IsZero() {
				return turn, errors.New("nested fresh agent_start without agent_end")
			}
			start = at
		} else if text == endEvent && !start.IsZero() {
			if at.Before(start) {
				return turn, errors.New("agent_end precedes agent_start")
			}
			if c.LastTurnStart != nil && c.LastTurnEnd != nil && !start.After(*c.LastTurnEnd) && !at.Before(*c.LastTurnStart) {
				turn = layoutEvidenceTurnSpan{start, at}
				completed++
			}
			start = time.Time{}
		}
	}
	// Pod and daemon timestamps describe opposite sides of a stream, so their intervals must
	// overlap, not match to a guessed millisecond tolerance.
	if !bridge || completed != 1 || !start.IsZero() {
		return turn, errors.New("no unique fresh completed roles-container turn with this generation's bridge/session")
	}
	return turn, nil
}

func layoutEvidenceHooks(body []byte, c layoutLaunchCapture, m layoutWrapperCapture, turn layoutEvidenceTurnSpan) (error, error, error) {
	var epochErr error
	loads, expectedLoads := 0, 0
	plugin := "/opt/legion/claude-envoy/legion"
	if c.Name == "C-new-head" || c.Name == "D-deployment-head" {
		plugin += "/roles/implementer/legion"
	}
	expected := "[DEBUG] Read hooks.json for plugin legion (enabled=true): " + plugin + "/hooks/hooks.json"
	var pending time.Time
	stopped := false
	fresh := func(at time.Time) bool {
		return c.LastTurnStart != nil && c.LastTurnEnd != nil && !turn.start.IsZero() && !turn.end.IsZero() &&
			!at.Before(c.DeliveredAt) && !at.Before(*c.LastTurnStart) && !at.After(*c.LastTurnEnd) &&
			!at.Before(turn.start) && !at.After(turn.end)
	}
	for _, line := range strings.Split(string(body), "\n") {
		relevant := strings.Contains(line, "Read hooks.json for plugin legion ") ||
			strings.Contains(line, "Hooks: mcp_tool calling ") || strings.Contains(line, `"Hook `) || strings.Contains(line, "Hooks: Stop [")
		if !relevant {
			continue
		}
		at, text, err := layoutEvidenceTimed(line)
		if err != nil || at.Before(m.StartedAt) || at.After(c.CapturedAt) {
			epochErr = errors.New("debug timestamp is malformed or outside this generation's wrapper epoch")
		}
		if strings.Contains(line, "Read hooks.json for plugin legion ") {
			loads++
			if err == nil && text == expected && !at.After(c.DeliveredAt) {
				expectedLoads++
			}
		}
		if strings.HasPrefix(text, "[DEBUG] Hooks: mcp_tool calling ") {
			pending = time.Time{}
			// The captured image's Stop input has four fields; UserPromptSubmit has two.
			// An Envoy shell Stop result must never complete a UserPromptSubmit call.
			if text == "[DEBUG] Hooks: mcp_tool calling legion/legion_phase_hook with 4 arg(s)" && err == nil && fresh(at) {
				pending = at
			}
		} else if strings.HasPrefix(text, "[DEBUG] \"Hook ") {
			var result string
			if json.Unmarshal([]byte(strings.TrimPrefix(text, "[DEBUG] ")), &result) == nil &&
				result == "Hook Stop (Stop) success:\n{}" && !pending.IsZero() && !at.Before(pending) && fresh(at) {
				stopped = true
			}
			pending = time.Time{}
		} else if strings.HasPrefix(text, "[DEBUG] Hooks: Stop [") {
			pending = time.Time{}
		}
	}
	var loadErr, stopErr error
	if loads != 1 || expectedLoads != 1 {
		loadErr = fmt.Errorf("Legion hooks.json loads=%d, exact expected path loads=%d; want one %s/hooks/hooks.json", loads, expectedLoads, plugin)
	}
	if !stopped {
		stopErr = errors.New("no four-argument Legion phase-hook Stop call and its successful result in the marker turn")
	}
	return epochErr, loadErr, stopErr
}

func layoutEvidenceAPI(a layoutAPIAnswer, c layoutLaunchCapture, m layoutWrapperCapture) bool {
	return !a.Unparsed && a.Method == "POST" && a.Claim == c.Claim && a.Session == c.Session &&
		a.Generation == c.Generation && !a.At.IsZero() && !a.At.Before(m.StartedAt) && !a.At.After(c.CapturedAt)
}
