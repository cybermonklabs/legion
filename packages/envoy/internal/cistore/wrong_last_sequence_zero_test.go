package cistore

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A11", func(t *testing.T) {
		head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "71", SHA: "5e1d000000000000000000000000000000000071"}
		url, expected := serverRefusingAtZero(t, "$KV."+bus.CIStateBucket+"."+readKey(head.Owner, head.Repo, head.Number, head.SHA))
		s := openStore(t, bustest.Connect(t, url))
		written, err := s.requestRead(testwait.Context(t), head)
		if written || !errors.Is(err, bus.ErrUnreadableSubject) {
			t.Fatalf("the read request refused at sequence 0 answered written %t, %v; want the store unavailable (bus.ErrUnreadableSubject), not a request already pending", written, err)
		}
		if header := testwait.Receive(t, "the read request the server refused", expected); header != "0" {
			t.Fatalf("the read request expected the subject's last sequence %q, want 0", header)
		}
	})
}

func serverRefusingAtZero(t *testing.T, subject string) (string, <-chan string) {
	t.Helper()
	const refused = "refused.write"
	_, url := testnats.StartConfig(t, fmt.Sprintf("mappings: {%q: %q}\n", subject, refused), []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	expected := make(chan string, 1)
	if _, err := conn.Subscribe(refused, func(msg *natsgo.Msg) {
		select {
		case expected <- msg.Header.Get(natsgo.ExpectedLastSubjSeqHdr):
		default:
		}
		_ = msg.Respond([]byte(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 0"}}`))
	}); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("answer the writes to %s: %v", subject, err)
	}
	return url, expected
}
