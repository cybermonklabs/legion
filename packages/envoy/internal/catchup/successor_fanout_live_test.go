//go:build natslive

package catchup_test

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestALostHandoverLosesNoMailWithFanoutBelowIt takes a handover out of the log that fan-out's own loop has not read yet.
func TestALostHandoverLosesNoMailWithFanoutBelowIt(t *testing.T) {
	t.Parallel()
	t.Run("a slice that goes on puts what comes meanwhile into the old mailbox", func(t *testing.T) {
		const passed, reader = "ses_passed", "ses_reader"
		h := startFullHub(t, passed, reader)
		h.follows(passed, reader)
		first := h.writes(passed)
		own := []string{h.writes(reader)}
		h.passesAll()
		h.leaves(passed)
		meanwhile := h.losesTheHandover(reader, passed)
		h.fanout.readsOn()
		h.passesAll()
		h.fanout.readsNothing()
		below := h.writes(passed)
		s := h.session(reader)
		h.comesInSteps(time.Second, "the handover to go back", h.service, func() bool {
			s.asksForMail(native.SessionMailRequest{})()
			return h.lastEntry(passed).List.Handover != nil
		})
		got := h.handlesAPage(s)
		require.Equal(t, append([]string{first}, meanwhile...), got[passed])
		for range 3 {
			s.hasSaved(nil, h.service)
			h.service.clock.Advance(time.Minute)
		}
		h.fanout.readsOn()
		above := h.writes(passed)
		h.passesAll()
		rest := h.hears(reader)
		require.Equal(t, []string{below}, textsOf(rest.copies[passed]), "fan-out copies it below the handover, after the session has handled all before it")
		own = append(own, above)
		require.Equal(t, own, append(got[reader], textsOf(rest.copies[reader])...))
		h.handlesAPage(s)
		h.comesInSteps(time.Minute, "the old mailbox to be finished", h.service, func() bool {
			s.hasSaved(nil, h.service)
			return !slices.Contains(h.recordOf(reader).Unfinished, passed)
		})
	})
	t.Run("a slice that is taken below it stops the mail and not the session, until the stores are recovered", func(t *testing.T) {
		const stopped, reader = "ses_stopped", "ses_reader"
		h := startFullHub(t, stopped, reader)
		h.follows(stopped, reader)
		waits, kept := []string{h.writes(stopped)}, h.writes(reader)
		h.passesAll()
		h.leaves(stopped)
		right := h.lastNumber()
		meanwhile := h.losesTheHandover(reader, stopped)
		waits = append(waits, meanwhile...)
		h.fanout.stops()
		h.fanout = h.startsFanout("")
		var after string

		h.play("the mail stops and the session does not", func(t *testing.T) {
			require.Equal(t, h.logName(), h.fanout.notesALoss().Store)
			s := h.session(reader)
			h.comesBack(reader)
			after = h.writes(reader)
			waits = append(waits, h.writes(stopped))
			mail := s.comesToStand(h.service)
			h.service.clock.Advance(time.Minute)
			page := heard{copies: map[string][]native.SessionMailCopy{}}
			for _, copied := range s.hearsOfGaps(h.service).Copies {
				page.copies[copied.Session] = append(page.copies[copied.Session], copied)
			}
			require.Equal(t, h.bases[reader].ListSeq, *mail.ListSeq)
			require.False(t, mail.ListRead)
			require.Equal(t, []string{kept}, textsOf(page.copies[reader]))
			require.Equal(t, waits[:1], textsOf(page.copies[stopped]))
		})

		h.fanout.stops()
		h.recovers(bus.Stream, "log-b", right, h.storedAt(right))
		h.names(native.MailboxStream, "mail-b", true)

		h.play("the session tries again until fan-out has its new values", func(t *testing.T) {
			requireTryAgain(h.mailHub, h.session(reader).asksForMail(native.SessionMailRequest{})())
		})

		h.fanout = h.startsFanout("")

		h.play("then it hears of the gap and of each message that the log holds", func(t *testing.T) {
			h.passesAll()
			h.comesBack(reader)
			told := h.hears(reader)
			require.NotEmpty(t, told.first)
			require.Empty(t, told.untold)
			require.Equal(t, waits, textsOf(told.copies[stopped]))
			require.Equal(t, []string{kept, after}, textsOf(told.copies[reader]))
		})
	})
}

func (h *mailHub) storedAt(number uint64) time.Time {
	h.t.Helper()
	message, err := h.stored.GetMsg(bus.Stream, number)
	require.NoError(h.t, err)
	return message.Time
}

func (h *fullHub) losesTheHandover(reader, replaced string) (meanwhile []string) {
	h.t.Helper()
	kept := h.backup(bus.Stream)
	h.fanout.readsNothing()
	h.takesOver(reader, replaced)
	last := h.lastNumber()
	h.restores(kept, "")
	h.makesFanoutsReaders()
	for h.lastNumber() < last {
		meanwhile = append(meanwhile, h.writes(replaced))
	}
	return meanwhile
}

func (h *fullHub) writes(session string) (text string) {
	h.t.Helper()
	p := directTo(session)
	p.payload = "text " + newRequestID()
	h.logs(p)
	return p.payload
}

var textOfMail = regexp.MustCompile("text [0-9a-f]{32}")

func textsOf(copies []native.SessionMailCopy) (texts []string) {
	for _, copied := range copies {
		texts = append(texts, textOfMail.FindString(copied.Body))
	}
	return texts
}

func (h *fullHub) handlesAPage(s *mailSession) (texts map[string][]string) {
	h.t.Helper()
	texts, last := map[string][]string{}, map[string]native.SessionMailCopy{}
	page := s.hearsOfGaps(h.service)
	for _, copied := range page.Copies {
		texts[copied.Session] = append(texts[copied.Session], textsOf([]native.SessionMailCopy{copied})...)
		last[copied.Session] = copied
	}
	h.handles(s.id, last)
	s.hasSaved(page.Gaps, h.service)
	return texts
}

// TestTheOrdersOfTheHandoverModel plays the orders of the handover model that need both programs, each with fan-out's own loop.
func TestTheOrdersOfTheHandoverModel(t *testing.T) {
	t.Parallel()
	t.Run("the handovers of a log that is lost as a whole go back oldest first", func(t *testing.T) {
		const oldest, between, reader = "ses_c", "ses_b", "ses_a"
		h := startFullHub(t, oldest, between, reader)
		h.follows(oldest, between, reader)
		said := []string{h.writes(oldest)}
		h.leaves(oldest)
		h.takesOver(between, oldest)
		said = append(said, h.writes(oldest))
		h.leaves(between)
		h.takesOver(reader, between)
		said = append(said, h.writes(oldest))
		h.passesAll()
		h.stopsBoth()
		h.anew(bus.Stream, "log-b")
		h.writes(reader)
		missed := h.lastNumber()
		h.startsBoth("", runsAs{duties: true})
		h.session(reader).hearsOfGaps(h.service)
		require.Greater(t, h.lastEntry(reader).seq, missed)
		h.comesInSteps(100*time.Millisecond, "both handovers to go back", h.service, func() bool {
			return len(h.entries(oldest)) != 0 && len(h.entries(between)) != 0
		})
		require.Less(t, h.lastEntry(oldest).seq, h.lastEntry(between).seq)
		said = append(said, h.writes(oldest))
		h.passesAll()
		h.comesBack(reader)
		told := h.hears(reader)
		require.ElementsMatch(t, said, allTextsOf(told))
		require.Empty(t, told.untold)
		require.True(t, slices.ContainsFunc(told.gaps, func(gap native.SessionMailPageGap) bool {
			return gap.Kind == native.SessionMailGapKindLost && gap.Session == reader && gap.Since <= uint64(h.storedAt(missed).UnixMilli())
		}), "%+v", told.gaps)
	})
	t.Run("a session that wakes over its handover finds the mail that went on to its reader", func(t *testing.T) {
		const oldest, waking, ended = "ses_a", "ses_b", "ses_c"
		h := startFullHub(t, oldest, waking, ended)
		h.follows(oldest, waking, ended)
		h.leaves(oldest)
		h.takesOver(waking, oldest)
		h.passesAll()
		h.fanout.readsNothing()
		h.leaves(waking)
		h.takesOver(ended, waking)
		late := h.writes(oldest)
		h.session(ended).insists(native.SessionListStatusEnded, native.SessionListRequest{End: h.lastEntry(ended).List.ListID}, h.service)
		h.leaves(ended)
		h.comesBack(waking)
		h.fanout.readsOn()
		h.passesAll()
		told := h.hears(waking)
		require.Empty(t, allTextsOf(told))
		require.True(t, slices.ContainsFunc(told.gaps, func(gap native.SessionMailPageGap) bool {
			return gap.Kind == native.SessionMailGapKindWentTo && gap.To == ended
		}), "%+v", told.gaps)
		h.takesOver(waking, ended)
		later := h.writes(oldest)
		h.passesAll()
		told = h.hears(waking)
		require.Equal(t, []string{late}, textsOf(told.copies[ended]))
		require.Equal(t, []string{later}, textsOf(told.copies[waking]))
	})
	t.Run("the mail of a handover that lands after its reader was replaced comes to the next reader", func(t *testing.T) {
		const oldest, between, reader = "ses_a", "ses_c", "ses_d"
		h := startFullHub(t, oldest, between, reader)
		h.follows(oldest, between, reader)
		said := []string{h.writes(oldest)}
		h.passesAll()
		h.leaves(oldest)
		require.NoError(t, h.service.stop(t))
		request := startOn(h.bases[between])
		request.Replaces = []string{oldest}
		var answer func() listed
		_, held := h.standsStillBefore(native.SessionListPrefix+oldest, func() { answer = h.session(between).send(request, fullScope) })
		h.service = h.run(runsAs{duties: true})
		h.leaves(between)
		h.takesOver(reader, between)
		held.Release()
		answer()
		handover := testwait.Until(t, "the older handover to land", func() (logged, bool) {
			last := h.lastEntry(oldest)
			return last, last.List.Handover != nil
		})
		require.Equal(t, between, handover.List.Handover.To)
		require.Greater(t, handover.seq, h.lastEntry(between).seq)
		said = append(said, h.writes(oldest))
		h.passesAll()
		next := h.session(reader)
		h.comesInSteps(time.Second, "the mail to lead to the next reader", h.service, func() bool {
			next.beats(native.HeartbeatMailRequest{})
			return h.lastEntry(oldest).List.Handover.To == reader
		})
		later := h.writes(oldest)
		h.passesAll()
		told := h.hears(reader)
		require.Equal(t, said, textsOf(told.copies[oldest]))
		require.Equal(t, []string{later}, textsOf(told.copies[reader]))
	})
}

func allTextsOf(told heard) (texts []string) {
	for _, copies := range told.copies {
		texts = append(texts, textsOf(copies)...)
	}
	return texts
}
