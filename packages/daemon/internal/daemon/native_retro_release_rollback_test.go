package daemon

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type nativeRetroRollbackRelease struct {
	tag, revision, runfile, archive, legion, legiond string
}

func TestPublishedDaemonBootsAfterNativeRetroWayBackAndReplayKeepsOneReply(t *testing.T) {
	t.Parallel()
	proveNativeRetroRollback(t, nativeRetroRollbackRelease{
		tag: "v61.5.1", revision: "a8446718f29aca8c88675b47cda82103f4bad78b", runfile: "NATIVE_RETRO_PUBLISHED_ARCHIVE",
		archive: "e06bff995f5ef03a4bf751ffb1ca5dd24982a61d41a97e441112cd1fa2ac3d3c",
		legion:  "a1329dcdca194a79c6b303d72f6edbe40da049f78743e0e3c6490ab76cd099d3",
		legiond: "f753613425ac0cf01f0e22340101e178f770eeab33b11a206a7668dbe0069128",
	})
}

func TestInstalledPredecessorBootsAfterNativeRetroWayBackAndReplayKeepsOneReply(t *testing.T) {
	t.Parallel()
	proveNativeRetroRollback(t, nativeRetroRollbackRelease{
		tag: "v61.2.2", revision: "ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424", runfile: "NATIVE_RETRO_INSTALLED_ARCHIVE",
		archive: "9e4383b472909f81a075cf6c1f81b0ce09b4623013f8cfbdad9f223e92530951",
		legion:  "0e567511d3527cea15365ab1e72581776c538e83738ff12721fc2b0018108351",
		legiond: "bb1f986e635c28675b47e80863f48cfd4beb8827e7e9de45abd17ce704ac6475",
	})
}

func proveNativeRetroRollback(t *testing.T, release nativeRetroRollbackRelease) {
	t.Helper()
	home := t.TempDir()
	daemon := nativeRetroRollbackBinary(t, home, release)
	runProtectedRetroFindingWith(t, true, false, nil, func(r *nativeRetroFindingRig, finding nativeRetroFinding) {
		ctx := t.Context()
		r.stopDaemon()
		closeRow := func() []string {
			return textRows(t, r.pool, `select row(status, dispatch_status, phase, closed_on_checks_at)::text
				from issues where key = $1 and closed_on_checks_at = $2`, r.issue.key, r.closedAt)
		}
		launchRows := func() []string {
			return textRows(t, r.pool, `select row(task_key, attempt, launch, claim_token, session, team_run,
				process_generation, execution_ended_at)::text from task_agent_launches where issue = $1
				order by task_key, attempt, launch`, r.issue.key)
		}
		closeBefore, launchesBefore := closeRow(), launchRows()
		if len(closeBefore) != 1 || !strings.HasPrefix(closeBefore[0], "(done,done,done,") || len(launchesBefore) < 2 ||
			!slices.ContainsFunc(launchesBefore, func(row string) bool { return strings.Contains(row, ","+r.retro.Session+",") }) {
			t.Fatal("verified Close, an ordinary task launch and the original retrospective launch must exist before rollback")
		}
		expiry := func() []string {
			return textRows(t, r.pool, `select id::text from outbox where issue = $1 and kind = 'linger_close'
				and payload ? 'retroCloseAt'`, r.issue.key)
		}
		if len(expiry()) != 1 || !slices.Equal(textRows(t, r.pool, `select count(*)::text from native_retros_at_close
			where issue = $1 and closed_at = $2`, r.issue.key, r.closedAt), []string{"1"}) {
			t.Fatal("the no-rollback control must retain both the wake association and its expiry")
		}
		t.Log("without rollback the retained wake association and expiry are both present")
		wayBack, err := migrations.WayBack(20270102004629)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, wayBack, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("apply the retained wake way back: %v", err)
		}
		check := func(stage string) {
			t.Helper()
			if !slices.Equal(closeRow(), closeBefore) || !slices.Equal(launchRows(), launchesBefore) || len(expiry()) != 0 {
				t.Fatalf("%s changed verified Close or a launch, or kept its native expiry", stage)
			}
			if count := r.protected.replyCount(r, finding); count != 1 {
				t.Fatalf("%s left %d replies in the original thread, want one", stage, count)
			}
		}
		check("way back")
		stop := startNativeRetroRollbackDaemon(t, r, home, daemon)
		check("published daemon boot")
		if rows := textRows(t, r.pool, `select (to_regclass('native_retros_at_close') is null and not exists
			(select from schema_version where version = 20270102004629))::text`); !slices.Equal(rows, []string{"true"}) {
			t.Fatal("the published daemon restored the removed wake migration")
		}
		stop()
		r.boot()
		r.protected.assertReplay(r, finding)
		r.requireProcessStarts(2)
		check("roll-forward replay")
		t.Log("published daemon startup and roll-forward replay retained one reply, verified Close and the ordinary and original retrospective launches")
	})
}

func nativeRetroRollbackBinary(t *testing.T, home string, release nativeRetroRollbackRelease) string {
	t.Helper()
	runfiles, relative := os.Getenv("TEST_SRCDIR"), os.Getenv(release.runfile)
	if runfiles == "" || relative == "" {
		t.Fatalf("the target must declare the pinned rollback archive for %s", release.tag)
	}
	file, err := os.Open(filepath.Join(runfiles, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	checksum := sha256.New()
	if _, err := io.Copy(checksum, file); err != nil || fmt.Sprintf("%x", checksum.Sum(nil)) != release.archive {
		t.Fatal("the published archive SHA-256 differs from the release manifest")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	zipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer zipped.Close()
	members := map[string]string{"legion": release.legion, "legiond": release.legiond}
	reader := tar.NewReader(zipped)
	for {
		member, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(member.Name)
		digest, ok := members[name]
		if !ok || member.Typeflag != tar.TypeReg {
			continue
		}
		path := filepath.Join(home, name)
		out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
		if err != nil {
			t.Fatal(err)
		}
		checksum.Reset()
		_, err = io.Copy(io.MultiWriter(out, checksum), reader)
		if err := errors.Join(err, out.Close()); err != nil || fmt.Sprintf("%x", checksum.Sum(nil)) != digest {
			t.Fatalf("verify the archived %s member: wrong contents or failed extraction (%v)", name, err)
		}
	}
	for name := range members {
		version := nativeRetroRollbackVersion(t, home, name)
		line, _, _ := strings.Cut(version, "\n")
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[0] != name || strings.TrimPrefix(fields[1], "v") != strings.TrimPrefix(release.tag, "v") ||
			fields[2] != "commit" || fields[3] != release.revision {
			t.Fatalf("the archived %s is not the expected release build", name)
		}
	}
	t.Logf("verified published archive and both executables for %s %s", release.tag, release.revision)
	return filepath.Join(home, "legiond")
}

func nativeRetroRollbackVersion(t *testing.T, home, binary string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), filepath.Join(home, binary), append([]string{"version"}, args...)...)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("read %s release identity: %v", binary, err)
	}
	return string(out)
}

func startNativeRetroRollbackDaemon(t *testing.T, r *nativeRetroFindingRig, home, daemon string) func() {
	t.Helper()
	write := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	pg := r.pool.Config().ConnConfig
	nats, err := url.Parse(r.natsURL)
	if err != nil || pg.Host != "127.0.0.1" || !strings.HasPrefix(pg.Database, "legion_outbox_test") || nats.Hostname() != "127.0.0.1" {
		t.Fatal("the replay accepts only the isolated flow's PostgreSQL and JetStream fixtures")
	}
	contract := regexp.MustCompile(`^contract (\d+)\n`).FindStringSubmatch(nativeRetroRollbackVersion(t, home, "legiond", "--contracts"))
	plugins := regexp.MustCompile(`(?m)^plugins @sjawhar/pi-legion (\S+) @sjawhar/pi-envoy (\S+)$`).FindStringSubmatch(nativeRetroRollbackVersion(t, home, "legiond"))
	if len(contract) != 2 || len(plugins) != 3 {
		t.Fatal("the archived daemon has no plugin compatibility identity")
	}
	profile := filepath.Join(home, ".omp", "profiles", "legion")
	agent := filepath.Join(profile, "agent")
	if err := os.MkdirAll(agent, 0700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(agent, "models.yml"), "", 0600)
	write(filepath.Join(agent, "config.yml"), "", 0600)
	for i, name := range []string{"pi-legion", "pi-envoy"} {
		dir := filepath.Join(profile, "plugins", "node_modules", "@sjawhar", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, "package.json"), fmt.Sprintf(`{"name":"@sjawhar/%s","version":%q,"legion":{"daemonApiVersion":%s}}`, name, plugins[i+1], contract[1]), 0600)
	}
	omp := filepath.Join(home, "omp")
	write(omp, `#!/bin/sh
case "$1" in
--help)
  printf '%s\n' '      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file' '      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it' ;;
models)
  printf '%s\n' 'LEGION_PLUGIN_LOADED=yes' 'LEGION_PLUGIN_ENVOY_INTERFACE=1' 'LEGION_ENVOY_INTERFACE=1' \
    "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/profiles/legion/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" \
    "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/profiles/legion/plugins/node_modules/@sjawhar/pi-envoy/dist/legion.js" \
    'LEGION_PROMPT_AGENTS=resolved' 'LEGION_AGENT_MODELS=resolved' 'LEGION_PROMPT_SKILLS=resolved' >&2 ;;
*) exit 1 ;;
esac
`, 0700)
	operator := filepath.Join(home, "operator")
	const operatorToken = "fixture-operator-native-retro-replay"
	write(operator, operatorToken+"\n", 0600)
	socket, port := heldSocket(t)
	path := filepath.Join(home, "daemon.yaml")
	config, err := json.Marshal(map[string]any{
		"project": r.cfg.Project, "bind": "127.0.0.1", "port": port,
		"postgres_dsn": r.cfg.PostgresDSN, "state_dir": filepath.Join(home, "state"),
		"operator_token_file": operator, "nats_urls": []string{r.natsURL},
	})
	if err != nil {
		t.Fatal(err)
	}
	write(path, string(config), 0600)
	cmd := exec.CommandContext(t.Context(), daemon, "start", "--config", path)
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + home + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home,
		"XDG_STATE_HOME=" + filepath.Join(home, "xdg"), "OMP_PROFILE=legion", "LEGION_OMP_PATH=" + omp,
		"LEGION_LISTEN_FD=3", "NO_PROXY=*", "AWS_EC2_METADATA_DISABLED=true"}
	cmd.ExtraFiles = []*os.File{socket}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the published daemon: %v", err)
	}
	exited := make(chan struct{})
	var exitErr error
	go func() { exitErr = cmd.Wait(); close(exited) }()
	stop := func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-exited:
			case <-time.After(35 * time.Second):
				_ = cmd.Process.Kill()
				<-exited
			}
		}
	}
	t.Cleanup(stop)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	address := fmt.Sprintf("http://127.0.0.1:%d", port)
	testwait.WithinPolling(t, 75*time.Second, testwait.Poll, "the published daemon to read the rolled-back store", func() bool {
		select {
		case <-exited:
			t.Fatalf("the published daemon exited before readiness: %v", exitErr)
		default:
		}
		probe, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(probe)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	probe, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address+"/legion/v1/issues/"+url.PathEscape(r.issue.key)+"/record", nil)
	if err != nil {
		t.Fatal(err)
	}
	probe.Header.Set("Authorization", "Bearer "+operatorToken)
	response, err := client.Do(probe)
	if err != nil {
		t.Fatalf("read the rolled-back issue from the published daemon: %v", err)
	}
	defer response.Body.Close()
	var record struct{ Key, Status, Phase string }
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&record) != nil ||
		record.Key != r.issue.key || record.Status != "done" || record.Phase != "done" {
		t.Fatalf("the published daemon did not serve the original completed issue (HTTP %d)", response.StatusCode)
	}
	t.Log("published-release daemon reached readiness and served the completed issue from the rolled-back store")
	return func() {
		stop()
		if exitErr != nil {
			t.Fatalf("published daemon did not stop cleanly: %v", exitErr)
		}
	}
}
