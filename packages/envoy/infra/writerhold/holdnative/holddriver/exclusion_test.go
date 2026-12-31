//go:build linux

package holddriver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/infra/writerhold/holdnative"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testcheckout"
)

const runtimeDriverLabel = "//packages/envoy/infra/writerhold/holdnative/holddriver:holddriver_test"

// runtimeCaseConcurrency bounds case contention to the ARM CI runner's 4 CPUs.
const runtimeCaseConcurrency = 4

const runtimeCaseTimeout = 4 * time.Minute

// 2.15.4 is the release the clustered hub runs, and its server is testnats.HubImage's own, which
// that image's digest pins. 2.15.3, its earlier release, has no deployment pin left; its tarball's
// and binary's SHA-256 are its only pins.
var runtimeDeployments = []struct{ version, env, hub string }{
	{"2.15.4", "HOLDDRIVER_NATS_2_15_4", "clustered hub / testnats.HubImage"},
	{"2.15.3", "HOLDDRIVER_NATS_2_15_3", ""},
}

var runtimeCases = []string{
	"existing-client", "new-client", "reconnect", "new-ordinary-credential",
	"operator-auth-only", "queued-work", "server-originated-write", "unknown-row",
	"unenforcing-replica", "incomplete-restart", "unsupported-topology", "release", "abort",
}

type natsRelease struct {
	URL          string `json:"url"`
	SHA256       string `json:"sha256"`
	BinarySHA256 string `json:"binary_sha256"`
}

func TestRuntimeExclusion(t *testing.T) {
	pgDSN := ""
	for _, key := range []string{"BROKER_TEST_DATABASE_URL", "LEGION_TEST_PG_DSN", "DATABASE_URL"} {
		if pgDSN = strings.TrimSpace(os.Getenv(key)); pgDSN != "" {
			break
		}
	}
	if pgDSN == "" {
		t.Fatalf("runtime exclusion requires BROKER_TEST_DATABASE_URL (or LEGION_TEST_PG_DSN / DATABASE_URL)")
	}
	if os.Getenv("HOLDDRIVER_CIPHERD") == "" || os.Getenv("HOLDDRIVER_OIDC_ISSUER") == "" {
		t.Fatalf("HOLDDRIVER_CIPHERD and HOLDDRIVER_OIDC_ISSUER must name declared Bazel runfiles")
	}
	cipherd := testcheckout.Runfile(os.Getenv("HOLDDRIVER_CIPHERD"))
	issuer := testcheckout.Runfile(os.Getenv("HOLDDRIVER_OIDC_ISSUER"))
	for name, path := range map[string]string{"cipherd": cipherd, "dev-oidc-issuer": issuer} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s is missing or not an executable regular file: %q (%v)", name, path, err)
		}
		digest, err := fileSHA256(path)
		if err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		t.Logf("candidate binary=%s path=%s sha256=%s", name, path, digest)
	}
	driverPath, driverDigest, revision := driverIdentity()
	if driverPath == "" || driverDigest == "" {
		t.Fatalf("the driver executable and its SHA-256 are required: path=%q sha256=%q", driverPath, driverDigest)
	}
	revision = testcheckout.Revision(revision)
	t.Logf("candidate_revision=%s driver_label=%s driver_path=%s driver_sha256=%s", revision, runtimeDriverLabel, driverPath, driverDigest)

	raw, err := os.ReadFile("testdata/nats-server-releases.json")
	if err != nil {
		t.Fatalf("read declared nats-server release data: %v", err)
	}
	var releases map[string]map[string]natsRelease
	if err := json.Unmarshal(raw, &releases); err != nil {
		t.Fatalf("decode nats-server releases: %v", err)
	}
	runners := caseTable()
	if len(runners) != 13 {
		t.Fatalf("runtime case table has %d cases, want 13", len(runners))
	}
	first, last := firstFixedPort, lastFixedPort
	if window := os.Getenv("HOLDDRIVER_PORTS"); window != "" {
		low, high, _ := strings.Cut(window, "-")
		var lowErr, highErr error
		first, lowErr = strconv.Atoi(low)
		last, highErr = strconv.Atoi(high)
		if lowErr != nil || highErr != nil {
			t.Fatalf("HOLDDRIVER_PORTS %q is not <first port>-<last port>", window)
		}
	}
	ports, err := newFixedPortAllocator(kernelAutomaticPortRange, first, last)
	if err != nil {
		t.Fatalf("initialize runtime NATS ports: %v", err)
	}
	slots := make(chan struct{}, runtimeCaseConcurrency)
	for _, deployment := range runtimeDeployments {
		source := "no deployment pin: the clustered hub's earlier release"
		var server, digest string
		if deployment.hub != "" {
			requireHubImagePull(t)
			source = deployment.hub + " " + testnats.HubImage
			server, digest = natsServerRunfile(t, deployment.version, deployment.env)
		} else {
			platform := runtime.GOOS + "-" + runtime.GOARCH
			server, digest = declaredNATSServer(t, deployment.version, platform, deployment.env, releases[deployment.version][platform])
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		version, err := exec.CommandContext(ctx, server, "-v").CombinedOutput()
		cancel()
		if err != nil || strings.TrimSpace(string(version)) != "nats-server: v"+deployment.version {
			t.Fatalf("nats-server version: got %q (%v), want v%s", version, err, deployment.version)
		}
		t.Logf("server_binary_version=%s server_binary_sha256=%s deployment_source=%s", strings.TrimSpace(string(version)), digest, source)
		runCase := func(ctx context.Context, t *testing.T, name, form string, runner caseFunc) {
			cfg := driverConfig{natsBin: server, natsVersion: deployment.version,
				brokerBin: cipherd, issuerBin: issuer, workDir: t.TempDir(), pgDSN: pgDSN, ports: ports}
			cfg.deadline, _ = t.Deadline()
			report := caseReport{Case: name, Form: form, Version: deployment.version, Status: statusUnknown,
				DriverPath: driverPath, DriverSHA256: driverDigest, DriverRevision: revision, Evidence: map[string]any{}}
			started := time.Now()
			runner(ctx, cfg, &report)
			if stacks, ok := report.Evidence["stacks"]; ok {
				t.Logf("case=%s status=%s stacks=%v seconds=%.1f retries=%q", name, report.Status, stacks, time.Since(started).Seconds(), report.Evidence["retries"])
			}
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatalf("marshal caseReport: %v", err)
			}
			t.Logf("candidate_revision=%s driver_label=%s driver_sha256=%s server_version=%s server_sha256=%s deployment_source=%s server_membership=%+v auth_replica_membership=%+v", revision, runtimeDriverLabel, driverDigest, deployment.version, digest, source, report.Servers, report.AuthReplicas)
			t.Logf("caseReport=%s", raw)
			if report.Status != statusPass {
				subtest := name
				if form != "" {
					subtest += "/" + form
				}
				t.Fatalf("runtime case %s/%s status=%s assertion=%s step=%s detail=%s", deployment.version, subtest, report.Status, report.Assertion, report.Step, report.Detail)
			}
		}
		for _, name := range runtimeCases {
			t.Run(deployment.version+"/"+name, func(t *testing.T) {
				t.Parallel()
				slots <- struct{}{}
				t.Cleanup(func() { <-slots })

				runner, ok := runners[name]
				if !ok {
					t.Fatalf("missing runtime case %q", name)
				}
				ctx, cancel := context.WithTimeout(t.Context(), runtimeCaseTimeout)
				defer cancel()
				if runner.forms == nil {
					runCase(ctx, t, name, "", runner.run)
					return
				}
				for _, form := range runner.forms {
					t.Run(form, func(t *testing.T) {
						runCase(ctx, t, name, form, func(ctx context.Context, cfg driverConfig, report *caseReport) {
							runner.runForm(ctx, cfg, form, report)
						})
					})
				}
			})
		}
	}
}

// TestEachRuntimeCaseRunsInOnePart is the census of TestRuntimeExclusion's parts, the targets
// runtime_parts.bzl declares beside holddriver_test, whose -test.run patterns
// HOLDDRIVER_RUNTIME_PARTS lists. TestRuntimeExclusion runs each case of caseTable under each
// release of runtimeDeployments as the subtest <release>/<case>, and a case with forms runs each
// form as the subtest <release>/<case>/<form> below it. Read as go test reads a pattern, split at
// its slashes and each element matched against the same level of a name, every case without forms
// and every form of a case with them must be selected by exactly one pattern under each release,
// and each pattern must select exactly one of them: a pattern that stops at a case with forms runs
// all its forms. runtimeCases, the cases TestRuntimeExclusion runs, must be caseTable's, each once,
// and each case of caseTable runs whole or by its forms, each named once. So the census fails when
// caseTable gains a case or a form that no part runs, and when a part names a case, a form or a
// release that TestRuntimeExclusion does not run.
func TestEachRuntimeCaseRunsInOnePart(t *testing.T) {
	t.Parallel()
	given, ok := os.LookupEnv("HOLDDRIVER_RUNTIME_PARTS")
	if !ok {
		t.Fatal("HOLDDRIVER_RUNTIME_PARTS lists no part of TestRuntimeExclusion: holddriver_census_test sets it")
	}
	table := caseTable()
	listed := map[string]bool{}
	for _, name := range runtimeCases {
		if _, ok := table[name]; !ok || listed[name] {
			t.Errorf("runtimeCases lists %q, which caseTable lacks or runtimeCases lists twice", name)
		}
		listed[name] = true
	}
	cases := sortedMapKeys(table)
	for _, name := range cases {
		if !listed[name] {
			t.Errorf("caseTable holds %q, which runtimeCases does not list, so TestRuntimeExclusion runs it nowhere", name)
		}
		c := table[name]
		whole := c.run != nil && c.runForm == nil && len(c.forms) == 0
		formed := c.run == nil && c.runForm != nil && len(c.forms) > 0
		if !whole && !formed {
			t.Errorf("caseTable's %q neither runs whole nor runs each of its forms", name)
		}
		named := map[string]bool{}
		for _, form := range c.forms {
			if form == "" || strings.Contains(form, "/") || named[form] {
				t.Errorf("caseTable's %q names the form %q twice, empty or with a slash", name, form)
			}
			named[form] = true
		}
	}
	var units [][]string
	for _, deployment := range runtimeDeployments {
		for _, name := range cases {
			if forms := table[name].forms; len(forms) > 0 {
				for _, form := range forms {
					units = append(units, []string{"TestRuntimeExclusion", deployment.version, name, form})
				}
				continue
			}
			units = append(units, []string{"TestRuntimeExclusion", deployment.version, name})
		}
	}
	holders := make([][]string, len(units))
	for _, part := range strings.Fields(given) {
		var levels []*regexp.Regexp
		for _, element := range strings.Split(part, "/") {
			level, err := regexp.Compile(element)
			if err != nil {
				t.Errorf("part %q: %v", part, err)
				levels = nil
				break
			}
			levels = append(levels, level)
		}
		if levels == nil {
			continue
		}
		selected := 0
		for i, unit := range units {
			if selectsUnit(levels, unit) {
				holders[i] = append(holders[i], part)
				selected++
			}
		}
		if selected != 1 {
			t.Errorf("part %q selects %d cases or forms of TestRuntimeExclusion, not one", part, selected)
		}
	}
	for i, unit := range units {
		if parts := holders[i]; len(parts) != 1 {
			t.Errorf("%d parts run %s, and one must: %v", len(parts), strings.Join(unit, "/"), parts)
		}
	}
}

func selectsUnit(levels []*regexp.Regexp, name []string) bool {
	for i := 0; i < len(levels) && i < len(name); i++ {
		if !levels[i].MatchString(name[i]) {
			return false
		}
	}
	return true
}

// requireHubImagePull requires the pull that Bazel takes the hub's server from to be
// testnats.HubImage's: HOLDDRIVER_HUB_IMAGE is that pull's tag, which bazel/images/tags.bzl gives
// the first eight digits of its digest.
func requireHubImagePull(t *testing.T) {
	t.Helper()
	const variable = "HOLDDRIVER_HUB_IMAGE"
	pulled := os.Getenv(variable)
	_, digest, found := strings.Cut(testnats.HubImage, "@sha256:")
	if !found || len(digest) != hex.EncodedLen(sha256.Size) || !strings.HasSuffix(pulled, "-"+digest[:8]) {
		t.Fatalf("%s names %q, the pull of the hub's nats-server, which is not the pull of testnats.HubImage %q", variable, pulled, testnats.HubImage)
	}
}

// declaredNATSServer is natsServerRunfile for a release that release pins: the binary's SHA-256
// must be its pin. It downloads nothing.
func declaredNATSServer(t *testing.T, version, platform, env string, release natsRelease) (string, string) {
	t.Helper()
	base := "nats-server-v" + version + "-" + platform
	wantURL := "https://github.com/nats-io/nats-server/releases/download/v" + version + "/" + base + ".tar.gz"
	for name, digest := range map[string]string{"tarball": release.SHA256, "binary": release.BinarySHA256} {
		checksum, err := hex.DecodeString(digest)
		if release.URL != wantURL || err != nil || len(checksum) != sha256.Size {
			t.Fatalf("missing or invalid pinned %s release/checksum for %s/%s: url=%q sha256=%q", name, version, platform, release.URL, digest)
		}
	}
	path, digest := natsServerRunfile(t, version, env)
	if !binaryMatchesPin(digest, release.BinarySHA256) {
		t.Fatalf("nats-server %s binary SHA-256=%s, want sha256:%s", version, digest, release.BinarySHA256)
	}
	t.Logf("declared_release_url=%s tarball_sha256=%s verified_binary_sha256=%s", release.URL, release.SHA256, digest)
	return path, digest
}

// natsServerRunfile is the nats-server that env names and its SHA-256. rlocationpath already
// includes the external repository, so it is joined directly to the runfiles root, never to
// TEST_WORKSPACE.
func natsServerRunfile(t *testing.T, version, env string) (string, string) {
	t.Helper()
	rloc := strings.TrimSpace(os.Getenv(env))
	if rloc == "" {
		t.Fatalf("%s must name the declared nats-server %s runfile", env, version)
	}
	path := ""
	if filepath.IsAbs(rloc) {
		path = rloc
	} else {
		for _, root := range []string{os.Getenv("TEST_SRCDIR"), os.Getenv("RUNFILES_DIR")} {
			if root == "" {
				continue
			}
			candidate := filepath.Join(root, rloc)
			if _, err := os.Stat(candidate); err == nil {
				path = candidate
				break
			}
		}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s is missing or not an executable regular file: %q (%v)", env, rloc, err)
	}
	digest, err := fileSHA256(path)
	if err != nil {
		t.Fatalf("hash nats-server %s: %v", version, err)
	}
	return path, digest
}

// binaryMatchesPin reports whether digest, a binary's SHA-256 as fileSHA256 spells it
// ("sha256:<hex>"), is pin, the bare hex testdata/nats-server-releases.json pins as a release's
// binary_sha256.
func binaryMatchesPin(digest, pin string) bool {
	return digest == "sha256:"+pin
}

// declaredNATSServer's digest check passes a binary whose bytes its pin names and fails one whose
// bytes it does not, with the digest fileSHA256 reads from the file. It fails when the two
// spellings are compared as they are, which fails every pinned binary, or when a pin of other bytes
// passes.
func TestTheBinaryPinMatchesOnlyItsOwnBytes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "nats-server")
	if err := os.WriteFile(path, []byte("nats-server"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest, err := fileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	own, other := sha256.Sum256([]byte("nats-server")), sha256.Sum256([]byte("another nats-server"))
	if !binaryMatchesPin(digest, hex.EncodeToString(own[:])) {
		t.Fatalf("%s does not match %x, the pin of its own bytes", digest, own)
	}
	if binaryMatchesPin(digest, hex.EncodeToString(other[:])) {
		t.Fatalf("%s matches %x, the pin of other bytes", digest, other)
	}
}

// evidenceLine shows a failed child's wait status and the end of its retained log: whole lines
// only, within logTailBytes, on one line, and holding no credential. It fails when the status is
// left out; when a line the bound cut, or a running child's unended last line, is shown; when the
// text passes the bound or carries a line break, a tab or an escape; or when one of the stack's
// secret values, a URL's userinfo, a JSON Web Token or an nkey seed, whole or across lines, prints.
func TestAFailedChildsEvidenceIsBoundedAndHoldsNoCredential(t *testing.T) {
	t.Parallel()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := user.Seed()
	if err != nil {
		t.Fatal(err)
	}
	const (
		filler = "filler line %04d\n"
		secret = "route-password-0123456789abcdef"
		last   = "nats-server: nats.conf:37:5: invalid lame_duck_duration of 5s, minimum is 30 seconds"
	)
	// Three base64url parts in a token's shape, which sign nothing.
	token := "eyJ" + strings.Repeat("a", 20) + "." + strings.Repeat("b", 30) + "." + strings.Repeat("c", 40)
	evidence := func(log string, reaped bool) (line, text string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "child.log")
		if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		state := holdnative.ProcessState{
			Identity: holdnative.Identity{Name: "envoy-nats-0", PID: 42, StartTicks: 7, Generation: 2, LogPath: path},
			Reaped:   reaped,
		}
		state.Exit.Seen, state.Exit.Code, state.Exit.Reason = reaped, 1, "exit status 1"
		// A known value can overlap a token's prefix without making that token safe to print.
		line = evidenceLine([]holdnative.ProcessState{state}, []string{secret, "s3cr", "eyJ", ""})
		_, quoted, found := strings.Cut(line, " log ends: ")
		text, err := strconv.Unquote(quoted)
		if !found || err != nil || strings.ContainsAny(line, "\n\t\x1b") || len(text) > logTailBytes {
			t.Fatalf("the evidence is not one line ending in at most %d quoted bytes of log (%v): %s", logTailBytes, err, line)
		}
		return line, text
	}

	var log strings.Builder
	const fillers = 200
	for i := range fillers {
		fmt.Fprintf(&log, filler, i)
	}
	log.WriteString("route nats-route://route:" + secret + "@127.0.0.1:6222 refused\n")
	log.WriteString("dial postgres://postgres:ci@localhost:5432/hold failed\n")
	log.WriteString("bare " + secret + " beside " + token + "\n")
	log.WriteString("short s3cr\n")
	log.WriteString("seed " + string(seed) + "\n")
	log.WriteString("escape \x1b[31mred\x1b[0m\ttab\n")
	log.WriteString(last)
	// The bound must cut a filler line, so that showing the cut line would fail below.
	width := len(fmt.Sprintf(filler, 0))
	cut := log.Len() - logTailBytes
	if cut <= 0 || cut >= fillers*width || cut%width == 0 {
		t.Fatalf("the fixture's bound, %d bytes into the log, does not cut a filler line of %d bytes", cut, width)
	}
	shown := []string{
		"route nats-route://[redacted]@127.0.0.1:6222 refused",
		"dial postgres://[redacted]@localhost:5432/hold failed",
		"bare [redacted] beside [redacted]",
		"short [redacted]",
		"[line withheld: it holds an nkey seed]",
		"escape ?[31mred?[0m tab",
		last,
	}
	firstWhole := strings.TrimSuffix(fmt.Sprintf(filler, cut/width+1), "\n")

	line, text := evidence(log.String(), true)
	if !strings.Contains(line, "envoy-nats-0[pid=42,start_ticks=7,generation=2] exited: exit status 1, ") {
		t.Fatalf("a reaped child's evidence does not name it and its wait status: %s", line)
	}
	if !strings.HasPrefix(text, firstWhole+"\n") || !strings.HasSuffix(text, "\n"+strings.Join(shown, "\n")) {
		t.Fatalf("a reaped child's log text does not run from %q, the first whole line inside the bound, to its masked last lines: %q", firstWhole, text)
	}

	line, text = evidence(log.String(), false)
	if !strings.Contains(line, " still running, ") || !strings.HasSuffix(text, "\n"+strings.Join(shown[:len(shown)-1], "\n")) {
		t.Fatalf("a running child's evidence shows a last line it has not ended, or not that it runs: %s", line)
	}

	line, text = evidence(string(seed[:30])+"\n"+string(seed[30:])+"\n", true)
	if text != "[withheld: an nkey seed spans these lines]" {
		t.Fatalf("a seed that spans two lines is not withheld: %s", line)
	}
}
