//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

var firstDeployHealth = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

type firstDeployRow struct {
	t        *testing.T
	binary   string
	r        *rig
	dispatch *startDispatch
	proxy    *testnats.Proxy
	program  *cmdtest.Process
	health   string
	client   *contextClient
	remover  *natsgo.Conn
}

func newFirstDeployRow(t *testing.T, state catchuptest.DispatchState, fanoutBucket bool, flags ...string) *firstDeployRow {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-catchup", Dir: "../../cmd/catchup", Flags: flags})
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		Image: testnats.HubImage, ResponseThreshold: responseThreshold,
		SessionIDs: []string{rigSession}, DispatchIdentities: []string{dispatchIdentity},
	})
	for _, store := range catchuptest.Stores() {
		catchuptest.Create(t, cluster, store)
	}
	if fanoutBucket {
		catchuptest.Create(t, cluster, testnats.CatchupFanoutStore())
	}
	operator := cluster.Connect(t, 0, cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the program row's JetStream: %v", err)
	}
	r := &rig{t: t, cluster: cluster, operator: operator, js: js, writer: catchuptest.NewWriter(t, cluster)}
	target := 0
	if fanoutBucket {
		info := r.streamInfo("KV_" + fanoutready.Bucket)
		if info.Cluster == nil || info.Cluster.Leader == "" {
			t.Fatalf("fan-out's readiness stream has no leader: %+v", info)
		}
		for i := range cluster.URLs() {
			if cluster.Name(i) == info.Cluster.Leader {
				target = i
			}
		}
		if cluster.Name(target) != info.Cluster.Leader {
			t.Fatalf("readiness leader %q is not a member of the row's hub", info.Cluster.Leader)
		}
	}
	return &firstDeployRow{
		t: t, binary: binary, r: r,
		dispatch: newStartDispatch(t, catchuptest.DispatchHealthz(t, state)),
		proxy:    testnats.StartProxy(t, cluster.URLs()[target], testnats.ProxyRecordSubjects()),
		client:   r.contextOf(0, rigSession, 1),
		remover:  cluster.Connect(t, 0, cluster.Dispatch(t, dispatchIdentity)),
	}
}

func (d *firstDeployRow) start(noAddress bool, extra ...string) {
	d.t.Helper()
	environ := catchuptest.Environ(d.t, d.r.cluster, append([]string{
		catchup.NATSURLsSetting + "=" + d.proxy.URL(),
		catchup.DispatchHealthURLSetting + "=" + d.dispatch.server.URL + "/healthz"}, extra...)...)
	if noAddress {
		environ = slices.DeleteFunc(environ, func(setting string) bool {
			return strings.HasPrefix(setting, catchup.DispatchHealthURLSetting+"=")
		})
	}
	err := testport.RetryAddressInUse(func() error {
		probe, err := net.Listen("tcp", ":0")
		if err != nil {
			return err
		}
		port := probe.Addr().(*net.TCPAddr).Port
		if err := probe.Close(); err != nil {
			return err
		}
		cmd := exec.Command(d.binary)
		cmd.Env = append(slices.Clip(environ), catchup.HealthPortSetting+"="+strconv.Itoa(port))
		d.program = cmdtest.Start(d.t, "envoy-catchup", cmd)
		listening := testwait.Until(d.t, "the built program to listen or exit", func() (bool, bool) {
			if strings.Contains(d.program.Output.String(), `"msg":"catch-up started"`) {
				return true, true
			}
			select {
			case <-d.program.Exited:
				return false, true
			default:
				return false, false
			}
		})
		if !listening {
			return fmt.Errorf("envoy-catchup ended before listening:\n%s", d.program.Output.String())
		}
		d.health = "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		return nil
	})
	if err != nil {
		d.t.Fatal(err)
	}
}

func (d *firstDeployRow) running() {
	d.t.Helper()
	select {
	case <-d.program.Exited:
		d.t.Fatalf("envoy-catchup exited %d:\n%s", d.program.Cmd.ProcessState.ExitCode(), d.program.Output.String())
	default:
	}
}

func (d *firstDeployRow) get(path string) (int, []byte) {
	d.t.Helper()
	d.running()
	request, err := http.NewRequestWithContext(testwait.Context(d.t), http.MethodGet, d.health+path, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	response, err := firstDeployHealth.Do(request)
	if err != nil {
		d.t.Fatalf("GET %s: %v; program output:\n%s", path, err, d.program.Output.String())
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		d.t.Fatalf("read %s: %v", path, err)
	}
	return response.StatusCode, body
}

func (d *firstDeployRow) gauge(want int) {
	d.t.Helper()
	code, body := d.get("/metrics")
	line := catchup.StartWaitingSeries + " " + strconv.Itoa(want)
	if code != http.StatusOK || !slices.Contains(strings.Split(string(body), "\n"), line) {
		d.t.Fatalf("%s wants %d, GET /metrics answered %d:\n%s", catchup.StartWaitingSeries, want, code, body)
	}
}

func (d *firstDeployRow) waitFact(fact string, count int) {
	d.t.Helper()
	testwait.Until(d.t, "the built program to name "+fact, func() (string, bool) {
		d.running()
		output := d.program.Output.String()
		return output, strings.Count(output, `"fact":"`+fact+`"`) >= count || strings.Contains(output, `"msg":"catch-up stored its served marker"`)
	})
	if output := d.program.Output.String(); strings.Count(output, `"fact":"`+fact+`"`) < count {
		d.t.Fatalf("program did not name the failing fact %s:\n%s", fact, output)
	}
}

func (d *firstDeployRow) noMarker() {
	d.t.Helper()
	if msg := servedRecord(d.t, d.r); msg != nil {
		d.t.Fatalf("before both start facts hold, served contains sequence %d: %s", msg.Sequence, msg.Data)
	}
}

func (d *firstDeployRow) noHead() {
	d.t.Helper()
	if h := d.r.writer.Head(d.client.sid, d.client.ctx); h.Revision != 0 {
		d.t.Fatalf("the registration's context has a head at %d, want none", h.Revision)
	}
}

func (d *firstDeployRow) neither() {
	d.t.Helper()
	requests := []struct {
		name, subject string
		conn          *natsgo.Conn
		body          []byte
	}{
		{"native registration", d.client.subject(listenerwire.CatchupVerbRegister), d.client.conn, encode(d.t, d.client.registerRequest())},
		{"Dispatch removal", dispatchEndpoint(d.t), d.remover, encode(d.t, removal(rigSession, newChangeID(), issueProjectForm))},
	}
	for _, request := range requests {
		ctx, cancel := context.WithTimeout(testwait.Context(d.t), time.Second)
		msg, err := request.conn.RequestWithContext(ctx, request.subject, request.body)
		cancel()
		if err == nil || !errors.Is(err, natsgo.ErrNoResponders) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, natsgo.ErrTimeout) {
			d.t.Fatalf("while the program must serve nothing, %s answered %v (%v)", request.name, msg, err)
		}
	}
	d.noHead()
	if msg, err := d.r.operator.RequestWithContext(testwait.Context(d.t), "$SRV.PING."+catchup.ServiceName, nil); !errors.Is(err, natsgo.ErrNoResponders) {
		d.t.Fatalf("while the program must serve nothing, its service ping answered %v (%v)", msg, err)
	}
}

func (d *firstDeployRow) waiting(fact string) {
	d.t.Helper()
	d.waitFact(fact, 2)
	d.neither()
	d.noMarker()
	want := 1
	if fact == catchup.FactBucketRecovery {
		want = 0
	}
	d.gauge(want)
	if code, body := d.get("/metrics"); code != http.StatusOK || !slices.Contains(strings.Split(string(body), "\n"), catchup.SlotsHeldSeries+" 0") {
		d.t.Fatalf("while the start check waits on %s, slots_held must be 0; GET /metrics answered %d:\n%s", fact, code, body)
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		code, body := d.get(path)
		var health listenerwire.Health
		if err := json.Unmarshal(body, &health); err != nil || code != http.StatusOK || health.Status != listenerwire.HealthHealthy {
			d.t.Fatalf("waiting program's %s answered %d %s (%v), want healthy 200", path, code, body, err)
		}
	}
	if writes := startWrites(d.proxy.TakeSubjects(d.t)); len(writes) != 0 {
		d.t.Fatalf("while the start check waits, program published writes %v", writes)
	}
}

func (d *firstDeployRow) waitingOnRecord(record listenerwire.CatchupBucketRecoveryRecord) {
	d.t.Helper()
	d.waiting(catchup.FactBucketRecovery)
	if output := d.program.Output.String(); !strings.Contains(output, recoveryRecordAttribute(record)) {
		d.t.Fatalf("the waiting program does not name the recovery record %s:\n%s", record.StreamID, output)
	}
}

func (d *firstDeployRow) servesAtOnce() {
	d.t.Helper()
	output := testwait.Until(d.t, "the built program to answer its service ping, or a start check to name a failing fact", func() (string, bool) {
		d.running()
		_, err := d.r.operator.RequestWithContext(testwait.Context(d.t), "$SRV.PING."+catchup.ServiceName, nil)
		output := d.program.Output.String()
		return output, err == nil || strings.Contains(output, `"fact":"`)
	})
	if strings.Contains(output, `"fact":"`) {
		d.t.Fatalf("where every fact of its start check holds, the program waits at its start:\n%s", output)
	}
}

func (d *firstDeployRow) both(over uint64) *jetstream.RawStreamMsg {
	d.t.Helper()
	for _, subject := range catchuptest.EndpointSubjects() {
		d.r.cluster.AwaitAccountInterest(d.t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
		requireMarker(d.t, "before endpoint "+subject+" can answer", servedRecord(d.t, d.r), over)
	}
	before := servedRecord(d.t, d.r)
	registration := d.client.registerRequest()
	msg, err := d.client.conn.RequestWithContext(testwait.Context(d.t), d.client.subject(listenerwire.CatchupVerbRegister), encode(d.t, registration))
	if err != nil {
		d.t.Fatalf("native registration: %v; program output:\n%s", err, d.program.Output.String())
	}
	answer, err := decodeContextReply[listenerwire.CatchupRegisterResult](msg)
	if err != nil || answer.Change != registration.Change || answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		d.t.Fatalf("native registration answered %s (%v), want its unavailable history-reader refusal with retry", msg.Data, err)
	}
	d.noHead()
	request := removal(rigSession, newChangeID(), issueProjectForm)
	msg, err = d.remover.RequestWithContext(testwait.Context(d.t), dispatchEndpoint(d.t), encode(d.t, request))
	if err != nil {
		d.t.Fatalf("Dispatch removal: %v", err)
	}
	removed, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](msg.Data)
	if err != nil || removed.RequestID != request.RequestID || removed.Result == nil || removed.Result.Change != request.Change || removed.Result.Contexts != 0 || removed.Result.Seq != nil {
		d.t.Fatalf("Dispatch removal answered %s (%v), want the empty session's result", msg.Data, err)
	}
	after := servedRecord(d.t, d.r)
	requireMarker(d.t, "after both answers", after, over)
	if after.Sequence != before.Sequence || string(after.Data) != string(before.Data) {
		d.t.Fatalf("answering the requests changed served from %+v to %+v", before, after)
	}
	ping, err := d.r.operator.RequestWithContext(testwait.Context(d.t), "$SRV.PING."+catchup.ServiceName, nil)
	if err != nil {
		d.t.Fatalf("serving program's ping: %v", err)
	}
	var pong micro.Ping
	if err := json.Unmarshal(ping.Data, &pong); err != nil || pong.Name != catchup.ServiceName {
		d.t.Fatalf("service ping answered %s (%v)", ping.Data, err)
	}
	d.gauge(0)
	return before
}

func TestFirstDeployRow01StepOnAndOwned(t *testing.T) { firstDeployRow01(t, "row01_step_on_and_owned") }

func TestFirstDeployRow01FirstStoreRefused(t *testing.T) {
	t.Run("native_history_with_only_served_refused", func(t *testing.T) {
		d := newFirstDeployRow(t, catchuptest.DispatchStepOnState, true, "-tags", "natslive")
		catchuptest.PutFanoutReadiness(t, d.r.cluster, catchuptest.FanoutReadiness())
		refusalFile := filepath.Join(t.TempDir(), "refuse-served")
		if err := os.WriteFile(refusalFile, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		d.start(false, "ENVOY_CATCHUP_TEST_HISTORY=native", "ENVOY_CATCHUP_TEST_SERVED_REFUSAL_FILE="+refusalFile)
		testwait.Until(t, "three refused served stores with native history", func() (string, bool) {
			d.running()
			output := d.program.Output.String()
			return output, strings.Count(output, "catch-up's store of its served marker failed") >= 3
		})

		unanswered := func(err error) bool {
			return errors.Is(err, natsgo.ErrNoResponders) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, natsgo.ErrTimeout)
		}
		var early []string
		registration := d.client.registerRequest()
		for round := range acknowledgementRounds + unavailableRetries + 1 {
			ctx := testwait.Context(t)
			cancel := func() {}
			if round == 0 {
				ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
			}
			msg, err := d.client.conn.RequestWithContext(ctx, d.client.subject(listenerwire.CatchupVerbRegister), encode(t, registration))
			cancel()
			if err != nil {
				if !unanswered(err) {
					early = append(early, fmt.Sprintf("native registration: %v", err))
				}
				break
			}
			early = append(early, fmt.Sprintf("native registration: %s", msg.Data))
			answer, err := decodeContextReply[listenerwire.CatchupRegisterResult](msg)
			if err != nil {
				break
			}
			if answer.Challenge != nil {
				registration = acknowledging(registration, answer.Challenge.Challenge)
			} else if answer.Refusal != nil && answer.Refusal.Refused == native.ContextRefusalUnavailable {
				registration = retryOf(registration)
			} else {
				break
			}
		}
		request := removal(rigSession, newChangeID(), issueProjectForm)
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
		msg, err := d.remover.RequestWithContext(ctx, dispatchEndpoint(t), encode(t, request))
		cancel()
		if err == nil {
			early = append(early, fmt.Sprintf("Dispatch removal: %s", msg.Data))
		} else if !unanswered(err) {
			early = append(early, fmt.Sprintf("Dispatch removal: %v", err))
		}
		marker := servedRecord(t, d.r)
		head := d.r.writer.Head(d.client.sid, d.client.ctx)
		if marker != nil {
			t.Errorf("while the served write is refused, served contains sequence %d: %s", marker.Sequence, marker.Data)
		}
		if head.Revision != 0 {
			t.Fatalf("while the served write is refused, the registration's context has head revision %d, want 0; head %+v; early answers %v", head.Revision, head.Value, early)
		}
		if len(early) != 0 {
			t.Fatalf("while the served write is refused, the requests drew %v, want silence or no responders", early)
		}

		if err := os.Remove(refusalFile); err != nil {
			t.Fatal(err)
		}
		for _, subject := range catchuptest.EndpointSubjects() {
			d.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
			requireMarker(t, "before endpoint "+subject+" can answer", servedRecord(t, d.r), 0)
		}
		before := servedRecord(t, d.r)
		d.client.registered()
		request = removal(rigSession, newChangeID(), issueProjectForm)
		msg, err = d.remover.RequestWithContext(testwait.Context(t), dispatchEndpoint(t), encode(t, request))
		if err != nil {
			t.Fatalf("Dispatch removal after releasing the served write: %v", err)
		}
		removed, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](msg.Data)
		if err != nil {
			t.Fatalf("Dispatch removal answered %s: %v", msg.Data, err)
		}
		removedFrom(t, "Dispatch removal after releasing the served write", request, removed, 0, 0)
		after := servedRecord(t, d.r)
		requireMarker(t, "after both native-history answers", after, 0)
		if after.Sequence != before.Sequence || string(after.Data) != string(before.Data) {
			t.Fatalf("answering the native-history requests changed served from %+v to %+v", before, after)
		}
	})
	firstDeployRow01(t, "row01_first_store_refused")
}

func TestFirstDeployRow01AckLostAfterCommit(t *testing.T) {
	firstDeployRow01(t, "row01_ack_lost_after_commit")
}

func TestFirstDeployRow01StoreDroppedBeforeCommit(t *testing.T) {
	firstDeployRow01(t, "row01_store_dropped_before_commit")
}

func TestFirstDeployRow01MaxPartitionsReadOnce(t *testing.T) {
	firstDeployRow01(t, "row01_max_partitions_read_once")
}

func firstDeployRow01(t *testing.T, name string) {
	state := catchuptest.DispatchStepOnState
	if name == "row01_first_store_refused" {
		state = catchuptest.DispatchStepOffState
	}
	d := newFirstDeployRow(t, state, true)
	if name == "row01_max_partitions_read_once" {
		catchuptest.PutFanoutReadiness(t, d.r.cluster, readinessOf(256, append(partitionSlots(256), listenerwire.FanoutRouterSlot)...))
	} else {
		catchuptest.PutFanoutReadiness(t, d.r.cluster, catchuptest.FanoutReadiness())
	}
	var held *testnats.Withheld
	var lift func()
	next := d.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 1
	switch name {
	case "row01_first_store_refused":
		d.start(false)
		d.waitFact(catchup.FactDispatchStep, 1)
		d.noMarker()
		lift = limitRecords(t, d.r)
	case "row01_ack_lost_after_commit":
		held = d.proxy.WithholdPublishAck(catchuptest.ContextRecordsStream, next)
	default:
		held = d.proxy.Withhold(servedKeySubject, "")
	}
	if lift != nil {
		d.dispatch.answer(catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
	} else {
		d.start(false)
	}
	if lift != nil {
		testwait.Until(t, "three refused served stores", func() (string, bool) {
			d.running()
			output := d.program.Output.String()
			return output, strings.Count(output, "catch-up's store of its served marker failed") >= 3
		})
		d.neither()
		d.noMarker()
		lift()
	} else {
		testwait.Receive(t, "the first served store or its committed acknowledgement", held.Held())
		var reread *testnats.Withheld
		if name == "row01_ack_lost_after_commit" || name == "row01_store_dropped_before_commit" {
			reread = d.proxy.Withhold(testnats.StreamInfo(catchuptest.ContextRecordsStream), servedKeySubject)
		}
		d.neither()
		switch name {
		case "row01_ack_lost_after_commit", "row01_store_dropped_before_commit":
			held.Drop()
			testwait.Receive(t, "the guard's served-key reread after the lost store outcome", reread.Held())
			d.neither()
			if name == "row01_ack_lost_after_commit" {
				requireMarker(t, "the committed store whose acknowledgement was lost", servedRecord(t, d.r), 0)
				reread.Release()
			} else {
				d.noMarker()
				later := d.proxy.Withhold(servedKeySubject, "")
				reread.Release()
				testwait.Receive(t, "the later served store after the dropped first store", later.Held())
				d.neither()
				d.noMarker()
				later.Release()
			}
		default:
			d.noMarker()
			held.Release()
		}
	}
	stored := d.both(0)
	if name == "row01_ack_lost_after_commit" && stored.Sequence != next {
		t.Fatalf("lost acknowledgement rewrote served at %d, want the first store at %d", stored.Sequence, next)
	}
}

func TestFirstDeployRow02StepOff(t *testing.T) {
	firstDeployWaitsOnDispatch(t, "row02_step_off", catchuptest.DispatchStepOffState)
}

func TestFirstDeployRow03TurnOnPending(t *testing.T) {
	firstDeployWaitsOnDispatch(t, "row03_turn_on_pending", catchuptest.DispatchTurnOnPendingState)
}

func TestFirstDeployRow04HealthzSilent(t *testing.T) {
	firstDeployWaitsOnDispatch(t, "row04_healthz_silent", catchuptest.DispatchStepOnState)
}

func TestFirstDeployRow07NoStepReport(t *testing.T) {
	firstDeployWaitsOnDispatch(t, "row07_no_step_report", catchuptest.DispatchNoNativeRemovalState)
}

func TestFirstDeployRow09NoAddress(t *testing.T) {
	firstDeployWaitsOnDispatch(t, "row09_no_address", catchuptest.DispatchStepOnState)
}

func firstDeployWaitsOnDispatch(t *testing.T, name string, state catchuptest.DispatchState) {
	d := newFirstDeployRow(t, state, true)
	catchuptest.PutFanoutReadiness(t, d.r.cluster, catchuptest.FanoutReadiness())
	if name == "row04_healthz_silent" {
		d.dispatch.silence()
	}
	d.start(name == "row09_no_address")
	d.waiting(catchup.FactDispatchStep)
}

func TestFirstDeployRow05EntryMissing(t *testing.T) { firstDeployRow05(t, "row05_entry_missing") }

func TestFirstDeployRow05EntryOlder(t *testing.T) { firstDeployRow05(t, "row05_entry_older") }

func TestFirstDeployRow05EntryNotFound(t *testing.T) { firstDeployRow05(t, "row05_entry_not_found") }

func TestFirstDeployRow05ReadRefused(t *testing.T) { firstDeployRow05(t, "row05_read_refused") }

const testClockOffsetEnv = "ENVOY_CATCHUP_TEST_CLOCK_OFFSET"

func firstDeployRow05(t *testing.T, name string) {
	var flags, extra []string
	if name == "row05_entry_older" {
		flags = []string{"-tags", "natslive"}
	}
	d := newFirstDeployRow(t, catchuptest.DispatchStepOnState, name != "row05_entry_not_found", flags...)
	if name == "row05_entry_older" || name == "row05_read_refused" {
		catchuptest.PutFanoutReadiness(t, d.r.cluster, catchuptest.FanoutReadiness())
	}
	if name == "row05_entry_older" {
		offset := fanoutready.Freshness + time.Second
		entry, err := catchup.LastBySubject(testwait.Context(t), d.r.js, "KV_"+fanoutready.Bucket, readinessSubject)
		if err != nil || time.Now().Add(offset).Sub(entry.Time) <= fanoutready.Freshness {
			t.Fatalf("server-stamped readiness entry is not older than %s on a clock %s ahead: %+v (%v)", fanoutready.Freshness, offset, entry, err)
		}
		extra = append(extra, testClockOffsetEnv+"="+offset.String())
	}
	if name == "row05_read_refused" {
		grant := catchuptest.StorageGrant()
		grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool {
			return subject == "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness"
		})
		d.r.cluster.Callout().SetStoreGrant(grant)
	}
	d.start(false, extra...)
	d.waiting(catchup.FactFanoutOwnership)
}

func TestFirstDeployRow06BothLate(t *testing.T) {
	d := newFirstDeployRow(t, catchuptest.DispatchTurnOnPendingState, true)
	d.start(false)
	d.waiting(catchup.FactDispatchStep)
	d.waitFact(catchup.FactFanoutOwnership, 2)
	pid := d.program.Cmd.Process.Pid
	checks := strings.Count(d.program.Output.String(), `"fact":"`+catchup.FactFanoutOwnership+`"`)
	d.dispatch.answer(catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
	d.waitFact(catchup.FactFanoutOwnership, checks+2)
	d.neither()
	d.noMarker()
	d.gauge(1)
	catchuptest.PutFanoutReadiness(t, d.r.cluster, catchuptest.FanoutReadiness())
	d.both(0)
	if d.program.Cmd.Process.Pid != pid || strings.Count(d.program.Output.String(), `"msg":"catch-up started"`) != 1 {
		t.Fatal("both late facts were not served by the original process")
	}
}

func TestFirstDeployRow08UndecodableBody(t *testing.T) {
	d := newFirstDeployRow(t, catchuptest.DispatchStepOnState, true)
	putReadiness(t, d.r, []byte("not json"))
	d.start(false)
	d.waiting(catchup.FactFanoutOwnership)
}

func TestFirstDeployRow08AnotherService(t *testing.T) {
	other := catchuptest.FanoutReadiness()
	other.Service = "envoy-listener"
	firstDeployWaitsOnEntry(t, other)
}

func TestFirstDeployRow08PartitionAcquiring(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessWith("acquiring"))
}

func TestFirstDeployRow08PartitionMissing(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessOf(4, "0", "1", "3"))
}

func TestFirstDeployRow08NoList(t *testing.T) { firstDeployWaitsOnEntry(t, readinessOf(4)) }

func TestFirstDeployRow08NoPartitions(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessOf(0, "0", "1", "2", "3"))
}

func TestFirstDeployRow08RouterAcquiring(t *testing.T) {
	router := readinessOf(4, "0", "1", "2", "3", listenerwire.FanoutRouterSlot)
	router.OwnerPhases[4].Phase = "acquiring"
	firstDeployWaitsOnEntry(t, router)
}

func TestFirstDeployRow08PartitionDamaged(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessWith("damaged"))
}

func TestFirstDeployRow08PartitionRetiring(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessWith("retiring"))
}

func TestFirstDeployRow08DuplicateLeavesOneOut(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessOf(4, "0", "1", "1", "3"))
}

func TestFirstDeployRow08SecondActiveEntry(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessOf(4, "0", "1", "2", "3", "1"))
}

func TestFirstDeployRow08SlotP(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessOf(4, "0", "1", "2", "3", "4"))
}

func TestFirstDeployRow08Partitions257(t *testing.T) {
	firstDeployWaitsOnEntry(t, readinessOf(257, partitionSlots(257)...))
}

func firstDeployWaitsOnEntry(t *testing.T, body listenerwire.Health) {
	d := newFirstDeployRow(t, catchuptest.DispatchStepOnState, true)
	catchuptest.PutFanoutReadiness(t, d.r.cluster, body)
	d.start(false)
	d.waiting(catchup.FactFanoutOwnership)
}

func TestFirstDeployRow10ServedAlreadyStored(t *testing.T) {
	firstDeployServes(t, "row10_served_already_stored")
}

func TestFirstDeployRow11StepOffThenSigterm(t *testing.T) {
	firstDeployServes(t, "row11_step_off_then_sigterm")
}

func TestFirstDeployRow12DeleteMarker(t *testing.T) { firstDeployServes(t, "row12_delete_marker") }

func TestFirstDeployRow12PurgeMarker(t *testing.T) { firstDeployServes(t, "row12_purge_marker") }

func TestFirstDeployRow13JetStreamAPIAnswer(t *testing.T) {
	firstDeployServes(t, "row13_jetstream_api_answer")
}

func TestFirstDeployRow13DirectGetCopy(t *testing.T) { firstDeployServes(t, "row13_direct_get_copy") }

func TestFirstDeployRow13DirectGetCopyNoHdr(t *testing.T) {
	firstDeployServes(t, "row13_direct_get_copy_no_hdr")
}

func firstDeployServes(t *testing.T, name string) {
	d := newFirstDeployRow(t, catchuptest.DispatchStepOnState, true)
	catchuptest.PutFanoutReadiness(t, d.r.cluster, catchuptest.FanoutReadiness())
	kv := operatorKV(t, d.r)
	var over uint64
	switch name {
	case "row10_served_already_stored":
		if _, err := kv.Create(listenerwire.CatchupServedKey, marker(t)); err != nil {
			t.Fatalf("store another replica's served marker: %v", err)
		}
	case "row12_delete_marker", "row12_purge_marker":
		if _, err := kv.Put(listenerwire.CatchupServedKey, []byte("erase me")); err != nil {
			t.Fatal(err)
		}
		var err error
		if name == "row12_delete_marker" {
			err = kv.Delete(listenerwire.CatchupServedKey)
		} else {
			err = kv.Purge(listenerwire.CatchupServedKey)
		}
		if err != nil {
			t.Fatalf("plant served deletion marker: %v", err)
		}
		over = servedRecord(t, d.r).Sequence
	case "row13_jetstream_api_answer":
		over = testnats.ServerWritesKey(t, d.r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, testnats.StreamInfo(catchuptest.ContextRecordsStream), nil)
	case "row13_direct_get_copy", "row13_direct_get_copy_no_hdr":
		const source = "served-form"
		if _, err := kv.Put(source, marker(t)); err != nil {
			t.Fatal(err)
		}
		body := `{"last_by_subj":"` + testnats.KVSubject(native.ContextRecordsBucket, source) + `"}`
		if name == "row13_direct_get_copy_no_hdr" {
			body = `{"last_by_subj":"` + testnats.KVSubject(native.ContextRecordsBucket, source) + `","no_hdr":true}`
		}
		over = testnats.ServerWritesKey(t, d.r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, "$JS.API.DIRECT.GET."+catchuptest.ContextRecordsStream, []byte(body))
	}
	before := servedRecord(t, d.r)
	d.start(false)
	stored := d.both(over)
	if name == "row10_served_already_stored" && (before.Sequence != stored.Sequence || string(before.Data) != string(stored.Data)) {
		t.Fatalf("the standing marker changed from %+v to %+v", before, stored)
	}
	if name == "row11_step_off_then_sigterm" {
		d.dispatch.answer(catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOffState))
		until := time.Now().Add(2 * catchup.StartCheckEvery)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for time.Now().Before(until) {
			d.running()
			if current := servedRecord(t, d.r); current == nil || current.Sequence != stored.Sequence || string(current.Data) != string(stored.Data) {
				t.Fatalf("step off changed the served marker: %+v, want %+v", current, stored)
			}
			<-ticker.C
		}
		d.program.Terminate(t)
		d.program.WaitExit(t, "SIGTERM")
		if code := d.program.Cmd.ProcessState.ExitCode(); code != 0 {
			t.Fatalf("SIGTERM exit %d:\n%s", code, d.program.Output.String())
		}
		if current := servedRecord(t, d.r); current == nil || current.Sequence != stored.Sequence || string(current.Data) != string(stored.Data) {
			t.Fatalf("SIGTERM changed the served marker: %+v, want %+v", current, stored)
		}
	}
}

func TestFirstDeployRow14NoStartedAt(t *testing.T) {
	d, records := newFirstDeployRestored(t, noStartedAt())
	d.start(false)
	d.waitingOnRecord(records[0])
	pid := d.program.Cmd.Process.Pid
	bucketRestores(t, d.r, chainCut())
	d.both(0)
	if d.program.Cmd.Process.Pid != pid || strings.Count(d.program.Output.String(), `"msg":"catch-up started"`) != 1 {
		t.Fatal("the cut above the record was not served by the original process")
	}
}

func TestFirstDeployRow14NoStreamID(t *testing.T) {
	d, records := newFirstDeployRestored(t, noStreamID())
	d.start(false)
	d.waitingOnRecord(records[0])
}

func TestFirstDeployRow14AboveACut(t *testing.T) {
	d, records := newFirstDeployRestored(t, chainCut(), noStartedAt())
	d.start(false)
	d.waitingOnRecord(records[1])
}

func TestFirstDeployRow14BetweenCuts(t *testing.T) {
	firstDeployServesAfterRestores(t, chainCut(), noStartedAt(), chainCut())
}

func TestFirstDeployRow15BelowACut(t *testing.T) {
	firstDeployServesAfterRestores(t, noStartedAt(), chainCut())
}

func TestFirstDeployRow16NewForm(t *testing.T) { firstDeployServesAfterRestores(t, newForm()) }

func TestFirstDeployRow17ServedExists(t *testing.T) {
	d, records := newFirstDeployRestored(t, noStartedAt())
	revision, err := operatorKV(t, d.r).Create(listenerwire.CatchupServedKey, marker(t))
	if err != nil {
		t.Fatalf("store another replica's served marker: %v", err)
	}
	d.start(false)
	d.servesAtOnce()
	if stored := d.both(0); stored.Sequence != revision {
		t.Fatalf("the program moved the standing marker from %d to %d", revision, stored.Sequence)
	}
	d.program.Terminate(t)
	d.program.WaitExit(t, "SIGTERM")
	service := catchuptest.New(t, d.r.cluster)
	catchuptest.StartService(t, d.r.cluster, service)
	passLeavesTheRetiredHead(t, d.r, service, records[0])
}

func newFirstDeployRestored(t *testing.T, restores ...listenerwire.CatchupBucketRecoveryRecord) (*firstDeployRow, []listenerwire.CatchupBucketRecoveryRecord) {
	t.Helper()
	d := newFirstDeployRow(t, catchuptest.DispatchStepOnState, true)
	catchuptest.PutFanoutReadiness(t, d.r.cluster, catchuptest.FanoutReadiness())
	return d, bucketRestores(t, d.r, restores...)
}

func firstDeployServesAfterRestores(t *testing.T, restores ...listenerwire.CatchupBucketRecoveryRecord) {
	t.Helper()
	d, _ := newFirstDeployRestored(t, restores...)
	d.start(false)
	d.servesAtOnce()
	d.both(0)
}
