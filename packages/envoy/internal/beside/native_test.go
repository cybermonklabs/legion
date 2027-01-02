package beside

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/stretchr/testify/require"
)

func unchanged(*pod) {}

func (p *pod) says(t *testing.T, path string, body map[string]any) map[string]any {
	t.Helper()
	var said map[string]any
	require.Equal(t, http.StatusOK, p.ask(t, http.MethodPost, path, body, &said), "%v", said)
	return said
}

func (p *pod) awaitRegistered(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the agent to be registered", func() bool { return p.registered(t).SessionID == hubSession })
}

func (p *pod) throughListener(t *testing.T, e listenerwire.Envelope) {
	t.Helper()
	js, err := testnats.Connect(t, p.server.NATSURL()).JetStream()
	require.NoError(t, err)
	raw, err := json.Marshal(e)
	require.NoError(t, err)
	_, err = js.Publish(e.Topic, raw)
	require.NoError(t, err)
}

func toThisSession(id, text string) listenerwire.Envelope {
	return sentTo("notifications.agent."+hubSession, id, text)
}

func TestTheNativePathBringsTheMailWithoutTheListener(t *testing.T) {
	t.Parallel()
	p, h := startNativePod(t, "", unchanged)
	present := h.awaitPresent(t)
	require.Equal(t, "INFRA-12 implementer", present.Title)
	require.Equal(t, "/work", present.Dir)
	require.Equal(t, abilities, present.Capabilities)

	h.brings(t, toThisSession("m1", "one"))
	p.awaitWaiting(t, 1)
	require.Zero(t, h.mail.Handled(), "the message is confirmed, and no conversation has it")
	p.save()
	h.awaitHandled(t, 1)
	h.brings(t, toThisSession("m2", "two"))
	p.awaitWaiting(t, 1)
	p.save()
	h.awaitHandled(t, 2)
	saved, waiting := p.texts()
	require.Equal(t, []string{"one", "two"}, saved)
	require.Empty(t, waiting)
	require.True(t, p.described(t).Connected)
}

func TestAMessageWhoseReceiptIsLostIsNotGivenAgainAfterARestart(t *testing.T) {
	t.Parallel()
	p, h := startNativePod(t, "", unchanged)
	h.says(func(h *nativeHub) { h.deaf = native.SessionCallVerbReceipt })
	h.brings(t, toThisSession("m1", "one"))
	p.awaitWaiting(t, 1)
	p.save()
	testwait.Eventually(t, "the program to confirm the message in vain", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.missed > 0
	})
	p.killProgram(t)
	require.Zero(t, h.mail.Handled())
	h.says(func(h *nativeHub) { h.deaf = "" })
	p.startProgram(t)
	h.awaitHandled(t, 1)
	require.Equal(t, 1, p.sentToTheLauncher("m1"), "the launcher got the message again")
}

func TestAMessageOfTheListenerIsNotGivenAgainByTheMailbox(t *testing.T) {
	t.Parallel()
	p, h := startMovingPod(t, pathLegacy, time.Hour)
	p.awaitRegistered(t)
	p.throughListener(t, toThisSession("m1", "one"))
	p.awaitWaiting(t, 1)
	p.save()
	p.awaitConfirmed(t)
	p.killProgram(t)

	h.says(func(h *nativeHub) { h.path = pathNative })
	h.brings(t, toThisSession("m1", "one"))
	h.brings(t, toThisSession("m2", "two"))
	p.startProgram(t)
	p.awaitWaiting(t, 1)
	p.save()
	h.awaitHandled(t, 2)
	saved, _ := p.texts()
	require.Equal(t, []string{"one", "two"}, saved)
	require.Equal(t, 1, p.sentToTheLauncher("m1"), "the launcher got the message again")
}

func TestAnErrandOfTheNativePathIsDoneOnceBesideTheConversation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, words, delivery, answer string }{
		{"a side question", "Which branch is this?", "btw", "It is clean."},
		{"a command", "!git status", "steer", "On branch main"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := &dispatched{}
			p, h := startNativePod(t, "", func(p *pod) {
				p.dispatch.Config.Handler = dispatch
				p.forks = true
				p.shell = func() (any, *acp.RequestError) {
					return legionacp.ShellResult{Output: "On branch main\n", ExitCode: new(0), Ended: legionacp.ShellExit}, nil
				}
			})
			require.Contains(t, h.awaitPresent(t).Capabilities, "btw")
			errand := forHub(changed(t, fromPerson(t, "d1", "ana@example.com", row.words), asDelivery(row.delivery)))
			h.brings(t, errand)
			h.awaitHandled(t, 1)
			require.Len(t, dispatch.wrote(), 1)
			require.Contains(t, dispatch.wrote()[0], row.answer)
			require.Zero(t, p.sentToTheLauncher("d1"), "the errand went into the conversation")

			p.killProgram(t)
			h.brings(t, errand)
			p.startProgram(t)
			h.awaitHandled(t, 2)
			require.Len(t, dispatch.wrote(), 1, "the sender heard the answer again")
			p.mu.Lock()
			defer p.mu.Unlock()
			require.Equal(t, 1, len(p.questions)+len(p.runs))
		})
	}
}

func TestDispatchHearsThatTheConversationHasAPersonsMessageOfTheNativePath(t *testing.T) {
	t.Parallel()
	dispatch := &dispatched{}
	p, h := startNativePod(t, "", func(p *pod) { p.dispatch.Config.Handler = dispatch })
	h.brings(t, forHub(changed(t, fromPerson(t, "d1", "ana@example.com", "Please start."), asDelivery("steer"))))
	p.awaitWaiting(t, 1)
	require.Empty(t, dispatch.all(), "Dispatch hears of a message that the conversation does not have")
	p.save()
	h.awaitHandled(t, 1)
	require.Len(t, dispatch.all(), 1)
	require.Regexp(t, `^PUT /api/v2/messages/d1/deliveries/\d+/state .*"state":"saved"`, dispatch.all()[0])
}

func TestTheAgentHearsThatAMessageCanBeARepeat(t *testing.T) {
	t.Parallel()
	for word, line := range map[string]string{
		native.SessionHandledElsewhereNo: "", native.SessionHandledElsewhereMaybe: mayBeARepeat, native.SessionHandledElsewhereYes: handledElsewhere,
	} {
		t.Run("handled elsewhere="+word, func(t *testing.T) {
			t.Parallel()
			p, h := startNativePod(t, "", unchanged)
			p.killProgram(t)
			h.says(func(h *nativeHub) { h.word = word })
			h.brings(t, toThisSession("m1", "one"))
			p.startProgram(t)
			p.awaitWaiting(t, 1)
			_, waiting := p.texts()
			require.Equal(t, []string{"one"}, waiting)
			require.Equal(t, line, p.lineAfter("m1"))
		})
	}
}

func TestTheProgramFollowsThePathWhileItRuns(t *testing.T) {
	t.Parallel()
	const before, between = "notifications.team.before", "notifications.team.between"
	p, h := startMovingPod(t, pathLegacy, 16*time.Second)
	p.awaitRegistered(t)
	p.says(t, "/subscribe", map[string]any{"topics": []string{before}})
	p.throughListener(t, toThisSession("m1", "one"))
	p.awaitWaiting(t, 1)

	h.says(func(h *nativeHub) { h.path = pathNative })
	h.awaitPresent(t)
	registered, asked := p.registered(t).LastSeen, p.asksOfTheListener.Load()
	h.brings(t, toThisSession("m1", "one"))
	h.brings(t, toThisSession("m2", "two"))
	p.awaitWaiting(t, 2)
	p.save()
	h.awaitHandled(t, 2)
	testwait.Eventually(t, "the topic of before to be followed on the native path", func() bool { return slices.Contains(h.mail.Topics(), before) })
	p.says(t, "/subscribe", map[string]any{"topics": []string{between}})
	require.Contains(t, h.mail.Topics(), between)
	require.Equal(t, asked, p.asksOfTheListener.Load(), "the program asks the listener while the mail comes on the native path")

	h.says(func(h *nativeHub) { h.path = pathLegacy })
	testwait.Eventually(t, "the program to be registered at the listener again", func() bool { return p.registered(t).LastSeen > registered })
	h.awaitGone(t)
	require.Subset(t, p.registered(t).Topics, []string{before, between})
	p.throughListener(t, toThisSession("m3", "three"))
	p.awaitWaiting(t, 1)
	p.save()
	p.awaitConfirmed(t)
	saved, waiting := p.texts()
	require.Equal(t, []string{"one", "two", "three"}, saved)
	require.Empty(t, waiting)
}

func TestTheRoleIsLostToAnotherSessionAndTakenBack(t *testing.T) {
	t.Parallel()
	p, h := startNativePod(t, legionsRole, unchanged)
	h.awaitHolder(t, legionsRole)
	first := h.tellRole(t, "r1", "for the role")
	p.awaitWaiting(t, 1)
	p.save()
	h.awaitRoleRead(t)
	require.Equal(t, legionsRole, p.described(t).Role)

	givesBack := h.anotherTakes(t, legionsRole)
	testwait.Eventually(t, "the program to say that it has no role", func() bool { return p.described(t).Role == "" })
	second := h.tellRole(t, "r2", "for the other holder")
	givesBack()
	h.awaitHolder(t, legionsRole)
	testwait.Eventually(t, "the message for the other holder to come to the agent", func() bool { return p.sentToTheLauncher(second) > 0 })
	p.save()
	h.awaitRoleRead(t)
	testwait.Eventually(t, "the program to say that it has its role", func() bool { return p.described(t).Role == legionsRole })
	require.Positive(t, p.sentToTheLauncher(first))
	require.Empty(t, p.lineAfter(first))
	require.Equal(t, mayBeARepeat, p.lineAfter(second), "the other holder can have handled this message")
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Equal(t, []string{first, second}, slices.DeleteFunc(slices.Clone(p.conversation), func(id string) bool { return id != first && id != second }))
}

func TestTheAgentTakesARoleFromAnotherSession(t *testing.T) {
	t.Parallel()
	const reviewer = "infra-reviewer"
	p, h := startNativePod(t, "", unchanged)
	h.anotherTakes(t, reviewer)
	p.says(t, "/role", map[string]any{"role": reviewer})
	lease := h.lease(t, reviewer)
	require.NotNil(t, lease.Holder)
	require.Equal(t, hubSession, lease.Holder.Session)
	require.Equal(t, reviewer, p.described(t).Role)
}

func TestTheTopicsComeBackWhereTheServiceLostThem(t *testing.T) {
	t.Parallel()
	const kept, ended, refused = "notifications.team.kept", "notifications.team.ended", "notifications.team.refused"
	p, h := startNativePod(t, "", unchanged)
	h.mail.Refuses(refused, native.SessionTopicReasonNotATopic)
	p.says(t, "/subscribe", map[string]any{"topics": []string{kept, ended}})
	p.says(t, "/unsubscribe", map[string]any{"topics": []string{ended}})
	require.Equal(t, []string{kept}, h.mail.Topics())
	said := p.says(t, "/subscribe", map[string]any{"topics": []string{refused}})
	require.Contains(t, mustJSON(t, said["refused"]), refused)

	p.killProgram(t)
	h.mail.LosesList("7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c", time.Now().Add(-time.Hour))
	p.startProgram(t)
	testwait.Eventually(t, "the service to have the topics again", func() bool { return slices.Equal(h.mail.Topics(), []string{kept}) })
	require.Equal(t, []followed{{kept, "both"}}, p.described(t).Topics)
	p.awaitWaiting(t, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Contains(t, p.hub.texts[p.waiting[0]], "This session follows them again from now on: "+kept)
}

func TestAnOrderlyEndGivesTheRoleBackAndTheNextProgramTakesIt(t *testing.T) {
	t.Parallel()
	p, h := startNativePod(t, legionsRole, unchanged)
	first := h.awaitHolder(t, legionsRole)
	process := h.awaitPresent(t).ClientInstanceID
	p.end(acp.StopReasonEndTurn)
	p.admits(false)
	require.Zero(t, p.leaves(t), "%s", p.program.Output.String())
	require.Equal(t, process, h.awaitGone(t))
	require.Nil(t, h.lease(t, legionsRole).Holder)
	h.tellRole(t, "r1", "for the role")
	h.brings(t, toThisSession("m1", "for the session"))

	p.admits(true)
	p.resumed = true
	p.startProgram(t)
	again := h.awaitHolder(t, legionsRole)
	require.Greater(t, again.Epoch, first.Epoch)
	require.Equal(t, process, again.Holder.Process)
	p.awaitWaiting(t, 2)
	p.save()
	h.awaitRoleRead(t)
	h.awaitHandled(t, 1)
	saved, _ := p.texts()
	require.ElementsMatch(t, []string{"for the role", "for the session"}, saved)
}

func TestAKilledProgramsRoleStaysWithTheNext(t *testing.T) {
	t.Parallel()
	p, h := startNativePod(t, legionsRole, unchanged)
	first := h.awaitHolder(t, legionsRole)
	h.tellRole(t, "r1", "before")
	p.awaitWaiting(t, 1)
	p.killProgram(t)
	h.tellRole(t, "r2", "while nobody runs")
	p.startProgram(t)
	p.awaitWaiting(t, 2)
	again := h.awaitHolder(t, legionsRole)
	require.Equal(t, first.Epoch, again.Epoch)
	require.Equal(t, first.Holder.Process, again.Holder.Process)
	p.save()
	h.awaitRoleRead(t)
	saved, _ := p.texts()
	require.Equal(t, []string{"before", "while nobody runs"}, saved)
}

func TestDispatchViewsTheAgentOverTheNativeServers(t *testing.T) {
	t.Parallel()
	_, h := startNativePod(t, "", func(p *pod) { p.viewed = true })
	testwait.Eventually(t, "the session to be present with the ability acp", func() bool { return slices.Contains(h.awaitPresent(t).Capabilities, "acp") })
	view(t, testnats.Connect(t, h.url))
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return string(raw)
}
