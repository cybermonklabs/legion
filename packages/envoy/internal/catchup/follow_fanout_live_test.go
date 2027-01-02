//go:build natslive

package catchup_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestAFollowBringsEachMessageAfterItsAnswer follows and leaves one topic while its messages arrive, with fan-out's own loop.
func TestAFollowBringsEachMessageAfterItsAnswer(t *testing.T) {
	const session, issue = "ses_a", "ALPHA-7"
	h := startFullHub(t, session)
	h.follows(session)
	program := h.session(session)
	var wants, either []string
	changes := func(change func(*native.SessionListBase, ...string) native.SessionListRequest) {
		t.Helper()
		testwait.Until(t, "the list to change", func() (listed, bool) {
			answer := program.send(change(h.bases[session], otherTopic), fullScope)
			either = append(either, h.tells(issue))
			got := answer()
			if got.Refusal != nil {
				h.service.clock.Advance(time.Second)
				return got, false
			}
			require.Equal(t, native.SessionListStatusStored, got.Result.Status)
			h.bases[session] = baseOf(got.Result.List)
			return got, true
		})
	}
	var followed *native.SessionListBase
	for range 8 {
		changes(follows)
		followed = h.bases[session]
		wants = append(wants, h.tells(issue), h.tells(issue))
		changes(leaves)
		h.tells(issue)
	}
	late := program.insists(native.SessionListStatusChanged, follows(followed, otherTopic), h.service)
	require.Equal(t, []string{h.topicOf(session)}, late.List.Topics)
	h.tells(issue)
	wants = append(wants, h.writes(session))

	h.passesAll()
	told := h.hears(session)
	require.Empty(t, told.gaps)
	came := slices.DeleteFunc(textsOf(told.copies[session]), func(text string) bool { return slices.Contains(either, text) })
	require.Equal(t, wants, came, "a message that was on its way with a request may come or not")
}

// TestAProgramGetsTheMailOfItsPublicTopicAlone counts what fan-out's own loop stores for a program, since a page would also hold back what should not be there.
func TestAProgramGetsTheMailOfItsPublicTopicAlone(t *testing.T) {
	const session, other, privateTopic = "ses_a", "ses_b", "notifications.dispatch.issue.GAMMA.>"
	h := startFullHub(t, session, other)
	h.private("GAMMA")
	h.service.knowsList(t, visible.ListWhole, "GAMMA")
	ofNoProject := ofAFullMember
	ofNoProject.Projects = nil
	program, othersMail := h.session(session).with(ofNoProject), contracts.LegacyAgentSubject(other)
	h.startsAs(program)
	stored := program.insists(native.SessionListStatusStored, follows(h.bases[session], publicTopic, privateTopic, othersMail), h.service)
	require.ElementsMatch(t, []native.SessionTopicRefusal{
		{Topic: privateTopic, Reason: native.SessionTopicReasonPrivateProject},
		{Topic: othersMail, Reason: native.SessionTopicReasonNameOfAnotherSession},
	}, stored.Refused)
	require.ElementsMatch(t, []string{h.topicOf(session), publicTopic}, stored.List.Topics)
	tellsAll := func() (public string) {
		t.Helper()
		public = h.tells("BETA-7")
		h.tells("GAMMA-7")
		h.writes(other)
		return public
	}
	stood := h.lastCopy()
	first := tellsAll()
	h.passesAll()
	h.requireAPage(program, map[string][]string{session: {first}})
	require.Equal(t, stood+1, h.lastCopy(), "neither refused topic brings a copy")

	h.private("BETA")
	h.service.knowsList(t, visible.ListWhole, "BETA", "GAMMA")
	require.Equal(t, map[string][]string{native.SessionTopicReasonPrivateProject: {publicTopic}}, program.comesToStand(h.service).TakenOff)
	tellsAll()
	own := h.writes(session)
	h.passesAll()
	h.requireAPage(program, map[string][]string{session: {own}})
	require.Equal(t, stood+2, h.lastCopy(), "the closed topic brings no copy any more")
}
