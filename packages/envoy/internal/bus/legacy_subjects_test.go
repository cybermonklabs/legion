package bus

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	}
	if !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("filters = %q, want %q", info.Config.FilterSubjects, want)
	}

	pull := pullSession(t, consumers, session)
	publishStored(t, owner, contracts.LegacyAgentSubject("ses_other"), "another session's, old form")
	publishStored(t, owner, contracts.AgentSubject("INFRA", "ses_other"), "another session's, new form")
	var delivered []uint64
	for _, subject := range []string{
		contracts.LegacyAgentSubject(session),
		contracts.AgentSubject("PRIV", session),
		contracts.AgentSubject(contracts.NoProject, session),
		"notifications.dispatch.issue.INFRA-12.comment.created",
		contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created"),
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
	pull := pullSession(t, consumers, session)
	old := publishStored(t, owner, "notifications.dispatch.issue.INFRA-12.issue.updated", "old form")
	if msg := next(t, pull); msg.StreamSeq != old {
		t.Fatalf("delivered %d on %s, want the old form's %d", msg.StreamSeq, msg.Subject, old)
	}
	own := publishStored(t, owner, contracts.LegacyAgentSubject(session), "old form, own")
	if msg := next(t, pull); msg.StreamSeq != own {
		t.Fatalf("delivered %d on %s, want the old own subject's %d", msg.StreamSeq, msg.Subject, own)
	}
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

func TestAWildcardProjectIssueTopicKeepsItsOneFilter(t *testing.T) {
	t.Parallel()
	const wildcard = "notifications.dispatch.issue.*.INFRA-12.>"
	if filters := SessionConsumerFilters(nil, []string{wildcard}); !slices.Equal(filters, []string{wildcard}) {
		t.Fatalf("filters of %s = %q, want the topic alone", wildcard, filters)
	}
	both := []string{"notifications.dispatch.issue.INFRA-12.>", "notifications.dispatch.issue.INFRA.INFRA-12.>"}
	for _, topic := range both {
		if filters := SessionConsumerFilters(nil, []string{topic}); !slices.Equal(filters, ReduceFilterSubjects(both)) {
			t.Fatalf("filters of %s = %q, want both forms %q", topic, filters, ReduceFilterSubjects(both))
		}
	}
}
