//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestTheOrdersOfTheStoresBesideFanout plays one order of each kind of loss with mail and with fan-out's own loop.
func TestTheOrdersOfTheStoresBesideFanout(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	t.Run("a gap of fan-out without a number keeps the number in the old log that the session has handled", func(t *testing.T) {
		h := startFullHub(t, session)
		rows := h.backup(fanoutStream)
		h.follows(session)
		h.writes(session)
		h.passesAll()
		handled := h.hears(session).copies[session][0]
		h.handles(session, map[string]native.SessionMailCopy{session: handled})
		h.stopsBoth()
		h.names(bus.Stream, "log-b", true)
		h.restores(rows, "")
		h.startsBoth("", runsAs{duties: true})
		h.passesAll()
		h.comesBack(session)
		page := h.session(session).hearsOfGaps(h.service)
		require.Empty(t, page.Copies)
		require.Greater(t, page.Through[session].Seq, handled.Seq)
		require.Equal(t, native.SessionPlace{Seq: page.Through[session].Seq, LogID: handled.LogID, LogSeq: handled.LogSeq}, page.Through[session])
		later := h.writes(session)
		h.passesAll()
		require.Equal(t, []string{later}, textsOf(h.hears(session).copies[session]))
	})
}
