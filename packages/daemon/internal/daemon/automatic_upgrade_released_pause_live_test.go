//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"gopkg.in/yaml.v3"
)

func TestReleasedDaemonPauseSurvivesKindReupgrade(t *testing.T) {
	if os.Getenv("LEGION_E2E_RELEASED_PAUSE") != "1" {
		t.Skip("automatic-upgrade-kind.sh --released-pause supplies the isolated Kind environment and both actual binaries")
	}
	fixtureenv.Live(t)
	r := newUpgradeRun(t)
	defer r.writeReport()
	// Both released and candidate daemons use the checked, on-disk executables.
	writer := roleProfileEnv(t, "LEGION_E2E_RELEASED_DAEMON")
	candidate := roleProfileEnv(t, "LEGION_E2E_CANDIDATE_DAEMON")
	seed := roleProfileEnv(t, "LEGION_E2E_RELEASED_SEED")
	architect, err := claim.NewToken(r.ptoken, r.issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	before := make(map[claim.Token]releasedPauseClaim)
	var pause api.ProjectPauseResponse
	var stop func()
	const reason = "Preserve a released project pause across a daemon change"
	r.step("boot-the-released-writer-on-its-own-schema", func(s *upgradeStep) {
		r.seedReleasedPause(s, seed)
		stop = r.bootReleasedPause(s, writer, r.images[0], true)
		var seedResume api.ProjectResumeResponse
		r.releasedPauseRequest(s, http.MethodPost, "/legion/v1/operator/project/resume", nil, &seedResume)
		if seedResume.Pause.ID <= 0 || seedResume.Pause.EndedAt == nil {
			s.fail("the released fixture's initial pause was not lifted: %+v", seedResume.Pause)
		}
		for _, token := range []claim.Token{architect, r.implementer} {
			s.await(6*time.Minute, "the released worker's real registration", func() (bool, string) {
				claim := r.releasedPauseClaim(s, token)
				before[token] = claim
				return claim.Session != "" && claim.Launches > 0, fmt.Sprintf("%s: %+v", token, claim)
			})
		}
		if pods := r.livePods(s); len(pods) == 0 {
			s.fail("released worker registration did not produce an issue pod")
		}
	})
	r.step("the-released-writer-holds-the-project-and-stops-only-the-named-role", func(s *upgradeStep) {
		r.releasedPauseRequest(s, http.MethodPost, "/legion/v1/operator/claims/"+string(architect)+"/stop", nil, nil)
		s.await(4*time.Minute, "the released daemon's explicit architect stop", func() (bool, string) {
			got := r.releasedPauseClaim(s, architect)
			return got.State == "suspended" && !got.Located && got.Session == before[architect].Session, fmt.Sprintf("%+v", got)
		})
		r.releasedPauseRequest(s, http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: reason}, &pause)
		if pause.Pause.ID <= 0 || pause.Pause.Reason != reason || pause.Pause.EndedAt != nil {
			s.fail("the released pause is not open: %+v", pause.Pause)
		}
		r.model.let()
		s.await(4*time.Minute, "the pause to stop the implementer without a new launch", func() (bool, string) {
			got := r.releasedPauseClaim(s, r.implementer)
			return got.State == "suspended" && !got.Located && got.Session == before[r.implementer].Session, fmt.Sprintf("%+v", got)
		})
		stop()
	})
	r.step("re-upgrade-keeps-the-same-pause-and-does-not-start-a-worker", func(s *upgradeStep) {
		stop = r.bootReleasedPause(s, candidate, r.images[1], false)
		var state struct{ Paused *api.PausedView }
		r.releasedPauseRequest(s, http.MethodGet, "/legion/v1/state", nil, &state)
		if state.Paused == nil || state.Paused.ID != pause.Pause.ID || state.Paused.Reason != reason || !state.Paused.Since.Equal(pause.Pause.Since) {
			s.fail("re-upgrade did not preserve pause %+v: got %+v", pause.Pause, state.Paused)
		}
		for _, token := range []claim.Token{architect, r.implementer} {
			got := r.releasedPauseClaim(s, token)
			if got.Launches != before[token].Launches || got.Session != before[token].Session || got.Located {
				s.fail("re-upgrade acted before resume on %s: before %+v, after %+v", token, before[token], got)
			}
		}
	})
	r.step("one-authorized-resume-does-not-revive-the-intentionally-stopped-role", func(s *upgradeStep) {
		var resume api.ProjectResumeResponse
		r.releasedPauseRequest(s, http.MethodPost, "/legion/v1/operator/project/resume", nil, &resume)
		if resume.Pause.ID != pause.Pause.ID || resume.Pause.EndedAt == nil || resume.Pause.EndedBy == nil || resume.Pause.EndedBy.Kind != "operator" {
			s.fail("resume did not end the released pause as an operator: %+v", resume)
		}
		s.await(6*time.Minute, "exactly one registered launch of the retained implementer", func() (bool, string) {
			got := r.releasedPauseClaim(s, r.implementer)
			stopped := r.releasedPauseClaim(s, architect)
			if stopped.Launches != before[architect].Launches || stopped.Located || stopped.Session != before[architect].Session {
				s.fail("project resume revived the intentionally stopped architect: before %+v, after %+v", before[architect], stopped)
			}
			return got.Launches == before[r.implementer].Launches+1 && got.Located && got.Session == before[r.implementer].Session, fmt.Sprintf("%+v", got)
		})
		stop()
	})
}

type releasedPauseClaim struct {
	State, Session string
	Located        bool
	Launches       int
}

func (r *upgradeRun) releasedPauseClaim(s *upgradeStep, token claim.Token) releasedPauseClaim {
	var c releasedPauseClaim
	held := r.listed(token)
	c.State, _ = held["state"].(string)
	c.Session, _ = held["session"].(string)
	c.Located = held["locator"] != nil
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from claim_launches where claim=$1`, string(token)).Scan(&c.Launches); err != nil {
		s.fail("read exact launch history for %s: %v", token, err)
	}
	return c
}

func (r *upgradeRun) releasedPauseRequest(s *upgradeStep, method, path string, request, answer any) {
	status, body := r.d.request(method, path, request, true)
	if status != http.StatusOK {
		s.fail("%s %s: HTTP %d: %s", method, path, status, body)
	}
	if answer != nil {
		if err := json.Unmarshal(body, answer); err != nil {
			s.fail("decode %s: %v", path, err)
		}
	}
	s.note("%s %s answered HTTP %d", method, path, status)
}

func (r *upgradeRun) seedReleasedPause(s *upgradeStep, seed string) {
	unrelated := r.project + "-2"
	r.board.show(r.issue, "in_progress")
	r.board.show(unrelated, "in_progress")
	input, err := json.Marshal(map[string]any{
		"DSN": r.dsn, "Project": r.project, "Issue": r.issue, "Title": r.taskTitle(), "Rank": "A",
		"Head": r.origin.head(r.origin.branch), "Repository": upgradeRepository.String(), "Number": 1, "LastSeq": 1,
		"Unrelated": unrelated, "UnrelatedSeq": 1,
	})
	if err != nil {
		s.fail("encode released seed input: %v", err)
	}
	path := filepath.Join(r.t.TempDir(), "input.json")
	if err := os.WriteFile(path, input, 0o600); err != nil {
		s.fail("write released seed input: %v", err)
	}
	if out, err := exec.CommandContext(testwait.Context(r.t), seed, path).CombinedOutput(); err != nil {
		s.fail("released schema and task seed failed: %v (%s)", err, scrubReleasedPause(out, r.dsn))
	}
	s.note("ran released seed executable %s", twoTreeDigest(r.t, seed))
}

func (r *upgradeRun) bootReleasedPause(s *upgradeStep, binary, image string, writer bool) func() {
	t := r.t
	r.boots++
	dir := t.TempDir()
	path := writeUpgradeConfig(t, upgradeFile{
		Dir: dir, Project: r.project, StateDir: r.stateDir, DSN: r.dsn, Bind: r.bind, AdvertiseHost: r.host,
		Port: r.apiPort, WorkerStreamPort: r.streamPort, DaemonURL: "http://" + net.JoinHostPort(r.host, strconv.Itoa(r.apiPort)),
		EnvoyURL: r.listener, DispatchURL: r.front.url, NatsURLs: []string{r.natsURL},
		EnvoyTokenFile: r.envoyTokenFile, OperatorTokenFile: r.operatorTokenFile, Broker: r.broker,
		Instructions: r.instructions, Image: image, Kubeconfig: r.kubeconfig, Context: r.kubeContext,
		RouteConfigMap: upgradeRouteConfigMap, GitBaseURL: r.origin.base, GitCAFile: r.origin.caFile,
	})
	body, err := os.ReadFile(path)
	if err != nil {
		s.fail("read the generated Kind config: %v", err)
	}
	var file map[string]any
	if err := yaml.Unmarshal(body, &file); err != nil {
		s.fail("decode the generated Kind config: %v", err)
	}
	if writer {
		file["runtime"].(map[string]any)["kubernetes"].(map[string]any)["idle_release"] = map[string]int{"idle_minutes": 10, "backstop_minutes": 60}
	}
	app := func(role string, id int) map[string]any {
		payload := fmt.Sprintf(`{"installations":{"legion-e2e":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return map[string]any{"app_id": id, "token_command": "printf '%s\\n' " + shellQuote(payload)}
	}
	file["github_apps"] = map[string]any{"implement": app("implement", 1), "review": app("review", 2)}
	body, err = yaml.Marshal(file)
	if err != nil {
		s.fail("encode the adjusted Kind config: %v", err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		s.fail("write the adjusted Kind config: %v", err)
	}
	r.cfg = loadRoleProfileConfig(t, path)
	upstream, err := url.Parse(r.github)
	if err != nil {
		s.fail("parse fixture GitHub URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(upstream)
	proxy, ca := loopbackGitHub(t, r.work, r.origin.head(r.origin.branch), func(w http.ResponseWriter, req *http.Request) bool {
		switch req.URL.Path {
		case "/apps/legion-implement", "/apps/legion-review", "/users/legion-implement[bot]", "/users/legion-review[bot]", "/rate_limit":
			return false
		case "/installation/repositories":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"repositories":[{"full_name":%q}]}`, upgradeRepository.String())
			return true
		case "/graphql":
			body, err := io.ReadAll(req.Body)
			req.Body.Close()
			if err != nil {
				http.Error(w, "could not read the fixture's GraphQL request", http.StatusBadRequest)
				return true
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte("viewer")) {
				return false
			}
		}
		forward.ServeHTTP(w, req)
		return true
	})
	brokerURL, err := url.Parse(r.broker.URL)
	if err != nil || brokerURL.Hostname() == "" {
		s.fail("the local Kind broker has no valid address: %v", err)
	}
	cluster, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		s.fail("load the isolated Kind API endpoint: %v", err)
	}
	apiURL, err := url.Parse(cluster.Host)
	if err != nil || apiURL.Hostname() == "" {
		s.fail("the isolated Kind API has no valid address: %v", err)
	}
	env := append(fixtureenv.Isolated(dir), "LEGION_LISTEN_FD=3", "HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy,
		"NO_PROXY=127.0.0.0/8,localhost,::1,"+r.host+","+brokerURL.Host+","+apiURL.Host, "SSL_CERT_FILE="+ca,
		"SSL_CERT_DIR="+os.Getenv("SSL_CERT_DIR"))
	env = sharedScratchBroker().withDaemonIdentity(env)
	check := exec.CommandContext(testwait.Context(t), binary, "config", "check", "--config", path)
	check.Env, check.ExtraFiles = env, []*os.File{r.apiSocket}
	if out, err := check.CombinedOutput(); err != nil || strings.Contains(string(out), "pause unavailable:") {
		s.fail("Kind config check refused the pause fixture: %v (%s)", err, scrubReleasedPause(out, r.dsn))
	}
	logs := &syncBuffer{}
	cmd := exec.Command(binary, "start", "--config", path)
	cmd.Env, cmd.ExtraFiles, cmd.Stdout, cmd.Stderr = env, []*os.File{r.apiSocket}, logs, logs
	if err := cmd.Start(); err != nil {
		s.fail("start %s: %v", binary, err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	stop := sync.OnceFunc(func() {
		stopLegion(t, cmd, exited)
		file := filepath.Join(r.evidence, fmt.Sprintf("daemon-%d.log", r.boots))
		writeProofFile(t, file, scrubReleasedPause([]byte(logs.String()), r.dsn))
	})
	t.Cleanup(stop)
	wantDigest := twoTreeDigest(t, binary)
	base := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(r.apiPort))
	r.d = &daemon{t: t, cfg: r.cfg, base: base, client: &http.Client{Timeout: 3 * time.Second}}
	s.await(3*time.Minute, "the exact daemon to answer health", func() (bool, string) {
		select {
		case <-exited:
			s.fail("daemon exited: %s", scrubReleasedPause([]byte(logs.String()), r.dsn))
		default:
		}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/healthz", nil)
		response, err := r.d.client.Do(req)
		if err != nil {
			return false, err.Error()
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK, response.Status
	})
	if got := twoTreeDigest(t, fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid)); got != wantDigest {
		s.fail("daemon executable digest %s, want %s", got, wantDigest)
	}
	s.note("booted daemon executable %s with worker image %s", wantDigest, image)
	return stop
}

func scrubReleasedPause(out []byte, dsn string) string {
	return strings.ReplaceAll(string(out), dsn, "<isolated fixture database>")
}
