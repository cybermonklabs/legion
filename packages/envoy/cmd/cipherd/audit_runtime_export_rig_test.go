//go:build multiprocess

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	exportService       = "audit-export-service"
	exportLogin         = "system:serviceaccount:example:audit-export-login"
	exportAccount       = "system:serviceaccount:example:audit-export-pod"
	exportReaderAccount = "system:serviceaccount:example:audit-export-reader"
	exportReleaseSecret = "AUDIT_EXPORT_RELEASE"
)

// exportReaderAccounts are the grant-log readers BROKER_API_ACCOUNTS lists as access-review, each
// a page bucket of its own in each broker: the page load reads every broker with each of them at
// the admitted rate, five pages a second. A page of the period that holds the 8-MiB row took 87
// to 102 ms in a pod and holds its place through its encoding and writing too, so the bound's
// places finish some ten to thirty pages a second. Six accounts offer each broker thirty, more
// than that, so a page always waits at the bound, its places stay full for the whole case, and the
// pages past it wait or are refused. A waiting page takes a freed place in the same channel step
// that frees it, so the building gauge does not drop while one waits.
var exportReaderAccounts = []string{
	exportReaderAccount,
	"system:serviceaccount:example:audit-export-reader-2",
	"system:serviceaccount:example:audit-export-reader-3",
	"system:serviceaccount:example:audit-export-reader-4",
	"system:serviceaccount:example:audit-export-reader-5",
	"system:serviceaccount:example:audit-export-reader-6",
}

// exportRun records only properties selected by the common runner. Causal
// failures do not stop subsequent operations or suppress scenario-complete.
type exportRun struct {
	in         auditInputs
	e          *auditEvidence
	selected   map[string]bool
	seed       string
	incomplete bool
}

func (x *exportRun) judge(property, name string, ok bool, expected string, observed any) {
	if x.selected[property] {
		x.e.judge(auditProperty(property), name, ok, expected, observed)
	}
}
func (x *exportRun) unknown(property, name, why string) {
	if x.selected[property] {
		x.e.unknown(auditProperty(property), name, "complete actual runtime observation", why)
	}
}

// unknownWith records property UNKNOWN in name, with why and what was observed beside it.
func (x *exportRun) unknownWith(property, name, expected, why string, observed map[string]any) {
	if x.selected[property] {
		x.e.t.Errorf("UNKNOWN: %s in %s: %s", property, name, why)
		x.e.record(auditProperty(property), name, auditUnknown, expected, map[string]any{"why": why, "observed": observed})
	}
}

// judgeSettled judges property in name as judge does once round, the round its archive read
// waited for (awaitRoundSettled), settled; one whose settle is a missing observation (missing)
// records property UNKNOWN with why and observed instead, never PASS or FAIL.
func (x *exportRun) judgeSettled(round exportRoundSettle, property, name string, ok bool, expected string, observed map[string]any) {
	if why := round.missing(); why != "" {
		x.unknownWith(property, name, expected, why, observed)
		return
	}
	x.judge(property, name, ok, expected, observed)
}
func (x *exportRun) wants(properties ...string) bool {
	for _, p := range properties {
		if x.selected[p] {
			return true
		}
	}
	return false
}
func (x *exportRun) subcase(t *testing.T, name string, run func(*testing.T)) {
	finished := false
	passed := t.Run(name, func(child *testing.T) { run(child); finished = true })
	x.incomplete = x.incomplete || !finished || !passed
}
func (x *exportRun) complete(description string) {
	if !x.incomplete {
		x.e.record("", "scenario-complete", auditPass, description, "complete")
	}
}

type exportBroker struct {
	p         *brokerProcess
	container *containedBroker
}

func (b *exportBroker) stop(t *testing.T, crash bool) {
	t.Helper()
	if b == nil {
		return
	}
	if b.container != nil {
		if crash {
			b.container.Kill(t)
			<-b.p.Exited
		} else if err := b.container.Stop(t); err != nil {
			t.Fatal("stop the owned export container: ", err)
		}
		return
	}
	if crash {
		_ = b.p.Cmd.Process.Kill()
		<-b.p.Exited
		return
	}
	b.p.Terminate(t)
	if err := b.p.AwaitExit(t); err != nil {
		t.Fatal("stop the supplied broker: ", err)
	}
}

type exportRig struct {
	t             *testing.T
	x             *exportRun
	ctx           context.Context
	dsn           string
	db            *pgx.Conn
	front         *front
	storage       *exportStorage
	issuer        *oidctest.Issuer
	key           *oidctest.Key
	files         []string
	env           []string
	binary        string
	pageBound     int
	relays        [2]*pgrelay.Relay
	brokers       [2]*exportBroker
	routePrepared [2]bool
	monitor       *backendMonitor
	session       requesterSession
	// started is each slot a broker was started in, so whose relay carried its source work, and
	// startedAt when the slot's latest broker was started.
	started   [2]bool
	startedAt [2]time.Time
	// cpu is the brokers' CPU sampler of a timed case that started one (startCPU), which its run
	// timing reads; nil otherwise.
	cpu *brokerCPU
}

func newExportRig(t *testing.T, x *exportRun, suppliedDSN string) *exportRig {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required; runtime proof cannot skip")
	}
	r := &exportRig{t: t, x: x, ctx: testwait.Context(t), dsn: suppliedDSN, front: newFront(t), storage: newExportStorage(t), issuer: oidctest.New(t), binary: x.in.broker, pageBound: api.GrantLogPageBound}
	if r.dsn == "" {
		r.dsn = storetest.DatabaseURL(t)
	}
	code, _, _ := exportCommand(t, x.in.broker, []string{"BROKER_DATABASE_URL=" + r.dsn}, "migrate")
	if code != 0 {
		t.Fatal("the supplied broker could not migrate its isolated export database")
	}
	r.db = connectToBroker(t, r.dsn)
	// server_version_num is text to SHOW; current_setting's integer reading of it is what pgx scans
	// into an int.
	var version int
	if err := r.db.QueryRow(r.ctx, "select current_setting('server_version_num')::int").Scan(&version); err != nil || version/10000 != 18 {
		t.Fatalf("export proof needs PostgreSQL 18; server_version_num=%d, err=%v", version, err)
	}
	r.key = r.issuer.PublishKey(t, "audit-export-key")
	secrets := exportWriteFixture(t, "export-secrets.json", []byte(`{"secrets":[{"name":"`+testSecretsPrefix+`audit-export-release","tags":{"owner":"shared","tier":"agent"},"value":"audit-export-synthetic-value"}]}`))
	r.env = []string{
		"BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=" + r.front.URL,
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + secrets,
		"BROKER_K8S_OIDC_ISSUER=" + r.issuer.URL(), "BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_SERVICE_LOGINS=" + exportService + "=" + exportLogin,
		"BROKER_SERVICES=" + exportService + "=" + exportAccount,
		"BROKER_API_ACCOUNTS=" + exportAPIAccounts(),
		"BROKER_DRAIN_SECONDS=0", "BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
	}
	r.env = append(productionEnv(t, r.env), r.env...)
	for _, pair := range r.env {
		_, value, _ := strings.Cut(pair, "=")
		if info, err := os.Stat(value); err == nil && info.Mode().IsRegular() {
			// Synthetic serving files, readable by the non-root contained process.
			if err := os.Chmod(value, 0o644); err != nil {
				t.Fatal(err)
			}
			r.files = append(r.files, value)
		}
	}
	parsed, err := url.Parse(r.dsn)
	if err != nil {
		t.Fatal("the scenario database URL does not parse")
	}
	for i := range r.relays {
		r.relays[i] = pgrelay.Start(t, parsed.Host)
	}
	r.monitor = startBackendMonitor(t, r.ctx, r.dsn, r.relays[0], r.relays[1])
	return r
}

func exportWriteFixture(t *testing.T, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// exportAPIAccounts is BROKER_API_ACCOUNTS: every reader account, each listed as access-review.
func exportAPIAccounts() string {
	entries := make([]string, 0, len(exportReaderAccounts))
	for _, account := range exportReaderAccounts {
		entries = append(entries, "access-review="+account)
	}
	return strings.Join(entries, " ")
}

func (r *exportRig) start(slot int, enabled, contained bool, extra ...string) *exportBroker {
	r.t.Helper()
	if r.brokers[slot] != nil {
		r.stop(slot, false)
	}
	dsn, err := r.relays[slot].URL(r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	u, _ := url.Parse(dsn)
	q := u.Query()
	q.Set("application_name", "audit-runtime-"+strconv.Itoa(slot))
	u.RawQuery = q.Encode()
	env := append(append([]string(nil), r.env...), "BROKER_DATABASE_URL="+u.String())
	if enabled {
		env = append(env, "BROKER_AUDIT_EXPORT_BUCKET=audit-runtime", "BROKER_AUDIT_TEST_GCS_URL="+r.storage.server.URL)
	} else {
		env = append(env, "BROKER_AUDIT_EXPORT_BUCKET=", "BROKER_AUDIT_TEST_GCS_URL=")
	}
	env = append(env, extra...)
	// Only exportNetwork selects this rig's capacity target. The override is explicit and last.
	if r.binary != r.x.in.broker {
		env = append(env, capacityPageBoundEnv)
	}
	r.x.e.record("", "export-broker-start", auditPass, "concrete rig's binary and effective bound", map[string]any{"slot": slot, "binary_sha256": runtimeBinaryDigest(r.t, r.binary), "bound": r.pageBound, "capacity": r.binary != r.x.in.broker})
	b := &exportBroker{}
	r.startedAt[slot] = time.Now()
	if contained {
		// Only contained burst rigs use the direct service route. History rigs
		// must retain the second cluster their own supplied DSN names.
		if !r.routePrepared[slot] {
			if err := prepareAuditRelay(r.t, r.relays[slot]); err != nil {
				r.t.Fatal("prepare the measured PostgreSQL relay route: ", err)
			}
			r.routePrepared[slot] = true
		}
		b.container = startContainedBroker(r.t, containedOptions{Binary: r.binary, Env: env, Files: r.files, Name: "export-" + strconv.Itoa(slot)})
		b.p = b.container.brokerProcess
	} else {
		b.p = startBroker(r.t, brokerOptions{Binary: r.binary, Env: env})
	}
	r.brokers[slot], r.started[slot] = b, true
	if slot == 0 {
		r.front.route(r.t, b.p)
	}
	return b
}
func (r *exportRig) stop(slot int, crash bool) {
	b := r.brokers[slot]
	r.brokers[slot] = nil
	b.stop(r.t, crash)
}
func (r *exportRig) restart(slot int) { r.stop(slot, false); r.start(slot, true, false) }

func exportCommand(t *testing.T, binary string, env []string, args ...string) (int, []byte, []byte) {
	t.Helper()
	code, out, errs, err := exportRunCommand(testwait.Context(t), binary, env, args...)
	if err != nil {
		t.Fatalf("start supplied command: %v", err)
	}
	return code, out, errs
}

// exportRunCommand runs binary under ctx and answers its exit and output, or the error that kept
// it from starting: exportCommand for a goroutine other than the test's, which must not fail t.
func exportRunCommand(ctx context.Context, binary string, env []string, args ...string) (int, []byte, []byte, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR")}, env...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return 0, nil, nil, err
	}
	return cmd.ProcessState.ExitCode(), out.Bytes(), errs.Bytes(), nil
}
func (r *exportRig) rotate(fresh string) (int, []byte) {
	code, out, _ := exportCommand(r.t, r.x.in.broker, []string{"BROKER_DATABASE_URL=" + r.dsn}, "audit-generation", "rotate", fresh)
	return code, out
}
func (r *exportRig) generation() audit.SourceGeneration {
	var id string
	if err := r.db.QueryRow(r.ctx, "select active::text from audit_generation_registry").Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	value, err := audit.ParseSourceGeneration(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return value
}
func (r *exportRig) cursor(g audit.SourceGeneration) audit.Cursor {
	var phase, xid string
	var id int64
	if err := r.db.QueryRow(r.ctx, "select phase,coalesce(xact_id::text,'0'),last_id from audit_export_cursor where source_generation=$1", g.String()).Scan(&phase, &xid, &id); err != nil {
		r.t.Fatal(err)
	}
	c := audit.Cursor{Generation: g, AuditID: id, Phase: audit.CursorLegacy}
	if phase == "xid" {
		c.Phase = audit.CursorXact
		c.XactID, _ = strconv.ParseUint(xid, 10, 64)
	}
	return c
}

// newest reads generation g's newest committed audit row in export order: the row with the
// highest xact_id, the highest id among those, or, when no row of g has an xact_id, the legacy
// row with the highest id, since the legacy phase is exported first.
func (r *exportRig) newest(g audit.SourceGeneration) audit.Cursor {
	var xid string
	var id int64
	if err := r.db.QueryRow(r.ctx, "select coalesce(xact_id::text, ''), id from audit where source_generation = $1 order by xact_id desc nulls last, id desc limit 1", g.String()).Scan(&xid, &id); err != nil {
		r.t.Fatal(err)
	}
	if xid == "" {
		return audit.Cursor{Generation: g, Phase: audit.CursorLegacy, AuditID: id}
	}
	x, _ := strconv.ParseUint(xid, 10, 64)
	return audit.Cursor{Generation: g, Phase: audit.CursorXact, XactID: x, AuditID: id}
}
func (r *exportRig) restoreCursor(c audit.Cursor) {
	phase := "legacy"
	var xid any
	if c.Phase == audit.CursorXact {
		phase = "xid"
		xid = strconv.FormatUint(c.XactID, 10)
	}
	if _, err := r.db.Exec(r.ctx, "update audit_export_cursor set phase=$2,xact_id=$3::text::xid8,last_id=$4,confirmed_object=null,confirmed_object_generation=null where source_generation=$1", c.Generation.String(), phase, xid, c.AuditID); err != nil {
		r.t.Fatal(err)
	}
}
func (r *exportRig) append(n int, width int, label string) []audit.Cursor {
	rows, err := r.db.Query(r.ctx, `insert into audit(kind,actor,detail,facts)
		select 'request.created','audit-runtime',jsonb_build_object('note',$3::text || repeat('q', $2::int) || i::text),'{}'::jsonb
		from generate_series(1,$1::int) i returning source_generation::text,xact_id::text,id`, n, width, label)
	if err != nil {
		r.t.Fatal("append bounded audit fixture: ", err)
	}
	defer rows.Close()
	var out []audit.Cursor
	for rows.Next() {
		var g, x string
		var id int64
		if err := rows.Scan(&g, &x, &id); err != nil {
			r.t.Fatal(err)
		}
		gen, _ := audit.ParseSourceGeneration(g)
		xid, _ := strconv.ParseUint(x, 10, 64)
		out = append(out, audit.Cursor{Generation: gen, Phase: audit.CursorXact, XactID: xid, AuditID: id})
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return out
}
func (r *exportRig) await(c audit.Cursor) bool {
	auditWait(120*time.Second, func() bool {
		return r.cursor(c.Generation).Compare(c) >= 0 || r.unexported()
	})
	return r.cursor(c.Generation).Compare(c) >= 0
}

// awaitSettled waits as await does and reports whether the exporter settled on the row at c: the
// cursor reached c, or a running exporter logged that a round left work unexported. False is a
// missing observation, never the outcome a caller judges.
func (r *exportRig) awaitSettled(c audit.Cursor) bool {
	return r.await(c) || r.unexported()
}

// unexported reports whether a running exporter logged that a round left work unexported.
func (r *exportRig) unexported() bool {
	for _, broker := range r.brokers {
		if broker == nil {
			continue
		}
		// The substring test skips parsing a log that cannot hold the record.
		if log := broker.p.Log(); strings.Contains(log, auditRoundFailed) && len(recordsWith(log, auditRoundFailed, nil)) > 0 {
			return true
		}
	}
	return false
}

// failedRoundClasses is the class of each round every running exporter logged failing, slot by
// slot (auditFailedRoundClasses), none of the errors' text.
func (r *exportRig) failedRoundClasses() [][]string {
	classes := make([][]string, len(r.brokers))
	for slot, broker := range r.brokers {
		if broker != nil {
			classes[slot] = auditFailedRoundClasses(broker.p.Log(), 0)
		}
	}
	return classes
}

// exportRoundBound is how long awaitRound waits for a discovery to end, and how long
// awaitRoundSettled then waits for the round of one that offered candidates to settle.
const exportRoundBound = 30 * time.Second

// awaitRound reports whether an export discovery on slot's relay that began after after ended
// within exportRoundBound (exportDiscoveryAfter).
func (r *exportRig) awaitRound(slot int, after time.Time) bool {
	return auditWait(exportRoundBound, func() bool {
		_, ended := exportDiscoveryAfter(r.relays[slot].Transactions(), after)
		return ended
	})
}

// exportRoundSettle is what awaitRoundSettled observed of a round: whether its discovery ended,
// how many candidates that discovery offered, and how the round settled.
type exportRoundSettle struct {
	ended   bool
	offered int
	// settle is "discovery-end" for a discovery that offered none, and "batch-confirmed" or
	// "round-failed" for the broker's record of the round of one that offered rows; else
	// "no-discovery" when none ended, "unrecorded" when the relay did not record its keyset reads,
	// and "unobserved" when no such record came within exportRoundBound.
	settle string
}

// missing is why s is no observation of a settled round, which its caller records UNKNOWN; ""
// when the round settled, and when no discovery ended, which its caller judges as it judges
// awaitRound's false.
func (s exportRoundSettle) missing() string {
	switch s.settle {
	case "unrecorded":
		return "the relay recorded no keyset read of the round's discovery, or one whose answer never ended, so what it offered is unknown"
	case "unobserved":
		return "the round of a discovery that offered " + strconv.Itoa(s.offered) + " candidates logged neither a confirmed batch nor a failed round within " + exportRoundBound.String()
	}
	return ""
}

// awaitRoundSettled waits, as awaitRound does, for the first export discovery on slot's relay that
// began after after to end, and then for the round it belongs to to settle, so that its caller
// judges what that round archived and not what the archive held as the discovery ended: the
// exporter fills, publishes and confirms a batch only after its discovery's transaction has ended
// (auditexport's drainGeneration and exportBatch). The discovery's candidates are the DataRows of
// its keyset reads (exportDiscoveryAfter). One that offered none settles its round at its end.
// One that offered rows settles once the log of the broker in slot holds an "audit export batch
// confirmed" or auditRoundFailed record logged after that end (roundLogged), which it waits at
// most exportRoundBound for. A settle not seen by then, or a discovery whose keyset reads the
// relay did not record, is a missing observation (missing): its caller records it UNKNOWN, never
// PASS or FAIL.
func (r *exportRig) awaitRoundSettled(slot int, after time.Time) exportRoundSettle {
	s := exportRoundSettle{settle: "no-discovery"}
	if !r.awaitRound(slot, after) {
		return s
	}
	d, _ := exportDiscoveryAfter(r.relays[slot].Transactions(), after)
	s.ended, s.offered = true, d.offered
	switch {
	case !d.recorded:
		s.settle = "unrecorded"
	case d.offered == 0:
		s.settle = "discovery-end"
	default:
		s.settle = "unobserved"
		auditWait(exportRoundBound, func() bool {
			b := r.brokers[slot]
			if b == nil {
				return false
			}
			if logged := roundLogged(b.p.Log(), d.end); logged != "" {
				s.settle = logged
				return true
			}
			return false
		})
	}
	return s
}

// exportDiscovery is an ended export discovery as its relay recorded it: when it ended, and the
// candidates it offered, the DataRows its keyset reads answered (exportKeysetRead); a row of any
// other statement, its generation-state read's among them, is no candidate. recorded is whether
// the relay recorded those reads: at least one, each answered to its end.
type exportDiscovery struct {
	end      time.Time
	offered  int
	recorded bool
}

// exportDiscoveryAfter is, of txs, the export discovery that began first after after among those
// that have ended, and whether there is one.
func exportDiscoveryAfter(txs []pgrelay.Transaction, after time.Time) (exportDiscovery, bool) {
	first := -1
	for i, tx := range txs {
		if tx.Begin.After(after) && !tx.End.IsZero() && sourceKindOf(tx) == "discovery" && (first < 0 || tx.Begin.Before(txs[first].Begin)) {
			first = i
		}
	}
	if first < 0 {
		return exportDiscovery{}, false
	}
	d := exportDiscovery{end: txs[first].End}
	reads, answered := 0, true
	for _, s := range txs[first].Statements {
		if exportKeysetRead(s.SQL) {
			reads++
			d.offered += s.Rows
			answered = answered && !s.End.IsZero()
		}
	}
	d.recorded = reads > 0 && answered
	return d, true
}

// exportKeysetRead reports whether sql is one of the two keyset reads of the store's
// readCandidates, the legacy phase's or the xid phase's, matched as the discovery's closed
// statement list matches them (checkSourcePremise).
func exportKeysetRead(sql string) bool {
	q := sourceSQL(sql)
	return strings.HasPrefix(q, "select id, at from audit where source_generation = $1 and xact_id is null") || strings.HasPrefix(q, "select xact_id::text, id, at from audit where source_generation = $1 and xact_id is not null")
}

// roundLogged is how log records a round ending after since: "batch-confirmed" for an "audit
// export batch confirmed" record, "round-failed" for an auditRoundFailed one, whichever it holds
// first, and "" for neither. A record is dated by its own time, so none the log held at since
// counts.
func roundLogged(log string, since time.Time) string {
	// The substring test skips parsing a log that cannot hold either record.
	if !strings.Contains(log, "audit export batch confirmed") && !strings.Contains(log, auditRoundFailed) {
		return ""
	}
	for line := range strings.Lines(log) {
		record, ok := logRecord(line)
		if !ok {
			continue
		}
		var settle string
		switch record["message"] {
		case "audit export batch confirmed":
			settle = "batch-confirmed"
		case auditRoundFailed:
			settle = "round-failed"
		default:
			continue
		}
		stamp, _ := record["time"].(string)
		if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil && at.After(since) {
			return settle
		}
	}
	return ""
}
func (r *exportRig) cliSession() requesterSession {
	if r.session.enrollmentID != "" {
		return r.session
	}
	pods := podBroker{t: r.t, base: r.front.URL, issuer: r.issuer, key: r.key, audience: enrolmentAudience}
	r.session = enrolCLIPod(r.t, r.x.in.agentSecrets, pods, pods.logIn(exportService, exportLogin), exportService, exportAccount, "audit-export-pod")
	return r.session
}
func (r *exportRig) release() bool {
	ok, err := r.releaseIn(r.cliSession())
	if err != nil {
		r.t.Fatalf("start supplied command: %v", err)
	}
	return ok
}

// releaseIn is release through the already open session s, for a goroutine other than the test's:
// a CLI that does not start is its error.
func (r *exportRig) releaseIn(s requesterSession) (bool, error) {
	code, out, _, err := exportRunCommand(r.ctx, r.x.in.agentSecrets, agentSecretsEnv(r.front.URL, s.keyDir), exportReleaseSecret, "--reason", "audit archive availability", "--", "sh", "-c", `test "$AUDIT_EXPORT_RELEASE" = audit-export-synthetic-value && printf release-ok`)
	return err == nil && code == 0 && string(out) == "release-ok", err
}
func exportCLI(t *testing.T, binary, base, keyDir string, args ...string) (int, []byte, []byte) {
	t.Helper()
	return exportCommand(t, binary, agentSecretsEnv(base, keyDir), args...)
}
func (r *exportRig) readerToken() string {
	return r.issuer.Mint(r.t, r.key, r.issuer.Claims(exportReaderAccount, enrolmentAudience))
}

// readerTokens is one token of each reader account, exportReaderAccounts' order.
func (r *exportRig) readerTokens() []string {
	tokens := make([]string, 0, len(exportReaderAccounts))
	for _, account := range exportReaderAccounts {
		tokens = append(tokens, r.issuer.Mint(r.t, r.key, r.issuer.Claims(account, enrolmentAudience)))
	}
	return tokens
}

// grant-log is a real serving path on the work pool. Status and completion, never row bodies,
// are retained. It reads the period that ended two hours before the read, which awaitLogClosed
// waits for the brokers to close.
func (r *exportRig) readLog(ctx context.Context, slot int, token string) int {
	return r.readPage(ctx, slot, token, time.Now().Add(-3*time.Hour), time.Now().Add(-2*time.Hour)).Status
}

// awaitLogClosed waits until the brokers' own mark ticks have closed the period that ended an hour
// ago (awaitGrantLogPeriodClosed). Every period readLog reads ends two hours before its read, so
// each read of the next hour reads a period closed by then, and a case that times its reads waits
// here before it starts its clock rather than in the middle of it.
func (r *exportRig) awaitLogClosed() {
	r.t.Helper()
	awaitGrantLogPeriodClosed(r.t, r.dsn, time.Now().Add(-time.Hour))
}

// readPage reads one page of the period from since to until from the broker in slot
// (grantLogPage); with no broker there, it answers no answer.
func (r *exportRig) readPage(ctx context.Context, slot int, token string, since, until time.Time) pageAnswer {
	b := r.brokers[slot]
	if b == nil {
		return pageAnswer{Slot: slot}
	}
	a := grantLogPage(ctx, b.p.Addr, token, grantLogPeriod(since, until))
	a.Slot = slot
	return a
}

// premiseSettle is the longest assertPremise waits for the transactions it judges to end: by
// then each that began before its read has ended or is past the ten-second premise.
const premiseSettle = 11 * time.Second

// premiseSettled reports whether, at now, every transaction of txs has ended or, its ending
// ReadyForQuery never seen by the relay, is no longer running under unconfirmedEndRule, as the
// reader-resources premise judges it at a check while the run goes on. Such a transaction runs
// until a witness decides its end: a closing statement's CommandComplete COMMIT or ROLLBACK;
// else, while its relay connection in conns is open, the passing of ten seconds after BEGIN, an
// overrun; else the first 100-ms probe sent after its BEGIN's reply that found its backend gone
// or out of a transaction, or, sent more than ten seconds after BEGIN, still in one. Without one
// it runs until ten seconds after BEGIN have passed and a probe sent after them has answered. It
// answers whether a premise judgment of txs judges each at its end or past it.
func premiseSettled(txs []pgrelay.Transaction, conns []pgrelay.Connection, samples []backendSample, probes []backendProbe, now time.Time) bool {
	closed := premiseCloses(conns)
	for _, tx := range txs {
		if tx.End.IsZero() && unconfirmedEndRule(tx, closed[tx.Conn], probes, samples, now, false).Rule == "running" {
			return false
		}
	}
	return true
}

// premiseCloses is when each connection of conns closed, by its serial (zero while open).
func premiseCloses(conns []pgrelay.Connection) map[int]time.Time {
	closed := make(map[int]time.Time, len(conns))
	for _, c := range conns {
		closed[c.Serial] = c.Closed
	}
	return closed
}

// premiseSpan is every transaction of txs that began at or after after and before read, but
// those held leaves out (nil leaves out none).
func premiseSpan(txs []pgrelay.Transaction, after, read time.Time, held func(pgrelay.Transaction) bool) []pgrelay.Transaction {
	var span []pgrelay.Transaction
	for _, tx := range txs {
		if !tx.Begin.Before(after) && tx.Begin.Before(read) && (held == nil || !held(tx)) {
			span = append(span, tx)
		}
	}
	return span
}

// premiseLongest is, for each source kind of txs (sourceKindOf, the kinds checkSourcePremise
// counts), the longest any of its transactions whose end the relay confirmed ran from its BEGIN
// to that end, in seconds. It answers how far under the ten-second premise each kind stayed. A
// transaction with no confirmed end is left out: a witness judges its end (unconfirmedEndRule).
func premiseLongest(txs []pgrelay.Transaction) map[string]float64 {
	longest := map[string]float64{}
	for _, tx := range txs {
		kind := sourceKindOf(tx)
		if kind == "" || tx.End.IsZero() {
			continue
		}
		longest[kind] = max(longest[kind], tx.End.Sub(tx.Begin).Seconds())
	}
	return longest
}

// cpuStatDeltaKeys are the cgroup cpu.stat counters a fill's CPUDelta subtracts: the CPU the
// broker's cgroup used, whole and as user and system time, how many of its quota periods passed,
// how many of those throttled it, and for how long.
var cpuStatDeltaKeys = []string{"usage_usec", "user_usec", "system_usec", "nr_periods", "nr_throttled", "throttled_usec"}

// cpuStatRead is one read of a contained broker's cgroup cpu.stat that fillCPUObserver started as
// a READ COMMITTED READ ONLY BEGIN, or a fill's COMMIT or ROLLBACK, reached the broker's relay: the
// broker's slot, the relay connection and backend, the statement it was started for (its ordinal
// on that connection and its first word), when the read was sent and when it answered, and the
// file's counters (cpuStat), or the error that left them unread.
type cpuStatRead struct {
	Slot      int              `json:"slot"`
	Conn      int              `json:"conn"`
	PID       uint32           `json:"pid"`
	Ordinal   int              `json:"ordinal"`
	Statement string           `json:"statement"`
	Sent      time.Time        `json:"sent"`
	Done      time.Time        `json:"done"`
	Values    map[string]int64 `json:"values,omitempty"`
	Error     string           `json:"error,omitempty"`
}

// cpuStat reads a cgroup v2 cpu.stat file: one key and one count per line. It fails on any other
// line, and on a file with no usage_usec, which every cgroup v2 cpu.stat holds.
func cpuStat(raw string) (map[string]int64, error) {
	values := map[string]int64{}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("cpu.stat line %q is not a key and a count", line)
		}
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cpu.stat line %q is not a key and a count", line)
		}
		values[fields[0]] = n
	}
	if _, ok := values["usage_usec"]; !ok {
		return nil, errors.New("cpu.stat holds no usage_usec")
	}
	return values, nil
}

// fillWait counts the 100-ms samples of one fill's backend in one state and wait event, "" for a
// NULL wait event.
type fillWait struct {
	State         string `json:"state"`
	WaitEventType string `json:"wait_event_type"`
	WaitEvent     string `json:"wait_event"`
	Samples       int    `json:"samples"`
}

// fillTiming is where one per-row fill's time went, from its BEGIN reaching the relay to the
// ReadyForQuery after its COMMIT or ROLLBACK (fillTimings).
type fillTiming struct {
	// Conn is the relay connection the fill ran on and PID its backend. Begin is its BEGIN's
	// Start, End the Ready of the statement that closed it, zero when the relay never saw it, and
	// Seconds the span from Begin to End, zero when End is.
	Conn    int       `json:"conn"`
	PID     uint32    `json:"pid"`
	Begin   time.Time `json:"begin"`
	End     time.Time `json:"end"`
	Seconds float64   `json:"seconds"`
	// Statements counts its statements, FetchCount its FETCHes and MoveCount its MOVEs. FetchBytes
	// is the DataRow bytes each FETCH answered on the wire (pgrelay.Statement.Bytes), in order.
	Statements int     `json:"statements"`
	FetchCount int     `json:"fetch_count"`
	FetchBytes []int64 `json:"fetch_bytes"`
	MoveCount  int     `json:"move_count"`
	// BackendSeconds sums, over its statements that have both, Ready minus Start: from the
	// statement reaching the relay to the ReadyForQuery after it. The relay forwards an answer as
	// it reads it, so a broker slow to take a large answer off its socket holds the relay's write
	// and delays that ReadyForQuery: this time holds the broker's reading of each answer beside
	// the server's work, and Waits tells the two apart (Client/ClientWrite is the backend waiting
	// for its client, the relay and through it the broker, to take the answer).
	BackendSeconds float64 `json:"backend_seconds"`
	// BrokerSeconds sums the gaps from one statement's Ready to the next one's Start, where both
	// are set: the broker's own time between statements, decoding a FETCH's rows and choosing the
	// next statement.
	BrokerSeconds float64 `json:"broker_seconds"`
	// UnaccountedSeconds is Seconds minus both, the time no statement's Start and Ready bound, as
	// when a statement has no Ready; zero when End is.
	UnaccountedSeconds float64 `json:"unaccounted_seconds"`
	// BeginCPU and EndCPU are the broker's cpu.stat reads fillCPUObserver started for the fill's
	// BEGIN and for its COMMIT or ROLLBACK, matched by connection and statement ordinal, nil where
	// it started none. CPUDelta is EndCPU's counters minus BeginCPU's for cpuStatDeltaKeys, nil
	// when either read is missing or failed. The counters are the broker's whole cgroup, every
	// goroutine of it, from a little after BEGIN to a little after the closing statement was sent
	// (each read's Sent and Done say how much): how much of its 500m quota the broker used while
	// the fill ran, and how long that quota throttled it.
	BeginCPU *cpuStatRead     `json:"begin_cpu"`
	EndCPU   *cpuStatRead     `json:"end_cpu"`
	CPUDelta map[string]int64 `json:"cpu_delta,omitempty"`
	// Waits counts the 100-ms samples of its backend from Begin to End (with no End, every later
	// one) by state and wait event, sorted by those: what the server's share of the time waited on.
	Waits []fillWait `json:"waits"`
}

// fillTimings answers a fillTiming for each per-row fill of txs (sourceKindOf "fill") that began
// at or after after, in the order they began, from its statements as the relay recorded them,
// reads (the cpu.stat reads of the broker whose relay recorded txs) and samples (the 100-ms
// backend samples). A fill that comes near the ten-second premise then shows where its margin
// went: how much the server and the broker's reading of the answers took (BackendSeconds, with
// Waits saying which), how much the broker took between statements (BrokerSeconds), and how long
// the broker's CPU quota throttled it meanwhile (CPUDelta). It does no I/O and judges nothing.
func fillTimings(txs []pgrelay.Transaction, reads []cpuStatRead, samples []backendSample, after time.Time) []fillTiming {
	type statementKey struct{ conn, ordinal int }
	started := make(map[statementKey]cpuStatRead, len(reads))
	for _, read := range reads {
		started[statementKey{read.Conn, read.Ordinal}] = read
	}
	readFor := func(s pgrelay.Statement) *cpuStatRead {
		if read, ok := started[statementKey{s.Conn, s.Ordinal}]; ok {
			return &read
		}
		return nil
	}
	out := []fillTiming{}
	for _, tx := range txs {
		if tx.Begin.Before(after) || sourceKindOf(tx) != "fill" {
			continue
		}
		f := fillTiming{Conn: tx.Conn, PID: tx.PID, Begin: tx.Begin, End: tx.End, Statements: len(tx.Statements), FetchBytes: []int64{}, Waits: []fillWait{}}
		var backend, broker time.Duration
		for i, s := range tx.Statements {
			q := sourceSQL(s.SQL)
			switch {
			case strings.HasPrefix(q, "fetch "):
				f.FetchCount++
				f.FetchBytes = append(f.FetchBytes, s.Bytes)
			case strings.HasPrefix(q, "move "):
				f.MoveCount++
			}
			if !s.Start.IsZero() && !s.Ready.IsZero() {
				backend += s.Ready.Sub(s.Start)
			}
			if i > 0 && !tx.Statements[i-1].Ready.IsZero() && !s.Start.IsZero() {
				broker += s.Start.Sub(tx.Statements[i-1].Ready)
			}
		}
		f.BackendSeconds, f.BrokerSeconds = backend.Seconds(), broker.Seconds()
		if !tx.End.IsZero() {
			f.Seconds = tx.End.Sub(tx.Begin).Seconds()
			f.UnaccountedSeconds = (tx.End.Sub(tx.Begin) - backend - broker).Seconds()
		}
		if len(tx.Statements) > 0 {
			f.BeginCPU = readFor(tx.Statements[0])
		}
		if len(tx.Statements) > 1 {
			f.EndCPU = readFor(tx.Statements[len(tx.Statements)-1])
		}
		if f.BeginCPU != nil && f.EndCPU != nil && f.BeginCPU.Error == "" && f.EndCPU.Error == "" {
			f.CPUDelta = map[string]int64{}
			for _, key := range cpuStatDeltaKeys {
				begin, inBegin := f.BeginCPU.Values[key]
				end, inEnd := f.EndCPU.Values[key]
				if inBegin && inEnd {
					f.CPUDelta[key] = end - begin
				}
			}
		}
		counts := map[fillWait]int{}
		for _, s := range samples {
			if sampleInTransaction(s, tx) {
				counts[fillWait{State: s.State, WaitEventType: s.WaitEventType, WaitEvent: s.WaitEvent}]++
			}
		}
		for w, n := range counts {
			w.Samples = n
			f.Waits = append(f.Waits, w)
		}
		slices.SortFunc(f.Waits, func(a, b fillWait) int {
			return cmp.Or(cmp.Compare(a.State, b.State), cmp.Compare(a.WaitEventType, b.WaitEventType), cmp.Compare(a.WaitEvent, b.WaitEvent))
		})
		out = append(out, f)
	}
	slices.SortStableFunc(out, func(a, b fillTiming) int { return a.Begin.Compare(b.Begin) })
	return out
}

// fillCPUObserver reads the cgroup cpu.stat of each contained broker of a rig as each of its
// per-row fills begins and ends, so fillTimings can set a fill's span beside the CPU its broker
// used and was throttled for over it. A Steer hook on the broker's relay, which steers nothing,
// starts one read on a goroutine of its own when a READ COMMITTED READ ONLY BEGIN reaches the
// relay, and one when the COMMIT or ROLLBACK of the transaction that BEGIN opened does, if that
// transaction declared the fill's cursor. A run begins as a fill does, so its BEGIN is read too; a
// discovery and a lag sample begin REPEATABLE READ and a write without READ ONLY, so none of them
// is read. Each read runs cat in the broker's container (containedBroker.Exec), whose CPU that
// cgroup counts too, so it reads at fills alone, never at a write's COMMIT. A read that fails is
// kept with its error and fails nothing. Only the writer-produced judged case runs it: a drain's
// thousands of fills would each pay two container execs.
type fillCPUObserver struct {
	mu      sync.Mutex
	stopped bool
	// source is each relay connection, by slot and serial, whose open transaction a READ COMMITTED
	// READ ONLY BEGIN opened, true once that transaction declared the fill's cursor.
	source  map[[2]int]bool
	reads   []cpuStatRead
	stops   []func()
	pending sync.WaitGroup
	once    sync.Once
}

// observeFillCPU starts a fillCPUObserver on the relay of each slot r started a contained broker
// in. A case installs it before any hook of its own: a statement goes to the hooks oldest first
// and stops at the first that steers it, so a later hook that steers a statement cannot keep this
// one from seeing it.
func (r *exportRig) observeFillCPU() *fillCPUObserver {
	o := &fillCPUObserver{source: map[[2]int]bool{}}
	for slot, b := range r.brokers {
		if !r.started[slot] || b == nil || b.container == nil {
			continue
		}
		container := b.container
		o.stops = append(o.stops, r.relays[slot].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
			o.observe(r.t, slot, container, s)
			return pgrelay.Steering{}
		}))
	}
	r.t.Cleanup(func() { o.stop() })
	return o
}

// observe starts the read s calls for, if any, and returns at once: it runs on the relay
// connection's goroutine before the relay forwards s.
func (o *fillCPUObserver) observe(t *testing.T, slot int, container *containedBroker, s pgrelay.StatementStart) {
	q := sourceSQL(s.SQL)
	conn := [2]int{slot, s.Conn}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped {
		return
	}
	which := ""
	switch {
	case q == "begin" || strings.HasPrefix(q, "begin "):
		if strings.Contains(q, "read committed") && strings.Contains(q, "read only") {
			o.source[conn], which = false, "begin"
		} else {
			delete(o.source, conn)
		}
	case strings.HasPrefix(q, "declare "+auditFillCursor+" "):
		if _, open := o.source[conn]; open {
			o.source[conn] = true
		}
	case (q == "commit" || q == "rollback") && (s.Status == 'T' || s.Status == 'E'):
		if o.source[conn] {
			which = q
		}
		delete(o.source, conn)
	}
	if which == "" {
		return
	}
	o.pending.Add(1)
	go func() {
		defer o.pending.Done()
		read := cpuStatRead{Slot: slot, Conn: s.Conn, PID: s.PID, Ordinal: s.Ordinal, Statement: which, Sent: time.Now()}
		out, code := container.Exec(t, "cat /sys/fs/cgroup/cpu.stat")
		read.Done = time.Now()
		if code != 0 {
			read.Error = fmt.Sprintf("exit %d: %s", code, strings.TrimSpace(out))
		} else if values, err := cpuStat(out); err != nil {
			read.Error = err.Error()
		} else {
			read.Values = values
		}
		o.mu.Lock()
		o.reads = append(o.reads, read)
		o.mu.Unlock()
	}()
}

// stop removes o's hooks, waits for every read they started, and answers every read, in the order
// each answered.
func (o *fillCPUObserver) stop() []cpuStatRead {
	o.once.Do(func() {
		o.mu.Lock()
		o.stopped = true
		o.mu.Unlock()
		for _, stop := range o.stops {
			stop()
		}
		o.pending.Wait()
	})
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]cpuStatRead(nil), o.reads...)
}

// recordFillTimings stops o and records, for each slot r started a broker in, one informational
// evidence row, judged-fill-timing-<slot>: the fillTimings of every fill on that slot's relay that
// began at or after after, and how many cpu.stat reads o made of that broker and how many of them
// failed. It judges nothing.
func (r *exportRig) recordFillTimings(o *fillCPUObserver, after time.Time) {
	reads := o.stop()
	_, samples := r.monitor.Since(after)
	for slot, relay := range r.relays {
		if !r.started[slot] {
			continue
		}
		var mine []cpuStatRead
		failed := 0
		for _, read := range reads {
			if read.Slot != slot {
				continue
			}
			mine = append(mine, read)
			if read.Error != "" {
				failed++
			}
		}
		r.x.e.record("", "judged-fill-timing-"+strconv.Itoa(slot), auditPass, "information: where each per-row fill's time went (its FETCHes and their bytes, backend against broker time, the broker cgroup's cpu.stat at its BEGIN and its end, its backend's wait events), a measurement that judges nothing", map[string]any{
			"fills": fillTimings(relay.Transactions(), mine, samples, after), "reads": len(mine), "reads_failed": failed,
		})
	}
}

// exportFillCapBytes is the most bytes one fill of an oversized row stages: the stage's
// auditexport.FillFragments fragments of 4 MiB.
const exportFillCapBytes = auditexport.FillFragments * audit.ProjectionFragmentBytes

// exportFill is one "audit projection fill" line a broker logged for a per-row projection, beside
// the relay transaction that carried it. Read and Fill are the fill's read instance and number.
// Start is the row offset it began at: the bytes its read's earlier successful fills returned.
// Bytes, Fragments and Ended are the line's bytes, fragments (the 4-MiB fragments its bytes fall
// in) and ended (row, buffer or time; empty on a failed fill). Seconds is its source transaction's
// span from BEGIN to the Ready after its COMMIT or ROLLBACK, as the premise measures it
// (premiseLongest); Joined is whether the relay carried a fill transaction whose DECLARE names the
// same read and fill (exportJoinFills). Seconds is zero without one, or while its end is unseen.
// Complete is whether the line carried each field its outcome needs: every line its audit id,
// read, fill and success; a successful line also its bytes, fragments and one of the three ends.
type exportFill struct {
	Read      uint64  `json:"read"`
	Fill      int     `json:"fill"`
	Success   bool    `json:"success"`
	Start     int64   `json:"start"`
	Bytes     int64   `json:"bytes"`
	Fragments int64   `json:"fragments"`
	Ended     string  `json:"ended"`
	Seconds   float64 `json:"seconds"`
	Joined    bool    `json:"joined"`
	Complete  bool    `json:"complete"`
}

// exportLogFills is every "audit projection fill" line of log, by audit id, each row's in log
// order, with each read's Start counted from the row's first byte.
func exportLogFills(log string) map[int64][]exportFill {
	fills := map[int64][]exportFill{}
	next := map[[2]int64]int64{}
	for _, line := range recordsWith(log, "audit projection fill", nil) {
		id, idOK := resourceLogInt(line, "audit_id")
		read, readOK := resourceLogInt(line, "read")
		fill, fillOK := resourceLogInt(line, "fill")
		bytes, bytesOK := resourceLogInt(line, "bytes")
		fragments, fragmentsOK := resourceLogInt(line, "fragments")
		ended, endedOK := line["ended"].(string)
		success, successOK := line["success"].(bool)
		complete := idOK && id > 0 && readOK && read > 0 && fillOK && fill > 0 && successOK &&
			(!success || bytesOK && fragmentsOK && endedOK && (ended == "row" || ended == "buffer" || ended == "time"))
		at := [2]int64{id, read}
		fills[id] = append(fills[id], exportFill{Read: uint64(read), Fill: int(fill), Success: success, Start: next[at], Bytes: bytes, Fragments: fragments, Ended: ended, Complete: complete})
		if success {
			next[at] += bytes
		}
	}
	return fills
}

// exportJoinFills sets Seconds and Joined of each of fills, the lines of one broker process, from
// txs, its relay's transactions, those that began at or after since, when that process started.
// The sizing diagnosis paired a row's fill transactions and fill lines in order; the read and fill
// label of each transaction's DECLARE (resourceProjectionLabel) joins the same pairs exactly.
func exportJoinFills(fills []exportFill, txs []pgrelay.Transaction, since time.Time) {
	carried := map[resourceFillKey]pgrelay.Transaction{}
	for _, tx := range txs {
		if tx.Begin.Before(since) {
			continue
		}
		for _, s := range tx.Statements {
			if strings.HasPrefix(sourceSQL(s.SQL), "declare "+auditFillCursor+" ") {
				if key, ok := resourceProjectionLabel(s.SQL); ok {
					carried[key] = tx
				}
				break
			}
		}
	}
	for i, f := range fills {
		tx, ok := carried[resourceFillKey{Read: f.Read, Fill: f.Fill}]
		fills[i].Joined = ok
		if ok && !tx.End.IsZero() {
			fills[i].Seconds = tx.End.Sub(tx.Begin).Seconds()
		}
	}
}

// exportFillCap reports whether f stays within the fill cap: at most auditexport.FillFragments
// fragments, its bytes at most exportFillCapBytes.
func exportFillCap(f exportFill) bool {
	return f.Bytes <= exportFillCapBytes && f.Fragments <= auditexport.FillFragments
}

// exportRowFills is the fills one slot's broker logged for one row (exportFill).
type exportRowFills struct {
	Slot    int          `json:"slot"`
	AuditID int64        `json:"audit_id"`
	Fills   []exportFill `json:"fills"`
}

// judgeFillCap records, in name, every per-row fill each running broker of r logged, row by row,
// with its source transaction's span (exportJoinFills): one informational evidence row,
// <name>-fills, which judges nothing. It then judges fill-cap: every successful fill of every row
// stays within the cap (exportFillCap), so each later fill of an oversized row stages at most
// auditexport.FillFragments fragments. oversized are the rows the case made above the inline
// bound: one that no broker logged a successful later fill of, fill 2 or after, is a missing
// observation, UNKNOWN, unless a fill over the cap already fails the property. complete-content's
// independent reconstruction stays the equality proof whatever the counts are.
func (r *exportRig) judgeFillCap(name string, oversized ...int64) {
	var rows, over, incomplete []exportRowFills
	later := map[int64]bool{}
	for slot, b := range r.brokers {
		if !r.started[slot] || b == nil {
			continue
		}
		byRow := exportLogFills(b.p.Log())
		txs := r.relays[slot].Transactions()
		for _, id := range slices.Sorted(maps.Keys(byRow)) {
			fills := byRow[id]
			exportJoinFills(fills, txs, r.startedAt[slot])
			rows = append(rows, exportRowFills{Slot: slot, AuditID: id, Fills: fills})
			var beyond, unreadable []exportFill
			for _, f := range fills {
				later[id] = later[id] || f.Success && f.Complete && f.Fill >= 2
				if f.Success && !exportFillCap(f) {
					beyond = append(beyond, f)
				}
				if !f.Complete || !f.Joined || f.Seconds <= 0 {
					unreadable = append(unreadable, f)
				}
			}
			if len(beyond) > 0 {
				over = append(over, exportRowFills{Slot: slot, AuditID: id, Fills: beyond})
			}
			if len(unreadable) > 0 {
				incomplete = append(incomplete, exportRowFills{Slot: slot, AuditID: id, Fills: unreadable})
			}
		}
	}
	r.x.e.record("", name+"-fills", auditPass, "information: each per-row fill of each row, its source transaction's seconds from BEGIN to the end of its COMMIT, its fragments and why it ended, joined to its fill line by read and fill, a record that judges nothing", map[string]any{"rows": rows})
	unobserved := []int64{}
	for _, id := range oversized {
		if !later[id] {
			unobserved = append(unobserved, id)
		}
	}
	const expected = "every per-row fill of every oversized row stages at most auditexport.FillFragments 4-MiB fragments: its fragments at most FillFragments and its bytes at most FillFragments x 4 MiB"
	observed := map[string]any{"cap_fragments": auditexport.FillFragments, "cap_bytes": exportFillCapBytes, "oversized": oversized, "without_later_fill": unobserved, "incomplete_lines": incomplete, "over_cap": over, "rows": rows}
	if len(over) == 0 && (len(unobserved) > 0 || len(incomplete) > 0) {
		r.x.unknownWith("fill-cap", name, expected, "a fill line or its transaction duration was missing, or no broker logged a later fill of an oversized row", observed)
		return
	}
	r.x.judge("fill-cap", name, len(over) == 0, expected, observed)
}

// exportOrdinaryCommit is one ordinary row committed through conn in a transaction of its own
// (exportCommitOrdinary): the row's cursor, read in that transaction by its own transaction ID,
// and when its COMMIT was sent. Unproved names the stage of the write, COMMIT or read-back that
// was not proved, "" when each was; nothing is timed from an unproved commit.
type exportOrdinaryCommit struct {
	Cursor   audit.Cursor
	Sent     time.Time
	Unproved string
}

// exportCommitOrdinary commits one ordinary audit row through conn, in one transaction that
// inserts it as the rig's ordinary rows are (exportRig.append) and reads it back by its own
// transaction ID. Sent is when that transaction's COMMIT was sent, no later than the commit itself,
// answered only after the server acknowledged the COMMIT and pg_xact_status reads the transaction
// ID committed, as the judged row's delivery is timed (exportJudgedFixture.commit). It runs on
// conn alone, so a goroutine other than the test's may call it while the test reads through
// r.db; it fails nothing.
func exportCommitOrdinary(ctx context.Context, conn *pgx.Conn, label string) exportOrdinaryCommit {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return exportOrdinaryCommit{Unproved: "begin"}
	}
	// A no-op once the COMMIT below is acknowledged.
	defer func() { _ = tx.Rollback(context.Background()) }()
	var g, xid string
	var id int64
	if err := tx.QueryRow(ctx, `insert into audit(kind,actor,detail,facts)
		select 'request.created','audit-runtime',jsonb_build_object('note',$1::text),'{}'::jsonb
		returning source_generation::text,xact_id::text,id`, label).Scan(&g, &xid, &id); err != nil {
		return exportOrdinaryCommit{Unproved: "insert"}
	}
	var own bool
	if err := tx.QueryRow(ctx, "select xact_id = pg_current_xact_id() from audit where id = $1", id).Scan(&own); err != nil || !own {
		return exportOrdinaryCommit{Unproved: "own-row"}
	}
	generation, gerr := audit.ParseSourceGeneration(g)
	transaction, xerr := strconv.ParseUint(xid, 10, 64)
	if gerr != nil || xerr != nil {
		return exportOrdinaryCommit{Unproved: "identity"}
	}
	sent := time.Now()
	if err := tx.Commit(ctx); err != nil {
		return exportOrdinaryCommit{Unproved: "commit"}
	}
	var status *string
	if err := conn.QueryRow(ctx, "select pg_xact_status($1::xid8)", xid).Scan(&status); err != nil || status == nil || *status != "committed" {
		return exportOrdinaryCommit{Unproved: "xact-status"}
	}
	return exportOrdinaryCommit{Cursor: audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: transaction, AuditID: id}, Sent: sent}
}

// assertPremise judges, on the relay of each slot this rig started a broker in, every source
// transaction that began at or after after and before the call, held leaving out the ones a case
// holds on purpose, under the one live-client premise (checkSourcePremise). The read time is taken
// as it is called. Before it judges, it waits, at most premiseSettle, until every transaction of
// that span on those relays has ended or is no longer running under unconfirmedEndRule
// (premiseSettled), and only then stops the 100-ms backend sampler, so a transaction that began
// just before the read is judged at its end, with backend_xid samples to that end. An end the
// relay never saw answered by ReadyForQuery is judged only by an observed end witness
// (unconfirmedEndRule), as the reader-resources premise judges it, in a final check: the closing
// statement's CommandComplete COMMIT or ROLLBACK, the end at its End; else the connection, while
// the relay carries it; else the first 100-ms probe sent after the BEGIN's reply that found the
// backend gone or out of a transaction, the end at or before its Done, or that, sent more than ten
// seconds after BEGIN, found it still in one. A witnessed end within ten seconds of BEGIN is
// recorded with its witness; one past them stays a violation; one no witness decided, or whose
// witness straddles the bound, is an unobserved end, UNKNOWN without a violation. kinds are the
// source kinds the case must have observed on each such relay: a relay that carried none of one
// of them fails both properties, its observation incomplete.
func (r *exportRig) assertPremise(name string, after time.Time, held func(pgrelay.Transaction) bool, kinds ...string) {
	read := time.Now()
	auditWait(premiseSettle, func() bool {
		// Probes before samples: each probe this reads has all its samples in the later read.
		probes, samples, now := r.monitor.Probes(), r.monitor.Samples(), time.Now()
		for slot, relay := range r.relays {
			if r.started[slot] && !premiseSettled(premiseSpan(relay.Transactions(), after, read, held), relay.Connections(), samples, probes, now) {
				return false
			}
		}
		return true
	})
	r.monitor.Stop()
	if err := r.monitor.Err(); err != nil {
		r.x.unknown("source-xact-no-xid", name, "the actual 100-ms backend sampler failed")
		return
	}
	if len(r.monitor.Samples()) == 0 {
		r.x.unknown("source-xact-no-xid", name, "the runtime produced no supported backend_xid samples")
		return
	}
	samples, probes, at := r.monitor.Samples(), r.monitor.Probes(), time.Now()
	const expectedWithin = "every live-client fill, run, discovery and sampler ends within ten seconds"
	for slot, relay := range r.relays {
		if !r.started[slot] {
			continue
		}
		span := premiseSpan(relay.Transactions(), after, read, held)
		checked, violations := checkSourcePremise(span, samples, nil)
		closed := premiseCloses(relay.Connections())
		// The last check that can observe these transactions: one still running is unproven.
		var judged, ended, unobserved []premiseViolation
		for _, v := range violations {
			if v.Rule == "open" {
				v = judgeUnconfirmedEnd(v, span, closed, probes, samples, at, true)
				switch v.Witness.Rule {
				case "":
					ended = append(ended, v)
					continue
				case "unobserved":
					unobserved = append(unobserved, v)
					continue
				}
			}
			judged = append(judged, v)
		}
		duration, xid := premiseRules(judged)
		observed := map[string]any{"broker": slot, "checked": checked, "longest_confirmed_seconds": premiseLongest(span), "violations": judged, "witnessed_ends": ended, "unobserved_ends": unobserved, "kinds_required": kinds, "read_seconds_after_start": read.Sub(after).Seconds()}
		present := premisePresent(checked, kinds)
		verdict, _ := resourcePremiseVerdicts(len(duration), len(unobserved), len(xid), len(samples), r.monitor.Err())
		if present && verdict == auditUnknown {
			r.x.unknownWith("source-xact-within-premise", name, expectedWithin, "the 100-ms backend sampler failed, or no probe showed how a transaction without a confirmed end ended", observed)
		} else {
			r.x.judge("source-xact-within-premise", name, present && verdict == auditPass, expectedWithin, observed)
		}
		r.x.judge("source-xact-no-xid", name, present && len(xid) == 0, "each source transaction is READ ONLY, has its kind's closed statement list and no backend_xid", observed)
	}
}

// premiseRules splits premise violations by the property each fails: an open or overlong
// transaction source-xact-within-premise, a write mode, a statement outside its kind's list or a
// transaction ID source-xact-no-xid.
func premiseRules(violations []premiseViolation) (duration, xid []premiseViolation) {
	for _, v := range violations {
		if v.Rule == "xid" || v.Rule == "read-only" || v.Rule == "statement-list" {
			xid = append(xid, v)
		}
		if v.Rule == "duration" || v.Rule == "open" {
			duration = append(duration, v)
		}
	}
	return duration, xid
}

// premisePresent reports whether checked counts at least one transaction of each of kinds.
func premisePresent(checked map[string]int, kinds []string) bool {
	for _, kind := range kinds {
		if checked[kind] == 0 {
			return false
		}
	}
	return len(kinds) > 0
}

func exportDigest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func exportFresh() string             { return uuid.NewString() }
func exportSQLIsCAS(sql string) bool {
	return strings.HasPrefix(sourceSQL(sql), "update audit_export_cursor")
}

type exportBurstResult struct {
	active, release bool
	answers         []pageAnswer
	// err is why an observation is missing; the test goroutine that receives the result fails on it.
	err error
	// window is when the burst began (auditBurst.Started), the start of the window its monitor
	// observation is judged from; ready when every broker was ready (awaitActive), zero when they
	// never all were; watched when the wait for the monitor ended; released when the held work was
	// let go.
	window, ready, watched, released time.Time
	// monitorFailed is whether the 100-ms monitor had failed by the end of the wait for it.
	monitorFailed bool
	// activity is what the monitor had shown of each broker of the burst, in its relays' order, when
	// the wait for it ended (exportActive).
	activity []exportActivity
}

// seenIn reports whether the monitor showed, in one probe of the burst's window before the held
// work was let go, want work backends of broker slot active at once.
func (b exportBurstResult) seenIn(slot, want int) bool {
	return slot < len(b.activity) && b.activity[slot].Seen && b.activity[slot].Want >= want
}

// seenEvery reports whether the monitor showed ActiveWanted work backends of every broker active
// at once; ActiveWanted is min(bound+1, 4). An empty observation shows no broker.
func (b exportBurstResult) seenEvery() bool {
	for _, activity := range b.activity {
		if !activity.Seen {
			return false
		}
	}
	return len(b.activity) > 0
}

// judgedIn is whether the monitor showed want work backends of broker slot active at once, and the
// observation its judgment records.
func (b exportBurstResult) judgedIn(slot, want int) (bool, map[string]any) {
	seen := b.seenIn(slot, want)
	observed := b.observed(slot)
	observed["broker"], observed["active_wanted"], observed["active_seen"] = slot, want, seen
	return seen, observed
}

// observed is what a judgment of the burst's monitor observation of broker slot records: the
// window's start, whether and when every broker was ready, when the wait for the monitor ended
// and whether it then showed ActiveWanted work backends of every broker active at once
// (ActiveWanted is min(bound+1, 4)), whether the monitor had failed, when the held work was let go,
// and the broker's probe (exportActivity), with no query's text.
func (b exportBurstResult) observed(slot int) map[string]any {
	observed := map[string]any{"window_start": b.window, "ready": b.active, "ready_at": b.ready, "monitor_wait_ended": b.watched, "monitor_saw_every_broker": b.seenEvery(), "monitor_failed": b.monitorFailed, "released_at": b.released}
	if slot < len(b.activity) {
		observed["probe"] = b.activity[slot]
	}
	return observed
}

// observeBurst observes the burst on a goroutine of its own, so nothing it calls fails r.t: each
// missing observation is carried in err, for the receiving test goroutine to fail on. Once every
// broker is ready (awaitActive), it waits until the 100-ms monitor, which reads apart from that
// readiness sample, has shown ActiveWanted work backends of every broker of the burst active at
// once in one probe sent since the burst began (exportActive). It then releases the held work
// through a CLI release and Release. It also releases the work when the shared readiness and
// monitor deadline ends (observeDeadline), the monitor fails or the burst stops. A broker the
// monitor never showed so is a failed observation of it, carried in activity, which its judgments
// fail on with that evidence, never a pass; the held work is still let go and every read still
// answers.
func (r *exportRig) observeBurst(burst *auditBurst) <-chan exportBurstResult {
	session := r.cliSession()
	done := make(chan exportBurstResult, 1)
	go func() {
		result := exportBurstResult{window: burst.Started, activity: make([]exportActivity, len(burst.relays))}
		defer func() { burst.Release(); done <- result; close(done) }()
		deadline := burst.observeDeadline()
		var activeErr, releaseErr, answerErr error
		result.active, activeErr = burst.awaitActive(deadline)
		if result.active {
			result.ready = time.Now()
		}
		watch := func() bool {
			probes, samples := r.monitor.Since(burst.Started)
			for slot, relay := range burst.relays {
				result.activity[slot] = exportActive(relay.Connections(), probes, samples, burst.Started, burst.ActiveWanted)
			}
			return result.seenEvery() || r.monitor.Err() != nil || burst.ctx.Err() != nil
		}
		if result.active {
			testwait.Holds(time.Until(deadline), 100*time.Millisecond, watch)
		} else {
			watch()
		}
		result.watched, result.monitorFailed = time.Now(), r.monitor.Err() != nil
		result.release, releaseErr = r.releaseIn(session)
		burst.Release()
		result.released = time.Now()
		result.answers, answerErr = burst.answersReceived()
		result.err = errors.Join(activeErr, releaseErr, answerErr)
	}()
	return done
}

// burstAnswered reports whether answers are the burst's every read, burstPages to each of brokers
// brokers, each answered 200 or, past the bound, refused with its broker's account-bucket refusal
// (refs), the one refusal page-bound-refusal accepts.
func burstAnswered(answers []pageAnswer, brokers int, refs map[int]pageRefusal) bool {
	ok := len(answers) == brokers*burstPages
	for _, a := range answers {
		ref, known := refs[a.Slot]
		ok = ok && (a.Status == http.StatusOK || known && a.Status == http.StatusTooManyRequests && a.refusal() == ref)
	}
	return ok
}

// burstStatuses is the status of each of answers, all evidence keeps of them beside the refusals.
func burstStatuses(answers []pageAnswer) []int {
	statuses := make([]int, 0, len(answers))
	for _, a := range answers {
		statuses = append(statuses, a.Status)
	}
	return statuses
}

// awaitBurst receives observeBurst's result on the test goroutine and fails t on what it lacked.
func awaitBurst(t *testing.T, why string, done <-chan exportBurstResult) exportBurstResult {
	t.Helper()
	result := testwait.Receive(t, why, done)
	if result.err != nil {
		t.Fatal(result.err)
	}
	return result
}
