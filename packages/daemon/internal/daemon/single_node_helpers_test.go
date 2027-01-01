package daemon

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

type singleNodeInputs struct {
	Expect, TreeStopControl string
	AdmissionCap            int
}

func parseSingleNodeInputs(scenario, expect, control string) (singleNodeInputs, error) {
	const usage = "usage: LEGION_E2E_EXPECT=refused|two-merges only for two-merges, LEGION_E2E_TREE_STOP_CONTROL=child-left-running only for tree-stop"
	if expect != "" && (scenario != "two-merges" || expect != "refused" && expect != "two-merges") ||
		control != "" && (scenario != "tree-stop" || control != "child-left-running") {
		return singleNodeInputs{}, fmt.Errorf("%s (scenario %s, expect %q, control %q)", usage, scenario, expect, control)
	}
	inputs := singleNodeInputs{Expect: expect, TreeStopControl: control, AdmissionCap: 1}
	switch scenario {
	case "tree-stop":
		inputs.AdmissionCap = 3
	case "two-merges":
		inputs.Expect = cmp.Or(expect, "two-merges")
	}
	return inputs, nil
}

func singleNodeProjectKey() string {
	var draw [4]byte
	rand.Read(draw[:])
	return "SN" + strings.ToUpper(hex.EncodeToString(draw[:]))
}

func singleNodeToolchainHomes(operator, rustup, cargo, state string) map[string]string {
	return map[string]string{
		"RUSTUP_HOME":     cmp.Or(rustup, filepath.Join(operator, ".rustup")),
		"CARGO_HOME":      cmp.Or(cargo, filepath.Join(operator, ".cargo")),
		"XDG_CONFIG_HOME": filepath.Join(state, "home", ".config"),
	}
}

func singleNodeClaimRunning(c api.OperatorClaim) bool { return c.State == "running" && !c.ProcessGone }

type singleNodeSession struct{ Issue, Role, Token, Session, Pane string }

func singleNodeLiveClaims(claims []api.OperatorClaim, issue string, paneAlive func(string) bool) []singleNodeSession {
	var live []singleNodeSession
	for _, c := range claims {
		if c.Issue == issue && singleNodeClaimRunning(c) && c.Session != "" && c.Locator != nil && c.Locator.Tmux != nil && paneAlive(c.Locator.Tmux.Pane) {
			live = append(live, singleNodeSession{Issue: issue, Role: string(c.Role), Token: string(c.Token), Session: c.Session, Pane: c.Locator.Tmux.Pane})
		}
	}
	return live
}

func singleNodeStillLive(claims []api.OperatorClaim, session singleNodeSession, paneAlive func(string) bool) bool {
	return slices.ContainsFunc(claims, func(c api.OperatorClaim) bool {
		return string(c.Token) == session.Token && c.Session == session.Session && singleNodeClaimRunning(c)
	}) && paneAlive(session.Pane)
}

func singleNodeEnded(claims []api.OperatorClaim, session singleNodeSession, paneAlive func(string) bool) bool {
	return !slices.ContainsFunc(claims, func(c api.OperatorClaim) bool {
		return string(c.Token) == session.Token && singleNodeClaimRunning(c)
	}) && !paneAlive(session.Pane)
}

func TestSingleNodeInputs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, scenario, expect, control string
		want                            singleNodeInputs
	}{
		{"tree-stop default", "tree-stop", "", "", singleNodeInputs{AdmissionCap: 3}},
		{"tree-stop control", "tree-stop", "", "child-left-running", singleNodeInputs{TreeStopControl: "child-left-running", AdmissionCap: 3}},
		{"two-merges default", "two-merges", "", "", singleNodeInputs{Expect: "two-merges", AdmissionCap: 1}},
		{"two-merges refused", "two-merges", "refused", "", singleNodeInputs{Expect: "refused", AdmissionCap: 1}},
		{"unknown control", "tree-stop", "", "left-running", singleNodeInputs{}},
		{"wrong expectation", "tree-stop", "refused", "", singleNodeInputs{}},
		{"combined controls", "two-merges", "refused", "child-left-running", singleNodeInputs{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseSingleNodeInputs(row.scenario, row.expect, row.control)
			if row.want == (singleNodeInputs{}) {
				if err == nil || !strings.Contains(err.Error(), "usage:") || !strings.Contains(err.Error(), "LEGION_E2E_EXPECT") ||
					!strings.Contains(err.Error(), "LEGION_E2E_TREE_STOP_CONTROL") {
					t.Fatalf("invalid inputs must refuse with usage naming both variables: %v", err)
				}
				return
			}
			if err != nil || got != row.want {
				t.Fatalf("parse scenario got %+v, %v, want %+v", got, err, row.want)
			}
		})
	}
}

func TestSingleNodeToolchainHomes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, rustup, cargo, wantRustup, wantCargo string }{
		{"defaults", "", "", "/operator/.rustup", "/operator/.cargo"},
		{"configured", "/toolchains/rust up", "/toolchains/cargo home", "/toolchains/rust up", "/toolchains/cargo home"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			homes := singleNodeToolchainHomes("/operator", row.rustup, row.cargo, "/work/state")
			var env []string
			for key, value := range homes {
				env = append(env, key+"="+value)
			}
			pane := tmux.PaneEnvironment(env, "/work/state")
			if pane["RUSTUP_HOME"] != row.wantRustup || pane["CARGO_HOME"] != row.wantCargo || pane["XDG_CONFIG_HOME"] != "/work/state/home/.config" {
				t.Fatalf("pane homes = %v", pane)
			}
		})
	}
}

func TestSingleNodeProjectKey(t *testing.T) {
	t.Parallel()
	pattern := regexp.MustCompile(`^SN[A-Z0-9]{8}$`)
	for range 100 {
		if key := singleNodeProjectKey(); !pattern.MatchString(key) {
			t.Fatalf("project key %q does not have SN and eight uppercase letters or digits", key)
		}
	}
}

func TestSingleNodeLiveClaims(t *testing.T) {
	t.Parallel()
	claims := singleNodeClaimFixture(t)
	live := singleNodeLiveClaims(claims, "SN-3", func(pane string) bool { return pane == "%live" })
	want := []singleNodeSession{{Issue: "SN-3", Role: "architect", Token: "c-live", Session: "s1", Pane: "%live"}}
	if !slices.Equal(live, want) {
		t.Fatalf("live child sessions = %+v, want %+v", live, want)
	}
}

func TestSingleNodeWatchedSession(t *testing.T) {
	t.Parallel()
	claims := singleNodeClaimFixture(t)
	live := singleNodeSession{Issue: "SN-3", Role: "architect", Token: "c-live", Session: "s1", Pane: "%live"}
	moved := live
	moved.Session = "s9"
	gone := live
	gone.Pane = "%dead"
	queued := slices.Clone(claims)
	queued[0].State = "queued"
	pane := func(id string) bool { return id == "%live" }
	for _, row := range []struct {
		name      string
		got, want bool
	}{
		{"same running session is live", singleNodeStillLive(claims, live, pane), true},
		{"changed session is no longer live", singleNodeStillLive(claims, moved, pane), false},
		{"running session with a live pane has not ended", singleNodeEnded(claims, live, pane), false},
		{"queued claim with a live pane has not ended", singleNodeEnded(queued, live, pane), false},
		{"queued claim with a dead pane has ended", singleNodeEnded(queued, gone, pane), true},
	} {
		if row.got != row.want {
			t.Errorf("%s: got %t, want %t", row.name, row.got, row.want)
		}
	}
}

func singleNodeClaimFixture(t *testing.T) []api.OperatorClaim {
	t.Helper()
	const fixture = `[
  {"token":"c-live","issue":"SN-3","role":"architect","state":"running","session":"s1","locator":{"tmux":{"pane":"%live"}}},
  {"token":"c-dead-pane","issue":"SN-3","role":"planner","state":"running","session":"s2","locator":{"tmux":{"pane":"%dead"}}},
  {"token":"c-starting","issue":"SN-3","role":"implementer","state":"starting","session":"s3","locator":{"tmux":{"pane":"%live"}}},
  {"token":"c-gone","issue":"SN-3","role":"tester","state":"running","session":"s4","processGone":true,"locator":{"tmux":{"pane":"%live"}}},
  {"token":"c-no-session","issue":"SN-3","role":"reviewer","state":"running","session":"","locator":{"tmux":{"pane":"%live"}}},
  {"token":"c-stored-word","issue":"SN-3","role":"merger","state":"working","session":"s6","locator":{"tmux":{"pane":"%live"}}},
  {"token":"p-live","issue":"SN-1","role":"architect","state":"running","session":"s7","locator":{"tmux":{"pane":"%live"}}}
]`
	var claims []api.OperatorClaim
	if err := json.Unmarshal([]byte(fixture), &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

var deliverySecretShapes = regexp.MustCompile(`(?:ghs_[-A-Za-z0-9_]+_[0-9]+|scratch-broker-token-[A-Z2-7]+|eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+|-----BEGIN (?:RSA )?PRIVATE KEY-----[\s\S]*?-----END (?:RSA )?PRIVATE KEY-----)`)

func scanEvidenceSecrets(root string, secrets []string) ([]string, error) {
	var leaks []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		clean := deliverySecretShapes.ReplaceAll(data, []byte("[credential removed]"))
		for _, secret := range secrets {
			if secret != "" {
				clean = bytes.ReplaceAll(clean, []byte(secret), []byte("[credential removed]"))
			}
		}
		if !bytes.Equal(data, clean) {
			leaks = append(leaks, path)
			return os.WriteFile(path, clean, 0o600)
		}
		return nil
	})
	return leaks, err
}

func TestSingleNodeScanEvidenceSecrets(t *testing.T) {
	t.Parallel()
	const secret = "fixture-model-key"
	for _, test := range []struct {
		name, body, want string
		leak             bool
	}{
		{"planted", "model=fixture-model-key app=ghs_fixture_123\n", "model=[credential removed] app=[credential removed]\n", true},
		{"clean", "model=redacted app=redacted\n", "model=redacted app=redacted\n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := filepath.Join(root, "logs")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "worker.log")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			var wantLeaks []string
			if test.leak {
				wantLeaks = []string{path}
			}
			leaks, err := scanEvidenceSecrets(root, []string{secret, ""})
			if err != nil || !slices.Equal(leaks, wantLeaks) {
				t.Fatalf("scan found %v, %v, want %v", leaks, err, wantLeaks)
			}
			body, err := os.ReadFile(path)
			if err != nil || string(body) != test.want {
				t.Fatalf("scanned file contents %q, %v, want %q", body, err, test.want)
			}
		})
	}
}

// singleNodeSocketHolders lists, in ascending order, every process with a descriptor for the
// socket that keeper describes, reading every /proc/<pid>/fd as the script's listening_holders
// did. It skips a process that exits during the scan or whose descriptors this user cannot read.
func singleNodeSocketHolders(keeper os.FileInfo) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var holders []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join("/proc", entry.Name(), "fd")
		fds, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", dir, err)
		}
		for _, fd := range fds {
			if info, err := os.Stat(filepath.Join(dir, fd.Name())); err == nil && os.SameFile(keeper, info) {
				holders = append(holders, pid)
				break
			}
		}
	}
	slices.Sort(holders)
	return holders, nil
}

// singleNodeHeldOnlyBy fails unless exactly pids hold the socket keeper describes, as the script's
// held_only_by did. This process keeps the socket, so a scan that does not find this process's own
// descriptor could not see the socket at all, and says so instead of reporting a holder set.
func singleNodeHeldOnlyBy(keeper os.FileInfo, pids ...int) error {
	holders, err := singleNodeSocketHolders(keeper)
	if err != nil {
		return err
	}
	if !slices.Contains(holders, os.Getpid()) {
		return fmt.Errorf("the /proc scan found no descriptor of this process (PID %d) for the kept socket, so it could not see the socket; holders seen: %v", os.Getpid(), holders)
	}
	want := slices.Compact(slices.Sorted(slices.Values(pids)))
	if !slices.Equal(holders, want) {
		return fmt.Errorf("the kept listening socket is held by %v, not by %v alone", holders, want)
	}
	return nil
}

func TestSingleNodeHeldOnlyBy(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	file, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	keeper, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := singleNodeHeldOnlyBy(keeper, os.Getpid()); err != nil {
		t.Fatalf("the keeper alone: %v", err)
	}
	// Planted second holder: a child given the socket as the daemon is given it.
	child := exec.Command("sleep", "60")
	child.ExtraFiles = []*os.File{file}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if err := singleNodeHeldOnlyBy(keeper, os.Getpid()); err == nil || !strings.Contains(err.Error(), strconv.Itoa(child.Process.Pid)) {
		t.Fatalf("the planted second holder PID %d went unseen: %v", child.Process.Pid, err)
	}
	if err := singleNodeHeldOnlyBy(keeper, os.Getpid(), child.Process.Pid); err != nil {
		t.Fatalf("the keeper and the child: %v", err)
	}
	// A file no process holds: the scan must say that it could not see it, not pass.
	unheld, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := singleNodeHeldOnlyBy(unheld, os.Getpid()); err == nil || !strings.Contains(err.Error(), "could not see") {
		t.Fatalf("a socket this process does not hold passed: %v", err)
	}
}

type singleNodeReview struct {
	ID          int64
	State, Body string
	User        struct{ Login string }
}

func singleNodeReviewIDs(rows []singleNodeReview, login, direct, posted string) (directIDs, postedIDs []int64) {
	for _, row := range rows {
		if row.User.Login != login || row.State != "COMMENTED" || row.ID <= 0 {
			continue
		}
		if row.Body == direct {
			directIDs = append(directIDs, row.ID)
		}
		if strings.HasPrefix(row.Body, posted+"\n\n<!-- legion: ") {
			postedIDs = append(postedIDs, row.ID)
		}
	}
	return
}

// singleNodePullReviews reads one pull request's reviews from the github-raw.json that
// scripts/e2e/daemon-writes.ts writes. That record also holds the arrays "activity" and "pulls",
// so only the "pull-<n>" entry is decoded, as the script's jq '.["pull-<n>"].reviews[]' read it.
func singleNodePullReviews(data []byte, pull int) ([]singleNodeReview, error) {
	var record map[string]json.RawMessage
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	entry, ok := record[fmt.Sprintf("pull-%d", pull)]
	if !ok {
		return nil, fmt.Errorf("no pull-%d entry", pull)
	}
	var reviews struct{ Reviews []singleNodeReview }
	if err := json.Unmarshal(entry, &reviews); err != nil {
		return nil, fmt.Errorf("decode pull-%d: %w", pull, err)
	}
	return reviews.Reviews, nil
}

func TestSingleNodePullReviews(t *testing.T) {
	t.Parallel()
	// The shape daemon-writes.ts writes: top-level arrays beside each pull request's object.
	raw := []byte(`{"activity":[{"ref":"refs/heads/legion/x"}],"pulls":[{"number":7}],
"pull-7":{"events":[],"comments":[],"reviews":[
{"id":11,"state":"COMMENTED","body":"direct","user":{"login":"app[bot]"}},
{"id":12,"state":"COMMENTED","body":"posted\n\n<!-- legion: r -->","user":{"login":"app[bot]"}}]}}`)
	reviews, err := singleNodePullReviews(raw, 7)
	if err != nil {
		t.Fatal(err)
	}
	direct, posted := singleNodeReviewIDs(reviews, "app[bot]", "direct", "posted")
	if !slices.Equal(direct, []int64{11}) || !slices.Equal(posted, []int64{12}) {
		t.Fatalf("direct %v, posted %v", direct, posted)
	}
	if _, err := singleNodePullReviews(raw, 8); err == nil {
		t.Fatal("a pull request the record lacks was read as having no reviews")
	}
	// The decode the port first used fails on this shape, which is why it was replaced.
	var whole map[string]struct{ Reviews []singleNodeReview }
	if err := json.Unmarshal(raw, &whole); err == nil {
		t.Fatal("decoding the whole record as pull request objects no longer fails; the control is stale")
	}
}
