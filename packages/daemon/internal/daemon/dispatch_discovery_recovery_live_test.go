//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const discoveryBurstEnv = "LEGION_E2E_DISCOVERY_BURST"
const discoveryBurstSize = 20

type discoveryLive struct {
	t                  *testing.T
	project            *personHandoverRig
	quietIssue         string
	proxy              *discoveryProxy
	bus                discoveryBus
	pool               *pgxpool.Pool
	oldAPI             *scratchDispatch
	readAPI, candidate *scratchDispatch
	ca, brokerURL      string
	identity           func() string
	stopDaemon         func()
}

func (p discoveryLive) moveAcrossGap(first scratchIssue) {
	t := p.t
	t.Helper()
	p.project.baseURL = p.readAPI.base
	var burst []scratchIssue
	if os.Getenv(discoveryBurstEnv) == "1" {
		for i := range discoveryBurstSize {
			burst = append(burst, p.file(fmt.Sprintf("Admitted during the held upload %02d", i+1)))
		}
	}
	fresh := p.file("The issue admitted after the daemon moves")
	oldAddress := p.project.d.base
	p.stopDaemon()
	baseline := p.bus.last()
	p.bus.waitAck(baseline.position)
	if !p.candidate.stop() {
		t.Fatal("candidate Dispatch did not release the intake before the gap")
	}
	p.proxy.route(p.readAPI.base, "", p.readAPI.base)
	p.project.setStatus(first.Key, "backlog")
	p.project.setStatus(fresh.Key, "todo")

	checkIns := holdDiscoveryRequest(t, &p.proxy.checkInGate)
	d, stop := startDiscoveryDaemon(t, p.project.cfg, p.proxy.origin, p.ca, p.brokerURL, p.identity())
	p.project.d = d
	if d.base == oldAddress {
		t.Fatalf("daemon restarted at the same endpoint %s", oldAddress)
	}
	freshState := discoveryAdmission(t, d, fresh.Key)
	gap := p.bus.waitFor(baseline.position, "the restarted daemon's boot publication", func(m discoveryMessage) bool {
		return m.Run != baseline.Run && slices.ContainsFunc(m.Events, func(raw json.RawMessage) bool {
			var event stateevent.Event
			return json.Unmarshal(raw, &event) == nil && event.Kind == "boot"
		})
	})
	if gap.StateID != baseline.StateID || gap.FirstSeq <= baseline.Seq {
		t.Fatalf("restart publication %+v does not follow the previous store %s at daemon sequence %d", gap.Message, baseline.StateID, baseline.Seq)
	}
	retained := p.bus.waitFor(gap.position, "a retained admission after the removed publication", func(m discoveryMessage) bool {
		return m.Run == gap.Run && m.FirstSeq > gap.Seq && m.moves(fresh.Key, stateevent.FieldPhase, `"admitted"`)
	})
	if info, err := p.bus.js.ConsumerInfo(testnatsstream.NotificationsStream, discoveryDurable); err != nil || info.Delivered.Stream >= gap.position {
		t.Fatalf("the intake already delivered the gap publication or its durable could not be read: %+v, %v", info, err)
	}
	if err := p.bus.js.DeleteMsg(testnatsstream.NotificationsStream, gap.position); err != nil {
		t.Fatalf("remove the daemon's boot publication at stream sequence %d: %v", gap.position, err)
	}
	if _, err := p.bus.js.GetMsg(testnatsstream.NotificationsStream, gap.position); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read the removed stream sequence %d: %v, want message not found", gap.position, err)
	}
	t.Logf("daemon moved from %s to %s with state ID %s and new run %s; removed boot stream sequence %d (state %d–%d) before delivering the fresh issue at stream sequence %d (state %d–%d)",
		oldAddress, d.base, gap.StateID, gap.Run, gap.position, gap.FirstSeq, gap.Seq, retained.position, retained.FirstSeq, retained.Seq)

	gate := holdDiscoveryRequest(t, &p.proxy.uploadGate)
	p.candidate.start()
	testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "intake to owe a gap read before forwarding the moved daemon's check-in", func() bool {
		var gapOwed bool
		err := p.pool.QueryRow(t.Context(), `select 'gap' = any(read_reasons)
			from legion_event_cursors where project = $1`, discoveryProject).Scan(&gapOwed)
		return err == nil && gapOwed
	})
	checkIns.letThrough()
	grant := p.proxy.awaitGrant(t)
	held := testwait.ReceiveWithin(t, time.Minute, "the moved daemon's granted snapshot upload", "the transfer must start within the upload window", gate.arrived)
	if held.id != grant.id || !held.proved || held.snapshot == nil {
		t.Fatalf("held upload %s, TLS with DPoP %t, has snapshot %t; want grant %s and an authenticated snapshot",
			held.id, held.proved, held.snapshot != nil, grant.id)
	}
	if held.snapshot.Daemon.StateRun != gap.Run || held.snapshot.Issues[fresh.Key].Phase != "admitted" {
		t.Fatalf("snapshot after the gap has daemon %+v, issue %+v; want run %s with %s admitted", held.snapshot.Daemon, held.snapshot.Issues[fresh.Key], gap.Run, fresh.Key)
	}
	if got := discoveryHistory(t, p.pool, fresh.Key, "phase", retained.at); len(got) != 0 {
		t.Fatalf("history already contains %s while the gap snapshot upload is held: %v", fresh.Key, got)
	}

	var burstMoves []discoveryMessage
	if len(burst) != 0 {
		burstMoves = p.fillWaitingCap(burst, held.snapshot.Daemon, grant.uploadBy)
	}
	gate.letThrough()
	receipt := p.proxy.awaitExchange(t, discoveryReadPrefix+grant.id, "candidate API", http.StatusNoContent)
	requireDiscoveryState(t, p.readAPI.base, fresh.Key, freshState.Slot.Index)
	requireDiscoveryUnset(t, p.readAPI.base, p.pool)
	verifyDiscoveryReceipt(t, p.candidate, p.pool, retained, false, receipt, "gap")
	requireRetainedDiscoveryPhase(t, p.pool, fresh.Key, retained)
	if len(burstMoves) != 0 {
		p.bus.waitAck(burstMoves[len(burstMoves)-1].position)
		p.requireBurstHistory(burst, burstMoves)
	}
	stop()
	p.checkOriginControls(fresh.Key)
}

func (p discoveryLive) checkOriginControls(active string) {
	t := p.t
	t.Helper()
	issue := p.file("Workflow remains on HTTP without a check-in origin")
	calls := p.proxy.stateCalls.Load()
	d, stop := startDiscoveryDaemon(t, p.project.cfg, "", p.ca, p.brokerURL, p.identity())
	p.project.setStatus(active, "backlog")
	p.project.setStatus(issue.Key, "todo")
	discoveryAdmission(t, d, issue.Key)
	stop()
	if got := p.proxy.stateCalls.Load() - calls; got != 0 {
		t.Fatalf("daemon without an HTTPS override made %d check-in or upload requests", got)
	}
	t.Logf("daemon without an HTTPS override admitted %s over the HTTP workflow origin and made no discovery requests", issue.Key)

	const requestID = "9b54ecbd-6f98-423d-84d4-a7505aa8d25b"
	ca, cert := upgradeCertificates(t, net.IPv4(127, 0, 0, 1))
	var alternateCalls, checkIns, uploads atomic.Int64
	alternate := startDiscoveryHTTPS(t, cert, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		alternateCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	foreign := alternate.URL + "/foreign"
	probe, err := http.NewRequest(http.MethodPut, foreign, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := alternate.Client().Do(probe)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || alternateCalls.Load() != 1 {
		t.Fatalf("alternate TLS listener control returned HTTP %d and counted %d requests; want 204 and one request", res.StatusCode, alternateCalls.Load())
	}
	canonical := startDiscoveryHTTPS(t, cert, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || !strings.HasPrefix(r.Header.Get("Authorization"), "DPoP ") || r.Header.Get("DPoP") == "" {
			t.Errorf("request at origin control lacked TLS and a broker proof: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET " + discoveryLegionPath + "/fence":
			_ = json.NewEncoder(w).Encode(map[string]any{"project": discoveryProject, "epoch": 0})
		case "PUT " + discoveryCheckInPath:
			switch checkIns.Add(1) {
			case 1:
				http.Redirect(w, r, foreign, http.StatusTemporaryRedirect)
			case 2:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"requestId": requestID, "uploadBy": time.Now().Add(time.Minute), "uploadUrl": foreign,
				})
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		case "PUT " + discoveryReadPrefix + requestID:
			uploads.Add(1)
			http.Redirect(w, r, foreign, http.StatusTemporaryRedirect)
		default:
			t.Errorf("unexpected request at origin control: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	d, stop = startDiscoveryDaemon(t, p.project.cfg, canonical.URL, writeSecret(t, "origin-control-ca.pem", string(ca)), p.brokerURL, p.identity())
	testwait.WithinPolling(t, 75*time.Second, 100*time.Millisecond, "the daemon to finish the redirected check-in and upload", func() bool {
		log := d.logs.String()
		return checkIns.Load() >= 2 && uploads.Load() > 0 &&
			strings.Contains(log, "Dispatch daemon check-in failed") && strings.Contains(log, "Dispatch state read upload failed")
	})
	stop()
	if uploads.Load() != 1 || alternateCalls.Load() != 1 {
		t.Fatalf("redirect and foreign grant controls saw %d uploads at the configured origin and %d calls to the alternate origin after the positive control; want one configured upload and only the probe at the alternate origin",
			uploads.Load(), alternateCalls.Load())
	}
	t.Log("daemon refused the check-in and upload redirects and used the configured HTTPS origin for a grant carrying an alternate upload URL")
}

func (p discoveryLive) file(title string) scratchIssue {
	p.t.Helper()
	return p.project.create(asSession, title, map[string]any{"force": true, "labels": []string{"legion"}})
}

func (p discoveryLive) fillWaitingCap(issues []scratchIssue, snapshot api.DaemonInfo, uploadBy time.Time) []discoveryMessage {
	t := p.t
	t.Helper()
	if snapshot.StateSeq == nil {
		t.Fatalf("held snapshot has no daemon sequence: %+v", snapshot)
	}
	const uploadBudget = 45 * time.Second
	deadline := time.Now().Add(uploadBudget)
	if latest := uploadBy.Add(-5 * time.Second); latest.Before(deadline) {
		deadline = latest
	}
	remaining := func() time.Duration {
		t.Helper()
		left := time.Until(deadline)
		if left <= 0 {
			t.Fatalf("the live burst exceeded its %s budget inside the accepted upload window", uploadBudget)
		}
		return left
	}
	var moves []discoveryMessage
	last := p.bus.last()
	for _, issue := range issues {
		p.project.setStatus(issue.Key, "todo")
		last = p.bus.waitFor(last.position, issue.Key+" to publish its own admitted move", func(m discoveryMessage) bool {
			return m.Run == snapshot.StateRun && m.FirstSeq > *snapshot.StateSeq && m.moves(issue.Key, stateevent.FieldPhase, `"admitted"`)
		}, remaining())
		moves = append(moves, last)
	}
	var proof string
	defer func() {
		t.Logf("held snapshot at daemon sequence %d while %d distinct admitted moves were published: %s", *snapshot.StateSeq, len(moves), proof)
	}()
	testwait.WithinPolling(t, remaining(), 50*time.Millisecond, "the state durable to deliver the burst and acknowledge an admitted move beyond the waiting cap", func() bool {
		info, err := p.bus.js.ConsumerInfo(testnatsstream.NotificationsStream, discoveryDurable)
		if err != nil {
			proof = err.Error()
			return false
		}
		log := p.candidate.output.String()
		overflow, acknowledged := discoveryBurstAcks(log, snapshot.StateRun, *snapshot.StateSeq, moves)
		proof = fmt.Sprintf("delivered through stream sequence %d of %d, cap reached at daemon sequence %d, acknowledged burst moves beyond the cap at stream positions %v",
			info.Delivered.Stream, last.position, overflow, acknowledged)
		return info.Delivered.Stream >= last.position && len(acknowledged) > 0
	})
	return moves
}

func discoveryBurstAcks(log, run string, captured int64, moves []discoveryMessage) (int64, []uint64) {
	const capLine = "legion intake: a state message is dropped while its project's runner has the most messages waiting and a whole read is owed"
	var overflow int64
	for _, entry := range dispatchlog.ServerLinesEitherForm(log) {
		project, _ := entry.Field("project")
		loggedRun, _ := entry.Field("run")
		seq, _ := entry.Field("seq")
		if entry.Message == capLine && project == discoveryProject && loggedRun == run {
			if position, err := strconv.ParseInt(seq, 10, 64); err == nil && position > captured {
				overflow = position
				break
			}
		}
	}
	if overflow == 0 {
		return 0, nil
	}
	// The intake logs the cap once per project per hour. A separate durable receipt
	// identifies which admitted messages it acknowledged while the upload was held.
	acknowledgements := make(map[uint64]bool, len(moves))
	for line := range strings.SplitSeq(log, "\n") {
		if !strings.Contains(line, `"envoy.durable_ack"`) {
			continue
		}
		var receipt struct {
			Event     string `json:"event"`
			Durable   string `json:"durable"`
			Outcome   string `json:"outcome"`
			StreamSeq uint64 `json:"stream_seq"`
		}
		if json.Unmarshal([]byte(line), &receipt) == nil && receipt.Event == "envoy.durable_ack" &&
			receipt.Durable == discoveryDurable && receipt.Outcome == "ack" {
			acknowledgements[receipt.StreamSeq] = true
		}
	}
	var positions []uint64
	for _, move := range moves {
		if move.Seq >= overflow && acknowledgements[move.position] {
			positions = append(positions, move.position)
		}
	}
	return overflow, positions
}

func TestDiscoveryBurstAcks(t *testing.T) {
	const cap = `{"severity":"INFO","message":"legion intake: a state message is dropped while its project's runner has the most messages waiting and a whole read is owed","project":"EXAMPLE","run":"moved","seq":51}` + "\n"
	const earlier = `{"event":"envoy.durable_ack","durable":"legion-state-events","outcome":"ack","stream_seq":99}` + "\n"
	const admitted = `{"event":"envoy.durable_ack","durable":"legion-state-events","outcome":"ack","stream_seq":103}` + "\n"
	const refused = `{"event":"envoy.durable_ack","durable":"legion-state-events","outcome":"nak","stream_seq":103}` + "\n"
	const otherDurable = `{"event":"envoy.durable_ack","durable":"listener-dispatch-discovery","outcome":"ack","stream_seq":103}` + "\n"
	moves := []discoveryMessage{
		{Message: stateevent.Message{Seq: 49}, position: 99},
		{Message: stateevent.Message{Seq: 52}, position: 103},
	}
	for _, row := range []struct {
		name, run, log string
		want           []uint64
	}{
		{name: "a non-admission publication reports the cap", run: "moved", log: cap + earlier + admitted, want: []uint64{103}},
		{name: "the cap belongs to a prior run", run: "other", log: cap + admitted},
		{name: "only an earlier move was acknowledged", run: "moved", log: cap + earlier},
		{name: "no successful acknowledgement by state intake", run: "moved", log: cap + refused + otherDurable},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, positions := discoveryBurstAcks(row.log, row.run, 45, moves)
			if !slices.Equal(positions, row.want) {
				t.Fatalf("acknowledged burst positions %v, want %v", positions, row.want)
			}
		})
	}
}

func (p discoveryLive) requireBurstHistory(issues []scratchIssue, moves []discoveryMessage) {
	t := p.t
	t.Helper()
	want := make([]discoveryObservation, 0, len(issues))
	for i, issue := range issues {
		at, err := time.Parse(time.RFC3339Nano, moves[i].At)
		if err != nil {
			t.Fatalf("stream sequence %d carries bad commit time %q: %v", moves[i].position, moves[i].At, err)
		}
		want = append(want, discoveryObservation{Issue: issue.Key, Value: json.RawMessage(`"admitted"`), ObservedAt: at})
	}
	testwait.Until(t, "Dispatch to record each retained burst phase at its original time and in stream order", func() ([]discoveryObservation, bool) {
		rows := discoveryHistory(t, p.pool, "", "phase", moves[0].at)
		got := slices.DeleteFunc(rows, func(row discoveryObservation) bool {
			return !slices.ContainsFunc(want, func(expected discoveryObservation) bool { return expected.Issue == row.Issue })
		})
		return got, slices.EqualFunc(got, want, func(got, want discoveryObservation) bool {
			return got.Issue == want.Issue && string(got.Value) == string(want.Value) && got.ObservedAt.Equal(want.ObservedAt)
		})
	})
}

func verifyDiscoveryReceipt(t *testing.T, worker *scratchDispatch, pool *pgxpool.Pool, move discoveryMessage, requireExactSequence bool, receipt discoveryExchange, reason string) {
	t.Helper()
	snapshot := receipt.snapshot
	if snapshot == nil || snapshot.Daemon.Project != discoveryProject || snapshot.Daemon.StateID != move.StateID ||
		snapshot.Daemon.StateRun != move.Run || snapshot.Daemon.StateSeq == nil || *snapshot.Daemon.StateSeq < move.Seq {
		t.Fatalf("accepted snapshot %s does not cover move %s/%s/%d: %+v", receipt.id, move.StateID, move.Run, move.Seq, snapshot)
	}
	testwait.Eventually(t, "the intake to log its successful authenticated "+reason+" read", func() bool {
		for _, entry := range dispatchlog.ServerLinesEitherForm(worker.output.String()) {
			project, _ := entry.Field("project")
			run, _ := entry.Field("stateRun")
			stateID, _ := entry.Field("stateId")
			transport, _ := entry.Field("transport")
			readReason, _ := entry.Field("reason")
			ok, _ := entry.Field("ok")
			request, _ := entry.Field("request")
			if entry.Message == "legion intake: whole read" && project == discoveryProject && run == move.Run &&
				stateID == move.StateID && transport == "dispatch" && request == receipt.id && readReason == reason && ok == "true" {
				return true
			}
		}
		return false
	})
	var position uint64
	var seq int64
	var stateID, run string
	if err := pool.QueryRow(t.Context(), `select state_id, run, last_seq, (replay_position->>'sequence')::bigint
		from legion_event_cursors where project = $1 and discovered_at is not null`, discoveryProject).Scan(&stateID, &run, &seq, &position); err != nil {
		t.Fatalf("read the committed cursor for snapshot %s: %v", receipt.id, err)
	}
	if requireExactSequence && seq != *snapshot.Daemon.StateSeq {
		t.Fatalf("snapshot %s covered daemon sequence %d, but the cursor records %d", receipt.id, *snapshot.Daemon.StateSeq, seq)
	}
	if stateID != move.StateID || run != move.Run || seq < *snapshot.Daemon.StateSeq || position < move.position {
		t.Fatalf("snapshot %s cursor (%s, %s, %d, %d) does not cover authenticated snapshot %s/%s/%d and move at stream sequence %d",
			receipt.id, stateID, run, seq, position, move.StateID, move.Run, *snapshot.Daemon.StateSeq, move.position)
	}
	t.Logf("HTTPS snapshot %s for %s: state ID %s, run %s, daemon sequence %d, committed stream position %d", receipt.id, discoveryProject, stateID, run, *snapshot.Daemon.StateSeq, position)
	var checkedIn, leaseUntil time.Time
	var checkInState, checkInRun string
	var checkInSeq int64
	if err := pool.QueryRow(t.Context(), `select last_check_in_at, lease_until, state_id, state_run, state_seq
		from legion_daemon_check_ins where project = $1`, discoveryProject).Scan(&checkedIn, &leaseUntil, &checkInState, &checkInRun, &checkInSeq); err != nil {
		t.Fatalf("read the check-in behind snapshot %s: %v", receipt.id, err)
	}
	if checkInState != stateID || checkInRun != run || checkInSeq <= 0 || leaseUntil.Sub(checkedIn) != 90*time.Second {
		t.Fatalf("stored check-in for %s = %s/%s/%d, accepted %s, expires %s; want %s/%s and a 90-second lease",
			discoveryProject, checkInState, checkInRun, checkInSeq, checkedIn, leaseUntil, stateID, run)
	}
	t.Logf("Dispatch accepted %s's check-in at %s with state ID %s, run %s, daemon sequence %d and lease until %s",
		discoveryProject, checkedIn.UTC().Format(time.RFC3339Nano), checkInState, checkInRun, checkInSeq, leaseUntil.UTC().Format(time.RFC3339Nano))
}
