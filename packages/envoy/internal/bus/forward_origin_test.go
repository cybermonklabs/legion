package bus

import (
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// TestTheOriginHeaderIsTheForwardersOwnAndTrustedOnlyOnTheListenersSubjects: a listener's forward
// or keep names the subject its message was first published on in Envoy-Origin-Subject, one value
// of the listener's own, and a read of a stored message takes that value only on a subject that no
// publisher but a listener writes it on: the three-token agent subject and the listener's own
// lanes. A value on any other subject is its publisher's own claim, so the subject the message was
// stored on is where it was first published, as it is for a message that stored no value.
func TestTheOriginHeaderIsTheForwardersOwnAndTrustedOnlyOnTheListenersSubjects(t *testing.T) {
	t.Parallel()
	const (
		origin = "notifications.role.EXAMPLE.architect"
		forged = "notifications.github.forged"
	)
	keep := Keep{For: 90 * time.Minute, Key: "publish.legion-outbox:13", Since: time.UnixMilli(1797606912632), Receipts: true,
		Receipt: KeptReceipt{ID: "envoy.receipt.architect.m-1", Key: "legion-outbox:13", Role: "architect"}, Origin: origin}
	stored := func(values ...string) nats.Header {
		header := keep.header()
		header.Set(nats.MsgIdHdr, "a-stored-message")
		header["Envoy-Origin-Subject"] = values
		return header
	}

	t.Run("a keep writes its origin once, under the wire name another release reads", func(t *testing.T) {
		if got := (Keep{Origin: origin}).header()["Envoy-Origin-Subject"]; !reflect.DeepEqual(got, []string{origin}) {
			t.Fatalf("a keep naming only its origin writes Envoy-Origin-Subject %q, want [%s]", got, origin)
		}
		if got := keep.header()["Envoy-Origin-Subject"]; !reflect.DeepEqual(got, []string{origin}) {
			t.Fatalf("a keep naming every field writes Envoy-Origin-Subject %q, want [%s]", got, origin)
		}
	})

	t.Run("the origin is read back whole on the subjects a listener writes it on", func(t *testing.T) {
		for _, subject := range []string{
			"notifications.agent.ses_origin_holder",
			"notifications.envoy.kept.role.EXAMPLE.architect",
			"notifications.envoy.kept.for.90.role.architect",
		} {
			if got := KeepOf(subject, stored(origin)); !reflect.DeepEqual(got, keep) {
				t.Errorf("the keep read back on %s is %+v, want %+v", subject, got, keep)
			}
		}
	})

	t.Run("a value on any other subject is its publisher's, and the stored subject is the origin", func(t *testing.T) {
		for _, subject := range []string{
			"notifications.agent.EXAMPLE.ses_origin_holder",
			"notifications.dispatch.agent.EXAMPLE.ses_origin_holder",
			"notifications.role.EXAMPLE.architect",
		} {
			if got := KeepOf(subject, stored(forged)).Origin; got != subject {
				t.Errorf("a message stored on %s whose publisher wrote Envoy-Origin-Subject %s reads origin %q, want %s", subject, forged, got, subject)
			}
		}
	})

	t.Run("a message that stored no origin was first published where it is stored", func(t *testing.T) {
		const kept = "notifications.envoy.kept.role.EXAMPLE.architect"
		if got := KeepOf(kept, nats.Header{nats.MsgIdHdr: {"dispatch-41:role:EXAMPLE.architect"}}).Origin; got != kept {
			t.Errorf("a kept copy whose header block holds no origin reads origin %q, want its kept-lane subject %s", got, kept)
		}
		if got := KeepOf(kept, stored("")).Origin; got != kept {
			t.Errorf("a kept copy whose origin is empty reads origin %q, want its kept-lane subject %s", got, kept)
		}
		if got := KeepOf(kept, nil).Origin; got != kept {
			t.Errorf("a kept copy with no header block reads origin %q, want its kept-lane subject %s", got, kept)
		}
	})

	t.Run("a forward names its own origin, every other field as the keep had it", func(t *testing.T) {
		brought := keep
		brought.Origin = forged
		want := keep
		if got := ForwardKeep(origin, brought); !reflect.DeepEqual(got, want) {
			t.Fatalf("the forward's keep is %+v, want %+v", got, want)
		}
		copied := KeepOf("notifications.agent.ses_origin_holder", stored(origin, forged))
		if got := ForwardKeep(copied.Origin, copied).header()["Envoy-Origin-Subject"]; !reflect.DeepEqual(got, []string{origin}) {
			t.Fatalf("the forward of a copy that brought Envoy-Origin-Subject %q writes %q, want [%s] alone", []string{origin, forged}, got, origin)
		}
	})
}
