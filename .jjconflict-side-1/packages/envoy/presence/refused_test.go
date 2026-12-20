package presence_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// Each operation refuses, before it sends anything, what names no one key or no record the codec
// takes: the operations are handed no JetStream client and no connection, so a read's request
// would panic and a write's would fail as an *Outage (nats.ErrInvalidConnection), never as the
// *Refused each row requires. StopIf refuses conditions whose instance id and instance_missing
// disagree, and conditions with no revision, whose delete would be a delete at any revision, or
// with no moment the process ended; ReadSession and StopIf refuse a session id that is no one
// subject token; and Write refuses a record of another session and one the codec refuses.
func TestEachOperationRefusesWhatNamesNoOneKeyBeforeAnyRequest(t *testing.T) {
	ctx := context.Background()
	ended := time.Now()
	for name, conditions := range map[string]presence.StopConditions{
		"an instance id that claims none":     {ClientInstanceID: "a1", InstanceMissing: true, Revision: 4, EndedAt: ended},
		"no instance id and no claim of none": {Revision: 4, EndedAt: ended},
		"no revision":                         {ClientInstanceID: "a1", EndedAt: ended},
		"no moment the process ended":         {ClientInstanceID: "a1", Revision: 4},
	} {
		t.Run("StopIf with "+name, func(t *testing.T) {
			_, err := presence.StopIf(ctx, nil, "ses_a", conditions)
			var refused *presence.Refused
			require.ErrorAs(t, err, &refused)
		})
	}
	t.Run("StopIf of a session id with a dot", func(t *testing.T) {
		_, err := presence.StopIf(ctx, nil, "ses.a", presence.StopConditions{ClientInstanceID: "a1", Revision: 4, EndedAt: ended})
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
	t.Run("ReadSession of a session id with a wildcard", func(t *testing.T) {
		_, err := presence.ReadSession(ctx, nil, "ses_*")
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
	record := native.Presence{SessionID: "ses_a", ClientInstanceID: "a1", Plugin: "@sjawhar/pi-envoy", PluginVersion: "0.42.0", Host: "devbox", Dir: "/work"}
	t.Run("Write of another session's record", func(t *testing.T) {
		_, err := presence.Write(ctx, nil, "ses_b", record)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
	t.Run("Write of a record the codec refuses", func(t *testing.T) {
		bad := record
		bad.Capabilities = []string{"Aside"}
		_, err := presence.Write(ctx, nil, "ses_a", bad)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
}
