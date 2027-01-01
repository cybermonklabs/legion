//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

func TestStatedRightsMustFitTheSubject(t *testing.T) {
	const fresh, listed = "ses_a", "ses_b"
	h := startMailHub(t, fresh, listed)
	r := h.run(runsAs{})
	more := fullScope
	more.Projects = []string{"ALPHA", "BETA"}
	refuses := func(s *mailSession, request native.SessionListRequest) {
		t.Helper()
		got := s.send(request, more)()
		require.Nil(t, got.Result)
		require.Equal(t, native.SessionCallRefusalUnavailable, got.Refusal.Code)
		require.EqualValues(t, 60_000, got.Refusal.RetryAfterMs, "a quick repeat mends no fault of the library")
	}

	a, b := h.session(fresh), h.session(listed)
	whole := wholeAfter(native.SessionListResult{}, nil, ownTopic, publicTopic)
	whole.NewSession = true
	refuses(a, startOn(nil))
	refuses(a, whole)
	require.Empty(t, h.entries(fresh))
	require.Nil(t, h.value("list."+fresh))
	require.Nil(t, h.value("session."+fresh))
	present, err := presence.ReadSession(testnats.Context(t), h.js, fresh)
	require.NoError(t, err)
	require.Empty(t, present.Entries, "a sign-in that is refused leaves no presence")

	list := b.signIn(ownTopic)
	copied, record := h.value("list."+listed), h.value("session."+listed)
	for _, request := range []native.SessionListRequest{
		follows(&list.SessionListBase, publicTopic), leaves(&list.SessionListBase, ownTopic), startOn(&list.SessionListBase), {End: list.ListID},
	} {
		refuses(b, request)
	}
	require.Len(t, h.entries(listed), 1)
	require.Equal(t, copied, h.value("list."+listed))
	require.Equal(t, record, h.value("session."+listed))
	require.EqualValues(t, 6, r.metric(t, `envoy_catchup_calls_total{call="list",outcome="unavailable"}`))
	require.NotContains(t, r.logs.String(), "BETA", "no log line quotes the rights")

	require.Equal(t, []string{ownTopic, publicTopic}, b.ask(native.SessionListStatusStored, follows(&list.SessionListBase, publicTopic)).List.Topics)
}
