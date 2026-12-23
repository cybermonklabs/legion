package contracts

import "testing"

// A per-session form names its session only when it is well formed, and every subject under one of
// the four prefixes, well formed or not, is under a form's prefix: the rows of the shared fixture,
// which the TypeScript perSessionForm and underPerSessionFormPrefix run too.
func TestPerSessionFormOfReadsEachSubjectAsTheSharedFixtureDoes(t *testing.T) {
	t.Parallel()
	for _, row := range readSubjectProjectFixture(t).PerSessionForm {
		if got := UnderPerSessionFormPrefix(row.Subject); got != row.Prefix {
			t.Errorf("UnderPerSessionFormPrefix(%q) = %t, want %t", row.Subject, got, row.Prefix)
		}
		want := PerSessionForm{Kind: row.Kind, Session: row.Session}
		if got, ok := PerSessionFormOf(row.Subject); ok != (row.Kind != "") || got != want {
			t.Errorf("PerSessionFormOf(%q) = %+v, %t; want %+v, %t", row.Subject, got, ok, want, row.Kind != "")
		}
	}
}

// A recorded destination names a session on the three agent forms and on Dispatch's form, and its
// key is that session's agent subject in the old form whichever form recorded it. A task
// subagent's subject, a wildcard, a malformed form, another per-session form, an owner topic and
// a role topic name none.
func TestAddressedSessionNamesTheSessionOfARecordedDestination(t *testing.T) {
	t.Parallel()
	cases := []struct {
		subject string
		session string
	}{
		{"notifications.agent.ses_a", "ses_a"},
		{"notifications.agent.PRIV.ses_a", "ses_a"},
		{"notifications.agent._.ses_a", "ses_a"},
		{"notifications.dispatch.agent.PRIV.ses_a", "ses_a"},
		{"notifications.dispatch.agent._.ses_a", "ses_a"},
		{"notifications.agent.subagent~c2VzX2E~worker", ""},
		{"notifications.agent.PRIV.subagent~c2VzX2E~worker", ""},
		{"notifications.agent.subagent~bad", ""},
		{"notifications.agent.*", ""},
		{"notifications.agent.*.ses_a", ""},
		{"notifications.agent.", ""},
		{"notifications.agent.priv.ses_a", ""},
		{"notifications.agent.PRIV.ses_a.x", ""},
		{"notifications.dispatch.agent.PRIV", ""},
		{"notifications.dispatch.agent.priv.ses_a", ""},
		{"notifications.dispatch.agent.PRIV.ses_a.x", ""},
		{"notifications.dispatch.agent.*.ses_a", ""},
		{"notifications.envoy.notice.PRIV.ses_a", ""},
		{"notifications.envoy.brokerwake.ses_a", ""},
		{"notifications.github._._.merge_state.ses_a.acme.widgets.7", ""},
		{"notifications.dispatch.issue.PRIV.PRIV-1.comment.created", ""},
		{"notifications.role.PRIV.lead-reviewer", ""},
	}
	for _, c := range cases {
		session, ok := AddressedSession(c.subject)
		if session != c.session || ok != (c.session != "") {
			t.Errorf("AddressedSession(%q) = %q, %t; want %q, %t", c.subject, session, ok, c.session, c.session != "")
		}
		key, ok := AddressedSessionKey(c.subject)
		if want := LegacyAgentSubject(c.session); (c.session != "" && (key != want || !ok)) || (c.session == "" && (key != "" || ok)) {
			t.Errorf("AddressedSessionKey(%q) = %q, %t; want the key of session %q", c.subject, key, ok, c.session)
		}
	}
}
