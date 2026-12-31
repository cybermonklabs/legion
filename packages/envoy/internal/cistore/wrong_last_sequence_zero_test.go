package cistore

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestWrongLastSequenceZeroAnswersUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("A11", func(t *testing.T) {
		head := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "71", SHA: "5e1d000000000000000000000000000000000071"}
		url, expected := testnats.StartRefusingAtZero(t, "$KV."+bus.CIStateBucket+"."+readKey(head.Owner, head.Repo, head.Number, head.SHA))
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
