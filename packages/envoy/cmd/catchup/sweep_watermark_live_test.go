//go:build natslive

package main

import (
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// The program binds no reader of the role service's sweep watermarks, so a role predecessor that
// only the watermark explains stays unexplained: the built program's daemon read of a role mailbox
// whose copy names a predecessor removed at the leader answers unavailable with its retry interval,
// and counts envoy_catchup_read_misses_total{reader="mailbox",outcome="persisting"} once.
func TestTheProgramsSweepWatermarkBindingAnswersEveryRolePredecessorUnavailable(t *testing.T) {
	const (
		token = "infra"
		role  = "program-swept"
	)
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
		DaemonTokens:      []string{token},
	})
	catchuptest.CreateStores(t, cluster)
	catchuptest.FanoutOwned(t, cluster)
	program := catchuptest.StartWith(t, cluster, func(c *catchup.Config) {
		*c = serviceConfig(c.Settings, slog.New(&chainLines{}))
	})
	// The daemon read reaches the program only on the subscriptions its rate slots give it, which
	// its monotonic clock lets it take some 40 seconds after it serves.
	interest := strings.NewReplacer("*", "interest", ">", "interest")
	for _, subject := range catchuptest.StoredReadSubjects() {
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, interest.Replace(subject))
	}
	writer := catchuptest.NewWriter(t, cluster)
	first := writer.RoleCopy(catchuptest.CopyProject, role, 0)
	swept := writer.RoleCopy(catchuptest.CopyProject, role, first)
	writer.RoleCopy(catchuptest.CopyProject, role, swept)
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox)), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	mailboxes, err := js.Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	if err := mailboxes.DeleteMsg(testnats.Context(t), swept); err != nil {
		t.Fatalf("remove the role copy at %d, as the role service's sweep does: %v", swept, err)
	}

	subject, err := native.DaemonReadSubject(token)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	after := uint64(0)
	request := listenerwire.CatchupDaemonReadRequest{RequestID: id.New(), Project: catchuptest.CopyProject, Role: role, StreamID: writer.MailboxIdentity(), AfterSeq: &after, Max: 100}
	body, err := listenerwire.EncodeCatchup(request)
	if err != nil {
		t.Fatalf("encode a daemon read: %v", err)
	}
	served := func(sample string) int64 {
		t.Helper()
		metrics := httptest.NewRecorder()
		program.Handler().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
		for line := range strings.Lines(metrics.Body.String()) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), sample+" "); ok {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("the sample %s %s is no count: %v", sample, value, err)
				}
				return n
			}
		}
		return -1
	}
	// The program's daemon bucket starts empty as it takes its slots and refills at 11 reads a
	// second times the fraction of them it holds, so a read sent as its subscriptions appear can
	// meet the admission's refusal, which reads nothing: the read goes again until it is admitted.
	refused := fmt.Sprintf("%s{kind=%q,reason=%q}", catchup.StoredReadRefusalsSeries, listenerwire.CatchupDaemonReadKind, "rate")
	daemon := cluster.Connect(t, 2, cluster.Daemon(t, token))
	msg := testwait.Until(t, "the program to admit the daemon read", func() (*natsgo.Msg, bool) {
		before := served(refused)
		msg, err := daemon.RequestWithContext(testnats.Context(t), subject, body)
		if err != nil {
			t.Fatalf("send the daemon read: %v", err)
		}
		return msg, served(refused) == before
	})
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDaemonReadAnswer](msg.Data)
	if err != nil || answer.RequestID != request.RequestID {
		t.Fatalf("the daemon read's answer %q does not answer %s: %v", msg.Data, request.RequestID, err)
	}
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Errorf("the daemon read of a role copy naming the removed %d was answered %s, want unavailable with retry_after_ms %d", swept, msg.Data, listenerwire.CatchupUnavailableRetryAfterMs)
	}

	persisting := fmt.Sprintf("%s{reader=%q,outcome=%q}", catchup.ReadMissesSeries, catchup.ReadMissMailbox, catchup.ReadMissPersisting)
	if n := served(persisting); n != 1 {
		t.Errorf("after the read the program serves %s at %d, want 1", persisting, n)
	}
}
