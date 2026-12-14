package daemon

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const placementWriterEnv = "LEGION_PLACEMENT_WRITER_CHILD"
const placementWriterPath = "/legion/sessions/placement-reviewer.jsonl"

// Each child owns its PostgreSQL connection, so stopping the real launcher generation must
// close that connection before the daemon can confirm the drain.
func TestPlacementTranscriptWriter(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	if os.Getenv(placementWriterEnv) != "1" {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	marker := os.Getenv("PLACEMENT_TEST_MARKER")
	// A failed step is recorded beside the marker, so the scene names the child's cause at once
	// instead of waiting for a marker that will never be written.
	fail := func(step string, err error) {
		if marker != "" {
			_ = os.WriteFile(marker+".failed", []byte(step+": "+err.Error()), 0o600)
		}
		t.Fatalf("%s: %v", step, err)
	}
	body, err := os.ReadFile(os.Getenv(ompsessions.DSNFileVariable))
	if err != nil {
		fail("read the session DSN file", err)
	}
	// The file holds the test pool's DSN, whose pool_* keys only pgxpool's parser removes; pgx's
	// own parser would send them to the server as startup parameters, which it refuses.
	pool, err := store.PoolConfig(string(body))
	if err != nil {
		fail("parse the session DSN", err)
	}
	cfg := pool.ConnConfig
	cfg.RuntimeParams["application_name"] = os.Getenv("PLACEMENT_TEST_APPLICATION")
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		fail("connect to the session store", err)
	}
	defer conn.Close(context.Background())
	write := func() error {
		_, err := conn.Exec(ctx, `insert into omp_session_files(path,mtime_ms,content) values ($1,$2,$3)
			on conflict(path) do update set mtime_ms=excluded.mtime_ms,content=omp_session_files.content||excluded.content`,
			placementWriterPath, time.Now().UnixMilli(), []byte("retained transcript line\n"))
		return err
	}
	if err := write(); err != nil {
		fail("write the first transcript line", err)
	}
	if err := os.WriteFile(marker, []byte("written"), 0o600); err != nil {
		fail("write the first-write marker", err)
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := write(); err != nil && ctx.Err() == nil {
				fail("write a later transcript line", err)
			}
		}
	}
}

type placementTranscript struct {
	t                            *testing.T
	r                            *transitionRig
	mu                           sync.Mutex
	pools                        [2]*store.Pool
	files, markers, applications [2]string
	urls, logins                 [2]string
	final                        [2]int
}

func placementSide(private bool) int {
	if private {
		return 1
	}
	return 0
}
func newPlacementTranscript(t *testing.T, r *transitionRig) *placementTranscript {
	t.Helper()
	p := &placementTranscript{t: t, r: r}
	for side := range 2 {
		pool := isolatedOutboxPool(t)
		p.pools[side] = pool
		if _, err := pool.Exec(r.ctx, idleRigSessionTable()); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		p.files[side], p.markers[side] = filepath.Join(dir, ompsessions.DSNFileName), filepath.Join(dir, "first-write")
		p.applications[side] = fmt.Sprintf("placement-%d-%s", side, uuid.NewString())
		p.logins[side] = fmt.Sprintf("placement_%d_%s", side, strings.ReplaceAll(uuid.NewString(), "-", ""))
		password := uuid.NewString()
		if side == 1 {
			password = privateSessionURLSentinel + "-" + password
		}
		identifier := pgx.Identifier{p.logins[side]}.Sanitize()
		if _, err := pool.Exec(r.ctx, "CREATE ROLE "+identifier+" LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '"+password+"'"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := testwait.TeardownContext(t)
			defer cancel()
			if _, err := pool.Exec(ctx, "DROP OWNED BY "+identifier); err != nil {
				t.Error(err)
			}
			if _, err := pool.Exec(ctx, "DROP ROLE "+identifier); err != nil {
				t.Error(err)
			}
		})
		for _, grant := range []string{
			"GRANT " + identifier + " TO CURRENT_USER WITH INHERIT FALSE",
			"GRANT CONNECT ON DATABASE " + pgx.Identifier{pool.Config().ConnConfig.Database}.Sanitize() + " TO " + identifier,
			"GRANT USAGE ON SCHEMA public TO " + identifier,
			"GRANT SELECT, INSERT, UPDATE ON omp_session_files TO " + identifier,
		} {
			if _, err := pool.Exec(r.ctx, grant); err != nil {
				t.Fatal(err)
			}
		}
		dsn, err := url.Parse(pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		dsn.User = url.UserPassword(p.logins[side], password)
		p.urls[side] = dsn.String()
	}
	name := sandbox.ProvidersSecretName("legion")
	projected := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": name, "namespace": sandboxNamespace}, "data": map[string]any{"SESSION_DSN": base64.StdEncoding.EncodeToString([]byte(p.urls[0])), "GATEWAY_KEY": base64.StdEncoding.EncodeToString([]byte("configured-gateway-sentinel"))}}
	r.api.mu.Lock()
	r.api.putLocked("secrets", kubeObjectKey(sandboxNamespace, name), projected)
	r.api.mu.Unlock()
	for _, pods := range []*idleRigPods{r.publicPods, r.privatePods} {
		pods.configure = p.projectSession
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ -n \"$PLACEMENT_TEST_ENV_FILE\" ]; then printf '%s\\n' \"$OMP_SESSION_SQL_DSN_FILE\" > \"$PLACEMENT_TEST_ENV_FILE\"; fi\nif [ -z \"$PLACEMENT_TEST_MARKER\" ]; then exec sleep 600; fi\n: > \"$PLACEMENT_TEST_MARKER.started\"\nexport " + placementWriterEnv + "=1\ncase \"$" + ompsessions.DSNFileVariable + "\" in\n" +
		shellQuote(path.Join(sandbox.ProvidersDir, ompsessions.DSNFileName)) + ") export " + ompsessions.DSNFileVariable + "=" + shellQuote(p.files[0]) + " ;;\n" +
		shellQuote(ompsessions.PrivateDSNFile) + ") export " + ompsessions.DSNFileVariable + "=" + shellQuote(p.files[1]) + " ;;\n" +
		"esac\nexec " + shellQuote(self) + " -test.run='^TestPlacementTranscriptWriter$' -test.timeout=0 -test.count=1 \"$@\"\n"
	if err := execfile.Write(r.options.Tools.Legion, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.board.mu.Lock()
	previous := r.board.beforeConfirm
	r.board.beforeConfirm = func(returning bool) error {
		if previous != nil {
			if err := previous(returning); err != nil {
				return err
			}
		}
		side := placementSide(returning)
		if count := p.connections(side); count != 0 {
			t.Errorf("daemon confirmation while %d actual old-login connections remain", count)
			return fmt.Errorf("old writer remains")
		}
		return nil
	}
	r.board.mu.Unlock()
	t.Cleanup(func() {
		if t.Failed() {
			for side := range 2 {
				t.Logf("transcript writer side %d: %s", side, p.childState(side))
			}
			t.Logf("public launcher log:\n%s\nprivate launcher log:\n%s", r.publicPods.log(), r.privatePods.log())
		}
		r.cancel()
		r.publicPods.stopAll()
		r.privatePods.stopAll()
	})
	return p
}
func (p *placementTranscript) launch(private bool, generation uint64) runtime.Locator {
	p.t.Helper()
	side := placementSide(private)
	spec := p.r.spec(claim.RoleReviewer, generation)
	spec.Env["PLACEMENT_TEST_MARKER"] = p.markers[side]
	spec.Env["PLACEMENT_TEST_APPLICATION"] = p.applications[side]
	loc, err := p.r.runtime.Spawn(p.r.ctx, spec)
	if err != nil {
		p.t.Fatal(err)
	}
	want := privacy.LoginPublic
	if private {
		want = privacy.LoginPrivate
		requirePrivateSessionProjection(p.t, transitionTemplate(p.t, p.r, loc), p.r.options.PrivateSessionDSNClass, p.r.sessionPointer(claim.RoleReviewer, generation))
	}
	p.r.requireLogin(loc, want)
	// The wait ends at the marker or at the child's own end: a recorded failed step, or the test
	// binary's exit line in its launcher's output. Only the marker continues the scene.
	testwait.Eventually(p.t, "the real launcher's first transcript write or its child's end", func() bool {
		if _, err := os.Stat(p.markers[side]); err == nil {
			return true
		}
		if _, err := os.Stat(p.markers[side] + ".failed"); err == nil {
			return true
		}
		return childEnded(p.launcherLog(side))
	})
	if _, err := os.Stat(p.markers[side]); err != nil {
		p.t.Fatalf("the transcript writer wrote no first line: %s\nlauncher log:\n%s", p.childState(side), p.launcherLog(side))
	}
	return loc
}

func childEnded(log string) bool {
	return strings.Contains(log, "--- FAIL: TestPlacementTranscriptWriter") || strings.Contains(log, "panic:") ||
		strings.Contains(log, "\nPASS\n") || strings.HasPrefix(log, "PASS\n")
}

func (p *placementTranscript) launcherLog(side int) string {
	if side == 1 {
		return p.r.privatePods.log()
	}
	return p.r.publicPods.log()
}

func (p *placementTranscript) childState(side int) string {
	_, started := os.Stat(p.markers[side] + ".started")
	_, written := os.Stat(p.markers[side])
	failed, _ := os.ReadFile(p.markers[side] + ".failed")
	return fmt.Sprintf("script started=%t, first line written=%t, failed step=%q", started == nil, written == nil, string(failed))
}
func (p *placementTranscript) bytes(side int) int {
	p.t.Helper()
	var bytes int
	if err := p.pools[side].QueryRow(p.r.ctx, "select coalesce(sum(octet_length(content)),0)::integer from omp_session_files where path=$1", placementWriterPath).Scan(&bytes); err != nil {
		p.t.Fatal(err)
	}
	return bytes
}
func (p *placementTranscript) connections(side int) int {
	p.t.Helper()
	var count int
	if err := p.pools[side].QueryRow(p.r.ctx, "select count(*) from pg_stat_activity where application_name=$1", p.applications[side]).Scan(&count); err != nil {
		p.t.Fatal(err)
	}
	return count
}
func (p *placementTranscript) stillWriting(private bool) {
	p.t.Helper()
	side := placementSide(private)
	before := p.bytes(side)
	testwait.Eventually(p.t, "a kept pod to keep writing past the fence's stand-in bound", func() bool { return p.bytes(side) > before })
	if count := p.connections(side); count != 1 {
		p.t.Fatalf("kept pod has %d session connections, want its original one", count)
	}
	p.requireLoginConnections(private)
}
func (p *placementTranscript) closedBeforeConfirmation(private bool) {
	p.t.Helper()
	side := placementSide(private)
	testwait.Eventually(p.t, "the old launcher's session connection to close with its pod", func() bool { return p.connections(side) == 0 })
	p.final[side] = p.bytes(side)
	if p.final[side] == 0 {
		p.t.Fatal("the old writer left no retained transcript")
	}
}
func (p *placementTranscript) firstWriteUses(private bool) {
	p.t.Helper()
	side := placementSide(private)
	if p.bytes(side) == 0 {
		p.t.Fatal("the first post-fence transcript reached no session store")
	}
	p.requireLoginConnections(private)
	old := 1 - side
	if got := p.bytes(old); got != p.final[old] {
		p.t.Fatalf("post-fence work wrote the retired session store: %d bytes, was %d", got, p.final[old])
	}
}

func (p *placementTranscript) projectSession(pod, _ string, _ *launcher.Config) {
	template := transitionObjectTemplate(p.t, p.r.api.sandbox(pod))
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, container := range template.Spec.Containers {
		for _, mount := range container.VolumeMounts {
			for _, volume := range template.Spec.Volumes {
				if mount.Name != volume.Name {
					continue
				}
				var body []byte
				side := 0
				if volume.Name == "private-session-dsn" {
					csi := volume.CSI
					if csi == nil || csi.Driver != "secrets-store-gke.csi.k8s.io" || csi.ReadOnly == nil || !*csi.ReadOnly || !mount.ReadOnly || mount.MountPath != ompsessions.PrivateDSNDir || csi.VolumeAttributes["secretProviderClass"] != p.r.options.PrivateSessionDSNClass {
						p.t.Errorf("the CSI fixture has no URL for the pod's declared class")
						return
					}
					side, body = 1, []byte(p.urls[1])
				} else if volume.Secret != nil {
					for _, item := range volume.Secret.Items {
						if path.Join(mount.MountPath, item.Path) != path.Join(sandbox.ProvidersDir, ompsessions.DSNFileName) {
							continue
						}
						p.r.api.mu.Lock()
						object := p.r.api.objects["secrets"][kubeObjectKey(sandboxNamespace, volume.Secret.SecretName)]
						body = secretData(object)[item.Key]
						p.r.api.mu.Unlock()
					}
				}
				if len(body) == 0 {
					continue
				}
				if string(body) != p.urls[side] {
					p.t.Errorf("the pod projected a different session login")
					return
				}
				if _, err := os.Stat(p.files[side]); err == nil {
					continue
				}
				if err := os.WriteFile(p.files[side], body, 0o600); err != nil {
					p.t.Errorf("project the declared session login: %v", err)
				}
			}
		}
	}
}

func (p *placementTranscript) requireLoginConnections(private bool) {
	p.t.Helper()
	side := placementSide(private)
	for current, pool := range p.pools {
		var count, right int
		if err := pool.QueryRow(p.r.ctx, "select count(*), count(*) filter (where usename=$2) from pg_stat_activity where datname=current_database() and application_name=any($1)", p.applications[:], p.logins[side]).Scan(&count, &right); err != nil {
			p.t.Fatal(err)
		}
		want := 0
		if current == side {
			want = 1
		}
		if count != want || right != want {
			p.t.Fatalf("session side %d: connections=%d with expected login=%d, want %d", current, count, right, want)
		}
	}
}
