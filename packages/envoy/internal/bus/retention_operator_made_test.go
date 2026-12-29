package bus

import (
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// With StreamsOperatorMadeEnvVar set, the retention switch sends no stream update: a listener that
// takes its retention steps on (HoldRetention), asking for interest retention
// (ENVOY_NOTIFICATIONS_RETENTION=interest, WithInterestRetention), over the stream this build's
// session listener made at limits retention, makes its retention durable, a consumer, and leaves
// the stream at limits retention. The control is the same start with the variable unset, which
// switches the stream to interest retention with one update.
func TestARetentionSwitchSendsNoUpdateWhenStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	unset := func(string) (string, bool) { return "", false }
	for _, row := range []struct {
		name        string
		environment func(string) (string, bool)
		updates     []string
		retention   nats.RetentionPolicy
	}{
		{"with the variable set", operatorMadeEnvironment, nil, nats.LimitsPolicy},
		{"with the variable unset", unset, []string{"$JS.API.STREAM.UPDATE." + Stream}, nats.InterestPolicy},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			maker, err := ConnectOwningStream([]string{uri}, answered(t, WithEnvironment(unset))...)
			if err != nil {
				t.Fatalf("the session listener's start: %v", err)
			}
			maker.Close()
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if info := readStream(t, js, Stream); info.Config.Retention != nats.LimitsPolicy {
				t.Fatalf("the session listener made %s at %s retention, want limits", Stream, info.Config.Retention)
			}
			writes := testnats.WatchStreamWrites(t, uri)

			client, err := ConnectOwningStream([]string{uri}, answered(t, WithEnvironment(row.environment), WithInterestRetention(true))...)
			if err != nil {
				t.Fatalf("the listener's start: %v", err)
			}
			t.Cleanup(client.Close)
			client.HoldRetention()
			if got := writes.Take(t); !slices.Equal(got, row.updates) {
				t.Fatalf("the start and its retention steps asked for the stream writes %v, want %v", got, row.updates)
			}
			if _, err := js.ConsumerInfo(Stream, RetentionDurable); err != nil {
				t.Fatalf("the retention durable %s after the retention steps: %v", RetentionDurable, err)
			}
			if got := readStream(t, js, Stream).Config.Retention; got != row.retention {
				t.Fatalf("after the retention steps %s runs %s retention, want %s", Stream, got, row.retention)
			}
		})
	}
}

// With StreamsOperatorMadeEnvVar set, a start that asks for message expiry
// (ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true, WithStreamMessageTTL) over the stream this build's
// session listener made without it sends no stream update and leaves the stream without it. The
// control is the same start with the variable unset, which turns expiry on with one update.
func TestAMessageExpiryRequestSendsNoUpdateWhenStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	unset := func(string) (string, bool) { return "", false }
	for _, row := range []struct {
		name        string
		environment func(string) (string, bool)
		updates     []string
		allowMsgTTL bool
	}{
		{"with the variable set", operatorMadeEnvironment, nil, false},
		{"with the variable unset", unset, []string{"$JS.API.STREAM.UPDATE." + Stream}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			maker, err := ConnectOwningStream([]string{uri}, answered(t, WithEnvironment(unset))...)
			if err != nil {
				t.Fatalf("the session listener's start: %v", err)
			}
			maker.Close()
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if readStream(t, js, Stream).Config.AllowMsgTTL {
				t.Fatalf("the session listener made %s with message expiry, want none", Stream)
			}
			writes := testnats.WatchStreamWrites(t, uri)

			client, err := ConnectOwningStream([]string{uri}, answered(t, WithEnvironment(row.environment), WithStreamMessageTTL(true))...)
			if err != nil {
				t.Fatalf("the listener's start: %v", err)
			}
			t.Cleanup(client.Close)
			if got := writes.Take(t); !slices.Equal(got, row.updates) {
				t.Fatalf("the start asked for the stream writes %v, want %v", got, row.updates)
			}
			if got := readStream(t, js, Stream).Config.AllowMsgTTL; got != row.allowMsgTTL {
				t.Fatalf("after the start %s allows message expiry %t, want %t", Stream, got, row.allowMsgTTL)
			}
		})
	}
}

// With StreamsOperatorMadeEnvVar set, the read that the keeper and the retention steps decide on (readServedStream) names a
// stream deleted while the client runs and the step that makes it, as the client's StreamInfo does.
func TestAnOperatorMadeServedReadNamesAMissingStreamsMaker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	made := *streamCfg
	made.Replicas = 1
	if _, err := adminJS.AddStream(&made); err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithEnvironment(operatorMadeEnvironment))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	clientJS, err := client.Connection().JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	reads := client.readsOwnRefusals(client.Connection(), clientJS)
	if _, err := readServedStream(reads, Stream); err != nil {
		t.Fatalf("read the stream while the hub holds it: %v", err)
	}
	if err := adminJS.DeleteStream(Stream); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	_, err = readServedStream(reads, Stream)
	var missing *StoreNotMadeError
	if !errors.As(err, &missing) || missing.Stream != Stream || !missing.ProcessMakesIt || !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the read of a deleted stream = %v, want %s named as missing with its maker, over the server's answer", err, Stream)
	}
}
