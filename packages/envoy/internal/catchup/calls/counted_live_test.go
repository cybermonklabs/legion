//go:build natslive

package calls

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestACopyCountsOnceWhereTwoReplicasWriteTheSame(t *testing.T) {
	r := startRig(t)
	s := stock(r)
	network := testnats.StartProxy(t, s.cluster.URLs()[0])
	late := s.equips(s.startReplica(network.URL()))
	for _, each := range []struct {
		session string
		counts  Fate
		asks    func(p *replica, session string, copied native.SessionPlace) error
	}{
		{"ses_confirms", Confirmed, func(p *replica, session string, copied native.SessionPlace) error {
			_, err := s.receiptOf(p, session, fullScope, native.SessionReceiptRequest{Places: only(session, copied)})
			return err
		}},
		{"ses_refuses", Rejected, func(p *replica, session string, copied native.SessionPlace) error {
			_, err := s.refusalOf(p, session, fullScope, session, copied.Seq)
			return err
		}},
	} {
		s.signIn(each.session, ownTopic)
		copied := s.holds(each.session, nil)
		reserved, err := stores.EncodeNumbered([]stores.Numbered{{Seq: copied.Seq, Notice: newID()}})
		require.NoError(t, err)
		s.changeRecord(each.session, func(record *stores.Session) { record.Refused = reserved })

		held := network.Withhold(recordsBucket+"session."+each.session, "")
		answered := make(chan error, 1)
		go func() { answered <- each.asks(late, each.session, copied) }()
		testwait.Receive(t, "the write of the first replica", held.Held())
		require.NoError(t, each.asks(s.replica, each.session, copied))
		require.Equal(t, 1, s.fate(each.counts))
		written := s.last(recordsStream)
		held.Release()
		require.NoError(t, testwait.Receive(t, "the answer of the first replica", answered))
		require.Equal(t, 1, s.fate(each.counts), each.counts)
		require.Equal(t, written, s.last(recordsStream), "the write of the first replica is refused")
	}
}
