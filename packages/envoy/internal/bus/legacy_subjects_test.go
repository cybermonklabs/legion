package bus

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASessionConsumerFiltersOnBothFormsOfEachTopic(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_forms"
	legacyIssue := contracts.DispatchIssueTopicPrefix + "INFRA-12.>"
	if _, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session), legacyIssue}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	info, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	want := []string{
		"notifications.agent.*.ses_forms",
		"notifications.agent.ses_forms",
		"notifications.dispatch.agent.*.ses_forms",
		"notifications.dispatch.issue.INFRA-12.>",
		"notifications.dispatch.issue.INFRA.INFRA-12.>",
		"notifications.envoy.brokerwake.ses_forms",
		"notifications.envoy.notice.*.ses_forms",
		"notifications.github._._.merge_state.ses_forms.>",
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.>",
	}
	if !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("legacy follow filters = %q, want %q", info.Config.FilterSubjects, want)
	}

	pull := pullSession(t, consumers, session)
	publishStored(t, owner, contracts.LegacyAgentSubject("ses_other"), "another session's, old form")
	publishStored(t, owner, contracts.AgentSubject("INFRA", "ses_other"), "another session's, new form")
	publishStored(t, owner, "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-13.comment.created", "another private issue")
	publishStored(t, owner, "private.INFRA.notifications.dispatch.issue.INFRA-12.comment.created", "a private issue's event with no project before its key")
	publishStored(t, owner, "private.INFRA.notifications.dispatch.record.INFRA.INFRA-12.plan.recorded", "a private record outside the followed issue family")
	var delivered []uint64
	for _, subject := range []string{
		contracts.LegacyAgentSubject(session),
		contracts.AgentSubject("PRIV", session),
		contracts.AgentSubject(contracts.NoProject, session),
		"notifications.dispatch.issue.INFRA-12.comment.created",
		contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created"),
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.comment.created",
	} {
		delivered = append(delivered, publishStored(t, owner, subject, subject))
	}
	for _, seq := range delivered {
		if msg := next(t, pull); msg.StreamSeq != seq {
			t.Fatalf("delivered %d on %s, want %d", msg.StreamSeq, msg.Subject, seq)
		}
	}
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
	requireDeliveredOnce(t, consumers, session, uint64(len(delivered))+1)
}

func TestANewFormTopicTakesTheOldFormToo(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_new_form"
	follow := contracts.DispatchIssueSubject("INFRA", "INFRA-12", ">")
	if _, err := consumers.Ensure(ctx, session, []string{contracts.AgentSubject("INFRA", session), follow}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	info, err := consumers.Info(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"notifications.agent.*.ses_new_form",
		"notifications.agent.ses_new_form",
		"notifications.dispatch.agent.*.ses_new_form",
		"notifications.dispatch.issue.INFRA-12.>",
		"notifications.dispatch.issue.INFRA.INFRA-12.>",
		"notifications.envoy.brokerwake.ses_new_form",
		"notifications.envoy.notice.*.ses_new_form",
		"notifications.github._._.merge_state.ses_new_form.>",
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.>",
	}
	if !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("canonical follow filters = %q, want %q", info.Config.FilterSubjects, want)
	}
	pull := pullSession(t, consumers, session)
	publishStored(t, owner, "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-13.issue.updated", "another private issue")
	publishStored(t, owner, contracts.AgentSubject("INFRA", "ses_other"), "another session")
	private := publishStored(t, owner, "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.workflow.task.dependency_changed", "private wake")
	if msg := next(t, pull); msg.StreamSeq != private {
		t.Fatalf("delivered %d on %s, want the private wake %d", msg.StreamSeq, msg.Subject, private)
	}
	publishStored(t, owner, "private.INFRA.notifications.dispatch.issue.INFRA-12.issue.updated", "a private issue's event with no project before its key")
	old := publishStored(t, owner, "notifications.dispatch.issue.INFRA-12.issue.updated", "old form")
	if msg := next(t, pull); msg.StreamSeq != old {
		t.Fatalf("delivered %d on %s, want the old form's %d", msg.StreamSeq, msg.Subject, old)
	}
	own := publishStored(t, owner, contracts.LegacyAgentSubject(session), "old form, own")
	if msg := next(t, pull); msg.StreamSeq != own {
		t.Fatalf("delivered %d on %s, want the old own subject's %d", msg.StreamSeq, msg.Subject, own)
	}
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
	requireDeliveredOnce(t, consumers, session, 4)
}

func TestAConsumerStartsAtTheFirstMessageOfItsOwnAgentSubjectInEitherForm(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_first_new_form"
	publishStored(t, owner, "notifications.github.o.r.push", "before the session")
	first := publishStored(t, owner, contracts.AgentSubject("PRIV", session), "sent in the new form before the session registered")
	publishStored(t, owner, contracts.LegacyAgentSubject(session), "sent in the old form after it")
	start, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !start.Created || start.StartSeq != first {
		t.Fatalf("Ensure = %+v, want created at the new-form message %d", start, first)
	}
}

func TestAConsumerHoldsAMessageStoredAfterItsSubjectWasFoundEmpty(t *testing.T) {
	t.Parallel()
	owner, _ := sessionConsumersOnStream(t)
	const session = "ses_stored_meanwhile"
	own := SessionOwnSubjects(session)
	publishStored(t, owner, "notifications.github.o.r.push", "before the session")
	var mu sync.Mutex
	var asked []string
	var stored uint64
	relay := testnats.StartPublishRewriteRelayOn(t, owner.Connection().ConnectedUrl(), streamInfoSubject, func(data []byte) ([]byte, error) {
		var request struct {
			Filter string `json:"subjects_filter"`
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &request); err != nil {
				return nil, err
			}
		}
		if !slices.Contains(own, request.Filter) {
			return data, nil
		}
		mu.Lock()
		defer mu.Unlock()
		if asked = append(asked, request.Filter); len(asked) == 2 {
			ack, err := owner.JS().Publish(own[0], []byte("stored after the empty answer"))
			if err != nil {
				return nil, err
			}
			stored = ack.Sequence
		}
		return data, nil
	})
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	start, err := consumers.Ensure(testwait.Context(t), session, own[:1], 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(asked, own) {
		t.Errorf("the first registration asked the stream about %q, want each of the session's own subjects once, %q", asked, own)
	}
	if !start.Created || start.StartSeq > stored {
		t.Fatalf("Ensure = %+v, want created at or before the message %d stored after its subject was found empty", start, stored)
	}
	if msg := next(t, pullSession(t, consumers, session)); msg.StreamSeq != stored {
		t.Errorf("delivered %d, want %d", msg.StreamSeq, stored)
	}
}

func TestAWildcardProjectIssueTopicKeepsItsOneFilter(t *testing.T) {
	t.Parallel()
	const wildcard = "notifications.dispatch.issue.*.INFRA-12.>"
	wantWildcard := []string{wildcard, "private.*.notifications.dispatch.issue.*.INFRA-12.>"}
	if filters := SessionConsumerFilters(nil, []string{wildcard}); !slices.Equal(filters, wantWildcard) {
		t.Fatalf("filters of %s = %q, want %q", wildcard, filters, wantWildcard)
	}
	want := []string{
		"notifications.dispatch.issue.INFRA-12.>",
		"notifications.dispatch.issue.INFRA.INFRA-12.>",
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.>",
	}
	for _, follows := range [][]string{
		{"notifications.dispatch.issue.INFRA-12.>"},
		{"notifications.dispatch.issue.INFRA.INFRA-12.>"},
		{"notifications.dispatch.issue.INFRA.INFRA-12.>", "notifications.dispatch.issue.INFRA-12.>"},
	} {
		if filters := SessionConsumerFilters(nil, follows); !slices.Equal(filters, want) {
			t.Fatalf("filters of %q = %q, want %q", follows, filters, want)
		}
	}
}

const (
	commentsOfAnIssueFollow = "notifications.dispatch.issue.INFRA-12.comment.>"
	createdOnAnIssueFollow  = "notifications.dispatch.issue.*.INFRA-12.*.created"
)

func TestFollowsWhosePrivateFormsOverlapInPartKeepThemApart(t *testing.T) {
	t.Parallel()
	for _, follows := range [][]string{
		{commentsOfAnIssueFollow, createdOnAnIssueFollow},
		{createdOnAnIssueFollow, commentsOfAnIssueFollow},
	} {
		want := []ReducedSessionFilter{
			{Subject: "notifications.dispatch.issue.>", Fed: follows},
			{Subject: "private.*.notifications.dispatch.issue.*.INFRA-12.*.created", Fed: []string{createdOnAnIssueFollow}},
			{Subject: "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.comment.>", Fed: []string{commentsOfAnIssueFollow}},
		}
		if got := SessionConsumerReduction(nil, follows); !equalReductions(got, want) {
			t.Fatalf("reduction of %q = %q, want %q", follows, got, want)
		}
		filters := SessionConsumerFilters(nil, follows)
		if !slices.EqualFunc(filters, want, func(filter string, reduced ReducedSessionFilter) bool { return filter == reduced.Subject }) {
			t.Fatalf("filters of %q = %q, want the subjects of %q", follows, filters, want)
		}
	}
}

func equalReductions(a, b []ReducedSessionFilter) bool {
	return slices.EqualFunc(a, b, func(a, b ReducedSessionFilter) bool {
		return a.Subject == b.Subject && slices.Equal(a.Fed, b.Fed)
	})
}

func TestAPrivateEventTwoFiltersTakeIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_private_overlap"
	follows := []string{contracts.LegacyAgentSubject(session), commentsOfAnIssueFollow}
	if _, err := consumers.Ensure(ctx, session, follows, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := consumers.UpdateFilter(ctx, session, append(follows, createdOnAnIssueFollow)); err != nil {
		t.Fatalf("update the consumer to filters that overlap in part: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)

	pull := pullSession(t, consumers, session)
	for _, subject := range []string{
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.issue.updated",
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-13.comment.created",
		"private.OTHER.notifications.dispatch.issue.OTHER.OTHER-1.issue.created",
		"private.INFRA.notifications.dispatch.issue.INFRA-12.comment.edited",
		"private.INFRA.notifications.dispatch.record.INFRA.INFRA-12.plan.recorded",
		contracts.LegacyAgentSubject("ses_other"),
	} {
		publishStored(t, owner, subject, "outside both follows")
	}
	var delivered []uint64
	for _, subject := range []string{
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.comment.edited",
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.issue.created",
		"private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.comment.created",
	} {
		delivered = append(delivered, publishStored(t, owner, subject, subject))
	}
	for _, seq := range delivered {
		if msg := next(t, pull); msg.StreamSeq != seq {
			t.Fatalf("delivered %d on %s, want %d", msg.StreamSeq, msg.Subject, seq)
		}
	}
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
	requireDeliveredOnce(t, consumers, session, uint64(len(delivered))+1)
}

func TestASessionsUnreadProjectAndDocumentEventsKeepTheirOrderAcrossAChangeOfVisibility(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const (
		session  = "ses_visibility_order"
		project  = "notifications.dispatch.project.INFRA.project.updated"
		document = "notifications.dispatch.document.INFRA.design.artifact.version"
	)
	follows := []string{contracts.LegacyAgentSubject(session), "notifications.dispatch.project.INFRA.>", "notifications.dispatch.document.INFRA.design.>"}
	if _, err := consumers.Ensure(ctx, session, follows, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var stored []uint64
	for _, subject := range []string{project, document, "private.INFRA." + project, "private.INFRA." + document, project, document} {
		stored = append(stored, publishStored(t, owner, subject, subject))
	}
	for _, subject := range []string{
		"private.OTHER.notifications.dispatch.project.OTHER.project.updated",
		"private.INFRA.notifications.dispatch.document.INFRA.other.artifact.version",
	} {
		publishStored(t, owner, subject, "outside both follows")
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	pull := pullSession(t, consumers, session)
	for _, seq := range stored {
		if msg := next(t, pull); msg.StreamSeq != seq {
			t.Fatalf("delivered %d on %s, want %d", msg.StreamSeq, msg.Subject, seq)
		}
	}
	requireMarkerNext(t, owner, pull, contracts.LegacyAgentSubject(session))
	requireDeliveredOnce(t, consumers, session, uint64(len(stored))+1)
}
