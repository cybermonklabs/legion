package proxy

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

func TestOpenCallsOfAnEndedPodClose(t *testing.T) {
	const endingPod, otherPod = "ending-pod", "other-pod"
	m := newSlackMachine(t, slackName, nil, map[string]projectaccesstest.Row{privKey: privateRow(nil, slackPerson, slackInsider)})
	r, streams, registry := newLossRig(t, m.Machine, m)
	streamIn := func(pod, person string) openCall {
		holder := m.session(t, person, privToken, privKey)
		if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set kind = 'pod', runtime_id = $1 where operator = $2`, pod, person); err != nil {
			t.Fatal(err)
		}
		return openStream(t, r.client(holder), streams, "the stream of "+pod, "https://"+boundHost+streamPrefix+pod, "Authorization", "Bearer "+holder)
	}
	ending, other := []openCall{streamIn(endingPod, slackPerson)}, []openCall{streamIn(otherPod, slackInsider)}
	awaitCalls(t, registry, 2)
	r.watchTick(t)
	next := m.clock.Now().Add(watchInterval)
	awaitWatchesArmed(t, r, next)
	carries(t, "before the end", append(ending, other...))

	service, err := enroll.New(&enroll.Service{Store: m.Store}, requests.PendingEnder{})
	if err != nil {
		t.Fatal(err)
	}
	m.clock.Advance(revokedAfterRead)
	stored := m.clock.Now()
	if err := pgx.BeginTxFunc(t.Context(), m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		ended, err := service.EndService(t.Context(), tx, serviceends.End{Kind: serviceends.KindPod, Record: endingPod, Reason: "its token leaked", By: "operator@example.com"})
		if err == nil && ended.Enrollments != 1 {
			t.Errorf("the end of the pod ended %d enrollments, want 1", ended.Enrollments)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m.clock.Set(next)
	allEnd(t, "at the watch's reading after the end of its pod", ending)
	if took := m.clock.Now().Sub(stored); took > carriedCloseBound-carriedReadBudget {
		t.Errorf("the stream ended %s after the end of its pod on the proxy's clock, want %s at most", took, carriedCloseBound-carriedReadBudget)
	}
	awaitCalls(t, registry, 1)
	awaitWatchesArmed(t, r, next.Add(watchInterval))
	carries(t, "after the end of the other pod", other)
}
