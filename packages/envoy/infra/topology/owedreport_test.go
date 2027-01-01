package topology

import (
	"testing"

	"github.com/stretchr/testify/require"

	reconcile "github.com/sjawhar/envoy/internal/topology"
)

const (
	notificationsHeld = `[{"store":"ENVOY_NOTIFICATIONS","reason":"topology hold"}]`
	mailboxesOwed     = `[{"store":"ENVOY_MAILBOXES","reason":"waiting for the auth service"}]`
	readerOwed        = `[{"store":"ENVOY_NOTIFICATIONS","consumer":"clickhouse-notifications","reason":"topology job"}]`
)

// A scheduled check passes a setting of a row that the last apply held, a setting that the check itself
// finds owed, and a missing store or consumer that the record owes. It fails on any other missing store,
// though the check finds it owed or its row was held. The breaks it catches are a page for
// ENVOY_MAILBOXES, which waits for the auth service, and none for a lost ENVOY_NOTIFICATIONS.
func TestAScheduledCheckPassesWhatTheRecordOwes(t *testing.T) {
	t.Parallel()
	missing := func(stream, consumer string) reconcile.Difference {
		return reconcile.Difference{Stream: stream, Consumer: consumer}
	}
	setting := func(stream, consumer string) reconcile.Difference {
		return reconcile.Difference{Stream: stream, Consumer: consumer, Field: "max_bytes", Declared: "2", Deployed: "1"}
	}
	for _, row := range []struct {
		name, owed string
		difference reconcile.Difference
		passes     bool
	}{
		{"a missing store that the record owes", mailboxesOwed, missing("ENVOY_MAILBOXES", ""), true},
		{"a missing consumer of that store", mailboxesOwed, missing("ENVOY_MAILBOXES", "reader"), true},
		{"a missing store that the record does not name", mailboxesOwed, missing("ENVOY_CI_EVENTS", ""), false},
		{"a missing store that only the check finds owed", `[]`,
			reconcile.Difference{Stream: "ENVOY_MAILBOXES", Owed: "waiting for the auth service", Owing: reconcile.OwedWithheld}, false},
		{"a missing store of a held row", notificationsHeld, missing("ENVOY_NOTIFICATIONS", ""), false},
		{"a missing store that the record owes a setting of",
			`[{"store":"ENVOY_NOTIFICATIONS","field":"subjects","reason":"waiting for the auth service"}]`, missing("ENVOY_NOTIFICATIONS", ""), false},
		{"a missing store that the record owes a consumer of", readerOwed, missing("ENVOY_NOTIFICATIONS", ""), false},
		{"a missing consumer that the record owes", readerOwed, missing("ENVOY_NOTIFICATIONS", "clickhouse-notifications"), true},
		{"a missing consumer that the record does not name", mailboxesOwed, missing("ENVOY_NOTIFICATIONS", "clickhouse-notifications"), false},
		{"a setting of a held row", notificationsHeld, setting("ENVOY_NOTIFICATIONS", ""), true},
		{"a setting of a held row's consumer", notificationsHeld, setting("ENVOY_NOTIFICATIONS", "clickhouse-notifications"), true},
		{"a setting of a reserved row with no hold", `[]`, setting("ENVOY_NOTIFICATIONS", ""), false},
		{"a setting of a row beside the held one", notificationsHeld, setting("ENVOY_CI_EVENTS", ""), false},
		{"a setting that the check finds owed", `[]`,
			reconcile.Difference{Stream: "ENVOY_CI_EVENTS", Field: "max_bytes", Declared: "1", Deployed: "2", Owed: "never lowered", Owing: reconcile.OwedSmaller}, true},
		{"a first limit that is too small for what the hub holds", `[]`,
			reconcile.Difference{Stream: "ENVOY_CI_EVENTS", Field: "max_bytes", Declared: "1", Deployed: "-1", Owed: "too small", Owing: reconcile.OwedFirstLimit}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			report, err := readOwedReport(row.owed)
			require.NoError(t, err)
			require.Equal(t, row.passes, report.passes(row.difference))
		})
	}
	for _, unread := range []string{"", "null", "owed", `{"store":"ENVOY_MAILBOXES"}`} {
		_, err := readOwedReport(unread)
		require.Error(t, err, "%q reads as a list that owes nothing", unread)
	}
}
