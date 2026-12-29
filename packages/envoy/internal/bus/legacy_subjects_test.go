package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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
	}
	var public []string
	for _, subject := range info.Config.FilterSubjects {
		if !strings.HasPrefix(subject, contracts.PrivatePrefix) {
			public = append(public, subject)
		}
	}
	if !slices.Equal(public, want) {
		t.Fatalf("public filters = %q, want %q", public, want)
	}
	if !slices.Contains(info.Config.FilterSubjects, "private.*.notifications.dispatch.issue.INFRA-12.>") {
		t.Fatalf("filters = %q, want the followed issue's private legacy form", info.Config.FilterSubjects)
	}

	pull := pullSession(t, consumers, session)
	publishStored(t, owner, contracts.LegacyAgentSubject("ses_other"), "another session's, old form")
	publishStored(t, owner, contracts.AgentSubject("INFRA", "ses_other"), "another session's, new form")
	publishStored(t, owner, "private.INFRA.notifications.dispatch.issue.INFRA-13.comment.created", "another private issue")
	publishStored(t, owner, "private.INFRA.notifications.dispatch.record.INFRA.INFRA-12.plan.recorded", "a private record outside the followed issue family")
	var delivered []uint64
	for _, subject := range []string{
		contracts.LegacyAgentSubject(session),
		contracts.AgentSubject("PRIV", session),
		contracts.AgentSubject(contracts.NoProject, session),
		"notifications.dispatch.issue.INFRA-12.comment.created",
		contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created"),
		"private.INFRA.notifications.dispatch.issue.INFRA-12.comment.created",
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

func TestAWildcardProjectIssueTopicKeepsItsOneFilter(t *testing.T) {
	t.Parallel()
	const wildcard = "notifications.dispatch.issue.*.INFRA-12.>"
	wantWildcard := []string{wildcard, "private.*.notifications.dispatch.issue.*.INFRA-12.>"}
	if filters := SessionConsumerFilters(nil, []string{wildcard}); !slices.Equal(filters, wantWildcard) {
		t.Fatalf("filters of %s = %q, want %q", wildcard, filters, wantWildcard)
	}
	for _, row := range []struct {
		topic   string
		private string
	}{
		{"notifications.dispatch.issue.INFRA-12.>", "private.*.notifications.dispatch.issue.INFRA-12.>"},
		{"notifications.dispatch.issue.INFRA.INFRA-12.>", "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-12.>"},
	} {
		want := []string{"notifications.dispatch.issue.INFRA-12.>", "notifications.dispatch.issue.INFRA.INFRA-12.>", row.private}
		filters := SessionConsumerFilters(nil, []string{row.topic})
		if row.topic == "notifications.dispatch.issue.INFRA-12.>" {
			var public []string
			for _, subject := range filters {
				if !strings.HasPrefix(subject, contracts.PrivatePrefix) {
					public = append(public, subject)
				}
			}
			if !slices.Equal(public, want[:2]) || !slices.Contains(filters, row.private) {
				t.Fatalf("filters of %s = %q, want both public forms %q and %q", row.topic, filters, want[:2], row.private)
			}
		} else if !slices.Equal(filters, want) {
			t.Fatalf("filters of %s = %q, want %q", row.topic, filters, want)
		}
	}
}
