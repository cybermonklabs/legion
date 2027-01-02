package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	gatedListenerMachine     = "gated-listener"
	gatedHolderMachine       = "gated-holders"
	gatedListenerToken       = "gated-listener-token"
	controllerDeferredReason = "controller_delivery_deferred"
)

func TestTheListenerProcessAdmitsARoutineCopyOnlyThroughTheWorkersGate(t *testing.T) {
	t.Parallel()
	const ordinary, dual = "ses_gated_ordinary", "ses_gated_dual"
	const ordinaryRole, dualRole = "gated-reviewer", "gated-dual-reviewer"
	database := storetest.Open(t)
	_, url := multiprocessNATS(t)
	envoybustest.ProvisionURL(t, url, 1)
	admin := envoybustest.ConnectFixture(t, url)
	t.Cleanup(admin.Close)
	takeNoAtomicBatches(t, admin)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	listenerBinary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})

	seedRoleHolder(t, admin, dual, gatedHolderMachine, contracts.ControllerRoleToken("tt"))
	worker := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL: url, SkipProvision: true, SigningKey: multiprocessSigningKey,
		Env: map[string]string{bus.ControllerDeliveryGateEnvVar: "on"},
	})
	logOutputOnFailure(t, "envoy-dispatch", worker)
	worker.waitHealthy(t)
	seedRoleHolder(t, admin, dual, gatedHolderMachine, dualRole)
	seedRoleHolder(t, admin, ordinary, gatedHolderMachine, ordinaryRole)
	listener := startGatedListener(t, listenerBinary, url)

	gate := store.NewControllerDeliveryGate(database.Pool)
	reading := testwait.ReadingContext(t)
	ordinaryState, err := gate.State(reading, ordinary)
	if err != nil {
		t.Fatalf("read the state of %s at the worker's gate: %v", ordinary, err)
	}
	if ordinaryState.Controller || ordinaryState.Pending || ordinaryState.Epoch == 0 {
		t.Fatalf("the worker's gate reads %s as %+v, want an ordinary recipient at a known epoch", ordinary, ordinaryState)
	}

	admitted := routineRoleCopy(ordinaryRole, "9001")
	publishRoleCopy(t, admin, admitted)
	ordinarySubject := contracts.LegacyAgentSubject(ordinary)
	var stored *natsgo.RawStreamMsg
	testwait.Until(t, "the listener to store the admitted routine copy on "+ordinarySubject, func() (string, bool) {
		held, err := js.GetLastMsg(testnatsstream.NotificationsStream, ordinarySubject)
		if err != nil {
			return err.Error(), false
		}
		stored = held
		return "stored at sequence " + strconv.FormatUint(held.Sequence, 10), true
	})
	var copied contracts.Envelope
	if err := json.Unmarshal(stored.Data, &copied); err != nil {
		t.Fatalf("decode the copy on %s: %v: %s", ordinarySubject, err, stored.Data)
	}
	if copied.EventID != admitted.EventID || copied.Source != "dispatch" || copied.ControllerDelivery != contracts.ControllerDeliveryRoutine {
		t.Fatalf("the copy on %s is %+v, want the routine copy %s", ordinarySubject, copied, admitted.EventID)
	}
	if got, want := stored.Header.Get(bus.ControllerDeliveryEpochHeader), strconv.FormatUint(ordinaryState.Epoch, 10); got != want {
		t.Fatalf("the copy on %s carries %s %q, want the epoch %q of the worker's gate", ordinarySubject, bus.ControllerDeliveryEpochHeader, got, want)
	}
	testwait.Until(t, "the worker's gate to hold the reservation of "+ordinary+" as committed at its epoch", func() (string, bool) {
		total, committed := gateReservations(t, database, ordinary, ordinaryState.Epoch)
		return fmt.Sprintf("%d reservations, %d committed at epoch %d", total, committed, ordinaryState.Epoch), total > 0 && committed == total
	})

	refused := routineRoleCopy(dualRole, "9002")
	publishRoleCopy(t, admin, refused)
	awaitGatedListenerLine(t, listener, "the listener to keep "+refused.EventID+" after the worker's gate names "+dual+" a controller",
		"kept role message for the role", `"session_id":"`+dual+`"`, `"topic":"`+refused.Topic+`"`, `"reason":"`+controllerDeferredReason+`"`)
	dualState, err := gate.State(reading, dual)
	if err != nil {
		t.Fatalf("read the state of %s at the worker's gate: %v", dual, err)
	}
	if !dualState.Controller || dualState.Pending {
		t.Fatalf("the worker's gate reads %s as %+v, want a controller member with no pending change", dual, dualState)
	}
	if total, _ := gateReservations(t, database, dual, dualState.Epoch); total != 0 {
		t.Fatalf("the worker's gate holds %d reservations for the controller %s, want none", total, dual)
	}
	dualSubject := contracts.LegacyAgentSubject(dual)
	if held, err := js.GetLastMsg(testnatsstream.NotificationsStream, dualSubject); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the stream holds %+v on %s (read error %v), want no copy for the controller", held, dualSubject, err)
	}
}

func startGatedListener(t *testing.T, binary, natsURL string) *cmdtest.Process {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=" + gatedListenerMachine,
		"NATS_URLS=" + natsURL, "ENVOY_API_TOKEN=" + gatedListenerToken, bus.ControllerDeliveryGateEnvVar + "=on",
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := cmdtest.Start(t, "the gated listener", cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the gated listener:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, "role lane subscribed")
	healthz := "http://127.0.0.1:" + strconv.Itoa(held.Port) + "/healthz"
	testwait.Until(t, "the gated listener to answer /healthz 200", func() (string, bool) {
		select {
		case <-listener.Exited:
			return "the listener exited:\n" + listener.Output.String(), true
		default:
		}
		response, err := dispatchTestClient.Get(healthz)
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return fmt.Sprintf("%d %s", response.StatusCode, body), response.StatusCode == http.StatusOK
	})
	select {
	case <-listener.Exited:
		t.Fatalf("the gated listener exited during its start:\n%s", listener.Output.String())
	default:
	}
	return listener
}

func routineRoleCopy(role, sourceEventID string) contracts.Envelope {
	return contracts.Envelope{
		EventID:            "dispatch-" + sourceEventID,
		Source:             "dispatch",
		SourceEventID:      sourceEventID,
		Topic:              contracts.RoleTopicPrefix + role,
		DedupeKey:          "dispatch-" + sourceEventID,
		IssuedAt:           contracts.NowMillis(),
		ControllerDelivery: contracts.ControllerDeliveryRoutine,
		PayloadSummary:     "A routine update to TT-1",
		Payload:            `{"issue_key":"TT-1","project":"TT","type":"message.created","payload":{"body":"A routine update to TT-1"}}`,
		TraceID:            "trace-" + sourceEventID,
	}
}

func publishRoleCopy(t *testing.T, conn *natsgo.Conn, item contracts.Envelope) {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode %s: %v", item.EventID, err)
	}
	if err := conn.Publish(item.Topic, data); err != nil {
		t.Fatalf("publish %s on %s: %v", item.EventID, item.Topic, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the publish of %s: %v", item.EventID, err)
	}
}

func gateReservations(t *testing.T, database *store.Store, session string, epoch uint64) (total, committed int) {
	t.Helper()
	if err := database.Pool.QueryRow(testwait.ReadingContext(t), `
		select count(*), count(*) filter (where result = $2 and epoch = $3)
		from public.controller_delivery_reservations where session_id = $1
	`, session, string(bus.DeliveryPermitCommitted), epoch).Scan(&total, &committed); err != nil {
		t.Fatalf("read the reservations of %s at the worker's gate: %v", session, err)
	}
	return total, committed
}

func awaitGatedListenerLine(t *testing.T, listener *cmdtest.Process, what string, fragments ...string) {
	t.Helper()
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		output, changed := listener.Output.Snapshot()
		for line := range strings.SplitSeq(output, "\n") {
			if !slices.ContainsFunc(fragments, func(fragment string) bool { return !strings.Contains(line, fragment) }) {
				return line, true, nil
			}
		}
		select {
		case <-listener.Exited:
			t.Fatalf("the gated listener exited before it logged a line with %q:\n%s", fragments, output)
		default:
		}
		return "no line holds every one of " + strings.Join(fragments, ", "), false, changed
	})
}
