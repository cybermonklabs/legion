//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const resourceSecretName = "RESOURCE_FIXTURE_TOKEN"
const resourceReviewer = "system:serviceaccount:example:resource-review"

type resourceRig struct {
	t                         *testing.T
	ctx                       context.Context
	in                        auditInputs
	e                         *auditEvidence
	dsn                       string
	admin                     *pgx.Conn
	f                         approvalFixture
	front                     *forwarder
	relays                    []*pgrelay.Relay
	stands                    []*gcstest.GCS
	brokers                   []*containedBroker
	keyDir                    string
	uiToken                   string
	mu                        sync.Mutex
	releases, releaseFailures int
	indexKeys                 []string
	monitor                   *backendMonitor
	binary                    string
	pageBound                 int
}

func newResourceRig(t *testing.T, in auditInputs, e *auditEvidence, suites ...*resourceSuite) *resourceRig {
	t.Helper()
	ctx := testwait.Context(t)
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required; runtime proof cannot skip")
	}
	// The tested or control binary migrates its own scenario database, so a control's SQL helper
	// change is what its broker reads; the driver's embedded migrations never stand in for it.
	fixture := storetest.Empty(t)
	dsn := fixture.ServingURL
	if code, _, _ := exportCommand(t, in.broker, []string{"BROKER_DATABASE_URL=" + fixture.MigrationURL}, "migrate"); code != 0 {
		t.Fatal("the tested broker could not migrate its resource database")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("scenario URL does not parse")
	}
	q := u.Query()
	q.Set("idle_in_transaction_session_timeout", "0")
	q.Set("log_temp_files", "0")
	u.RawQuery = q.Encode()
	dsn = u.String()
	admin := connectToBroker(t, fixture.AdminURL)
	issuer := oidctest.New(t)
	f := approvalFixture{binary: in.broker, issuer: issuer, podKey: issuer.PublishKey(t, "resource-pod-key"), signInKey: issuer.PublishKey(t, "resource-signin-key"), secrets: filepath.Join(t.TempDir(), "resources-memory.json"), clientFile: signInClientSecretFile(t)}
	ciphertest.SignIn(issuer, f.signInKey)
	memory := fmt.Sprintf(`{"secrets":[{"name":%q,"tags":{"owner":%q,"tier":"agent"},"value":"resource-fixture-value"}]}`, testSecretsPrefix+"resource-fixture-token", approvalLauncherService)
	if err := os.WriteFile(f.secrets, []byte(memory), 0600); err != nil {
		t.Fatal(err)
	}
	r := &resourceRig{t: t, ctx: ctx, in: in, e: e, dsn: dsn, admin: admin, f: f, front: startForwarder(t), binary: in.broker, pageBound: api.GrantLogPageBound}
	r.uiToken = issuer.Mint(t, f.podKey, issuer.Claims(resourceReviewer, approvalPodAudience))
	for _, suite := range suites {
		suite.rigs = append(suite.rigs, r)
	}
	return r
}
func (r *resourceRig) start() *containedBroker {
	r.snapshotIndexKeys()
	t := r.t
	u, _ := url.Parse(r.dsn)
	relay := pgrelay.Start(t, u.Host)
	relay.KeepRowHeads(256)
	if err := prepareAuditRelay(t, relay); err != nil {
		r.e.unknown("container-isolation", "direct-service-route", "the actual inspected PostgreSQL service route", err.Error())
		t.Fatal("resource direct PostgreSQL route is unavailable")
	}
	r.relays = append(r.relays, relay)
	if r.monitor == nil {
		r.monitor = startBackendMonitor(t, r.ctx, storetest.AdminURL(t, r.dsn), relay)
	} else {
		r.monitor.AddRelay(relay)
	}
	through, err := relay.URL(r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	stand := gcstest.ServeGCS(t, "audit-resource-fixture")
	env := append(productionEnv(t, []string{"BROKER_SECRETS_STORE=memory"}), r.f.baseEnv(through, r.front.url)...)
	env = append(env, r.f.signInEnv()...)
	env = append(env, metricsListenEnv, drainEnv, "BROKER_AUDIT_EXPORT_BUCKET=audit-resource-fixture", "BROKER_AUDIT_TEST_GCS_URL="+stand.URL(), "BROKER_API_ACCOUNTS=dispatch="+approvalDispatchAccount+" access-review="+resourceReviewer)
	if r.binary != r.in.broker {
		env = append(env, capacityPageBoundEnv)
	}
	r.e.record("", "resource-broker-start", auditPass, "concrete family's binary and effective bound", map[string]any{"binary_sha256": runtimeBinaryDigest(t, r.binary), "bound": r.pageBound, "capacity": r.binary != r.in.broker})
	b := startContainedBroker(t, containedOptions{Binary: r.binary, Env: env, Files: []string{r.f.secrets, r.f.clientFile}, Name: strconv.Itoa(len(r.brokers))})
	r.stands = append(r.stands, stand)
	r.brokers = append(r.brokers, b)
	if len(r.brokers) == 1 {
		r.front.route(b.Addr)
	}
	return b
}
func (r *resourceRig) warm() {
	t := r.t
	requireHealthy(t, r.brokers[0].Addr)
	r.keyDir = filepath.Join(t.TempDir(), "resource-client")
	cmd := exec.Command(r.in.agentSecrets, "keygen", "--out", r.keyDir)
	cmd.Env = agentSecretsEnv(r.front.url, r.keyDir)
	thumb, err := cmd.Output()
	if err != nil {
		t.Fatalf("resource CLI keygen: %v", err)
	}
	pods := podBroker{t: t, base: r.front.url, issuer: r.f.issuer, key: r.f.podKey, audience: approvalPodAudience}
	launcher := pods.logIn(approvalLauncherService, approvalLauncherAccount)
	claims := r.f.issuer.Claims(approvalPodAccount, approvalPodAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "resource-pod"}}
	token := r.f.issuer.Mint(t, r.f.podKey, claims)
	id := enrollKey(pods, launcher, "resource-pod", strings.TrimSpace(string(thumb)), token)
	if err := os.WriteFile(filepath.Join(r.keyDir, "enrollment"), []byte(id+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "resource-pod-token")
	if err := os.WriteFile(tokenFile, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	renew := exec.Command(r.in.agentSecrets, "renew", "--pod-token-file", tokenFile)
	renew.Env = agentSecretsEnv(r.front.url, r.keyDir)
	cmdtest.Start(t, "resource ordinary renewer", renew)
	if !r.release() {
		t.Fatal("resource warm ordinary CLI release failed")
	}
	small := auditFixture{Name: "warm-small", Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("text", fixtureText("small warm export")))}
	stageAuditFixtures(t, r.ctx, r.admin, small)
	before := r.failedRounds(0)
	p := publishAuditFixture(t, r.ctx, r.admin, small.Name)
	if _, _, waited := r.awaitRow(0, p, before); waited != auditPass {
		t.Fatalf("warm small export did not confirm; failed round classes %v", auditFailedRoundClasses(r.brokers[0].Log(), before))
	}
}

func (r *resourceRig) warmAnother() {
	// A waits outside any transaction at its generation-list Execute while B warms. This keeps A
	// resident and warmed without racing B past the small warm fixture's shared cursor.
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if strings.HasPrefix(sourceSQL(s.SQL), "select id from audit_generations order by") {
			return pgrelay.Steering{Hold: release}
		}
		return pgrelay.Steering{}
	})
	defer stop()
	b := r.start()
	index := len(r.brokers) - 1
	requireHealthy(r.t, b.Addr)
	r.front.route(b.Addr)
	defer r.front.route(r.brokers[0].Addr)
	if !r.release() {
		r.t.Fatal("second reader warm ordinary CLI release failed")
	}
	f := auditFixture{Name: "warm-small-" + strconv.Itoa(index), Kind: "audit.resource.fixture", Detail: fixtureObject(fixtureMember("text", fixtureText("second reader small warm export")))}
	stageAuditFixtures(r.t, r.ctx, r.admin, f)
	before := r.failedRounds(index)
	p := publishAuditFixture(r.t, r.ctx, r.admin, f.Name)
	if _, _, waited := r.awaitRow(index, p, before); waited != auditPass {
		r.t.Fatalf("second reader small warm export did not confirm; failed round classes %v", auditFailedRoundClasses(r.brokers[index].Log(), before))
	}
	once.Do(func() { close(release) })
}
func (r *resourceRig) release() bool { return r.releaseWithContext(r.ctx) }
func (r *resourceRig) releaseWithContext(ctx context.Context) bool {
	cmd := exec.CommandContext(ctx, r.in.agentSecrets, resourceSecretName, "--", "sh", "-c", `test -n "$RESOURCE_FIXTURE_TOKEN"`)
	cmd.Env = agentSecretsEnv(r.front.url, r.keyDir)
	err := cmd.Run()
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() == nil {
		r.releases++
		if err != nil {
			r.releaseFailures++
		}
	}
	return err == nil
}
func (r *resourceRig) releaseCounts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.releases, r.releaseFailures
}
func resourceIndexFor(b *containedBroker, s *gcstest.GCS, p auditPublished) (string, bool) {
	for _, rec := range recordsWith(b.Log(), "audit export batch confirmed", nil) {
		if key, _ := rec["index"].(string); key != "" && indexHoldsCursor(s, key, p.Cursor) {
			return key, true
		}
	}
	return "", false
}

// indexHoldsCursor reports whether the index object key in s holds the row at c.
func indexHoldsCursor(s *gcstest.GCS, key string, c audit.Cursor) bool {
	o, ok := s.Inspect(key)
	return ok && bytes.Contains(o.Body, []byte(`"cursor":"`+c.Position()+`"`))
}

// failedRounds is how many failed export rounds reader i has logged so far: the baseline of a
// later awaitRow on that reader, taken before the export that wait bounds begins.
func (r *resourceRig) failedRounds(i int) int {
	return len(recordsWith(r.brokers[i].Log(), "audit export: a round left work unexported", nil))
}

// awaitRow waits for p's archive, and answers its index key and the reader whose stand holds it
// with PASS. errorsBefore is reader i's own failedRounds before the export the wait bounds began.
// A later failed round of reader i, the shared cursor past p with no reader's stand holding p,
// reader i's container stopping, or the existing 10-minute bound ends the wait as FAIL,
// incomplete. A reader whose log stream ended while docker could not say whether it stopped ends
// the wait at once as UNKNOWN.
//
// Reader i's own stand is looked in first. The readers share one cursor, so another reader's CAS
// can move it past p before reader i has uploaded p: the shared archive is what the wait is about,
// so then any reader's stand that holds p answers it.
//
// Each poll reads the cursor before it looks for the archive. The exporter confirms a batch's
// objects before its CAS moves the cursor and logs "batch confirmed" only after that CAS, so the
// object the CAS confirmed finds p's index before that log line reaches the test.
func (r *resourceRig) awaitRow(i int, p auditPublished, errorsBefore int) (string, int, auditStatus) {
	var key string
	holder := i
	state := readerRunning
	ok := testwait.Holds(testwait.Bounded(r.t, 10*time.Minute, time.Second), 100*time.Millisecond, func() bool {
		cursor, confirmed := r.exportCursor(p.Cursor.Generation)
		candidates := r.archiveCandidates(confirmed)
		if key = archivedIn(r.stands[i], candidates, p); key != "" {
			holder = i
			return true
		}
		if r.failedRounds(i) > errorsBefore {
			return true
		}
		// A stopped reader archives nothing more, whether OOM-killed or otherwise.
		if state = r.brokers[i].state(r.t); state != readerRunning {
			return true
		}
		if cursor.Compare(p.Cursor) < 0 {
			return false
		}
		for j, stand := range r.stands {
			if j != i {
				if key = archivedIn(stand, candidates, p); key != "" {
					holder = j
					return true
				}
			}
		}
		return true
	})
	switch {
	case ok && key != "":
		return key, holder, auditPass
	case state == readerExitUnknown:
		return "", i, auditUnknown
	}
	return "", i, auditFail
}

// archiveCandidates is every index key a reader's stand may hold an awaited row under: each
// reader's logged confirmed batches, the keys snapshotted before the export, and confirmed, the
// object the cursor's last advance named, when there is one.
func (r *resourceRig) archiveCandidates(confirmed string) []string {
	var keys []string
	for _, b := range r.brokers {
		for _, rec := range recordsWith(b.Log(), "audit export batch confirmed", nil) {
			if key, _ := rec["index"].(string); key != "" {
				keys = append(keys, key)
			}
		}
	}
	keys = append(keys, r.indexKeys...)
	if confirmed != "" {
		keys = append(keys, confirmed)
	}
	return keys
}

// archivedIn is the first of keys whose index object in s holds p's row, or "".
func archivedIn(s *gcstest.GCS, keys []string, p auditPublished) string {
	for _, key := range keys {
		if indexHoldsCursor(s, key, p.Cursor) {
			return key
		}
	}
	return ""
}

// exportCursor is generation g's committed export cursor and the index object its last advance
// confirmed, or "" when it names none.
func (r *resourceRig) exportCursor(g audit.SourceGeneration) (audit.Cursor, string) {
	r.t.Helper()
	var phase string
	var xid, confirmed *string
	var id int64
	if err := r.admin.QueryRow(r.ctx, `select phase,xact_id::text,last_id,confirmed_object from audit_export_cursor where source_generation=$1`, g.String()).Scan(&phase, &xid, &id, &confirmed); err != nil {
		r.t.Fatal(err)
	}
	c, err := resourceCursorOf(g, phase, xid, id)
	if err != nil {
		r.t.Fatal(err)
	}
	if confirmed == nil {
		return c, ""
	}
	return c, *confirmed
}

// resourceCursorOf is the cursor an audit_export_cursor row's phase, xact_id and last_id name.
func resourceCursorOf(g audit.SourceGeneration, phase string, xid *string, id int64) (audit.Cursor, error) {
	c := audit.Cursor{Generation: g, AuditID: id, Phase: audit.CursorLegacy}
	if phase != "xid" {
		return c, nil
	}
	if xid == nil {
		return c, errors.New("xid cursor has no xid")
	}
	c.Phase = audit.CursorXact
	var err error
	c.XactID, err = strconv.ParseUint(*xid, 10, 64)
	return c, err
}

func (r *resourceRig) snapshotIndexKeys() {
	r.t.Helper()
	rows, err := r.admin.Query(r.ctx, `select source_generation::text,phase,xact_id::text,last_id from audit_export_cursor`)
	if err != nil {
		r.t.Fatal(err)
	}
	var cursors []audit.Cursor
	for rows.Next() {
		var generation, phase string
		var xid *string
		var id int64
		if err := rows.Scan(&generation, &phase, &xid, &id); err != nil {
			rows.Close()
			r.t.Fatal(err)
		}
		g, err := audit.ParseSourceGeneration(generation)
		if err != nil {
			rows.Close()
			r.t.Fatal(err)
		}
		c, err := resourceCursorOf(g, phase, xid, id)
		if err != nil {
			rows.Close()
			r.t.Fatal(err)
		}
		cursors = append(cursors, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	for _, c := range cursors {
		key, err := auditexport.IndexKey(c)
		if err != nil {
			r.t.Fatal(err)
		}
		r.indexKeys = append(r.indexKeys, key)
	}
}

type resourceCompareWriter struct {
	reader  io.Reader
	equal   bool
	n       int64
	first   int64
	scratch [32768]byte
}

func (w *resourceCompareWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		n := min(len(p), len(w.scratch))
		got, err := io.ReadFull(w.reader, w.scratch[:n])
		if err != nil {
			return total - len(p), fmt.Errorf("independent reference ended early after %d bytes", w.n)
		}
		for i := range got {
			if p[i] != w.scratch[i] && w.equal {
				w.equal = false
				w.first = w.n + int64(i)
			}
		}
		w.n += int64(n)
		p = p[n:]
	}
	return total, nil
}
func compareResourceReference(t *testing.T, f auditFixture, p auditPublished, stand *gcstest.GCS, key string) (bool, map[string]any) {
	t.Helper()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { err := f.writeReference(pw, p); _ = pw.CloseWithError(err); done <- err }()
	w := &resourceCompareWriter{reader: pr, equal: true, first: -1}
	h := sha256.New()
	form, err := readArchivedRow(stand, key, p.Cursor, io.MultiWriter(w, h))
	var extra [1]byte
	n, end := pr.Read(extra[:])
	_ = pr.Close()
	referenceErr := <-done
	equal := err == nil && referenceErr == nil && end == io.EOF && n == 0 && w.equal
	return equal, map[string]any{"bytes": w.n, "sha256": hex.EncodeToString(h.Sum(nil)), "form": form, "equal": equal, "first_difference": w.first, "reference_error": referenceErr != nil, "archive_error": err != nil}
}
