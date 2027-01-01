package bus

import (
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func TestTheOriginHeaderIsTheForwardersOwnAndTrustedOnlyOnTheListenersSubjects(t *testing.T) {
	t.Parallel()
	const (
		origin = "notifications.dispatch.agent.EXAMPLE.ses_origin_first"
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
		for _, other := range []string{"notifications.role.EXAMPLE.architect", "notifications.agent.EXAMPLE.ses_origin_first", "notifications.envoy.kept.role.EXAMPLE.architect"} {
			if got := (Keep{Origin: other}).header()["Envoy-Origin-Subject"]; !reflect.DeepEqual(got, []string{other}) {
				t.Errorf("a keep whose origin is %s writes Envoy-Origin-Subject %q, want it once", other, got)
			}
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

	t.Run("Dispatch's form for a session carries a keep and a receipt, and is its own origin", func(t *testing.T) {
		for _, subject := range []string{
			"notifications.dispatch.agent.EXAMPLE.ses_origin_holder",
			"notifications.dispatch.agent._.ses_origin_holder",
		} {
			want := keep
			want.Origin = subject
			if got := KeepOf(subject, stored(forged)); !reflect.DeepEqual(got, want) {
				t.Errorf("the keep read back on %s is %+v, want %+v", subject, got, want)
			}
		}
	})

	t.Run("listener headers on any other subject have no authority", func(t *testing.T) {
		for _, subject := range []string{
			"notifications.agent.EXAMPLE.ses_origin_holder",
			"notifications.dispatch.agent.ses_origin_holder",
			"notifications.dispatch.agent.EXAMPLE.ses_origin_holder.extra",
			"notifications.dispatch.agent.invalid-project.ses_origin_holder",
			"notifications.github._._.merge_state.ses_origin_holder.acme.widgets.7",
			"notifications.envoy.brokerwake.ses_origin_holder",
			"notifications.envoy.notice.EXAMPLE.ses_origin_holder",
			"notifications.role.EXAMPLE.architect",
		} {
			if got, want := KeepOf(subject, stored(forged)), (Keep{Origin: subject}); !reflect.DeepEqual(got, want) {
				t.Errorf("a message stored on %s read untrusted keep or receipt fields: %+v, want %+v", subject, got, want)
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

	t.Run("an origin that is no subject a message can be published on is none", func(t *testing.T) {
		const agent = "notifications.agent.ses_origin_holder"
		for _, origin := range []string{"notifications.role.EXAMPLE.", "notifications.agent.bad id", "notifications.role..architect", ".notifications.agent.ses_a", "notifications.role.EXAMPLE.*", "notifications.dispatch.agent.EXAMPLE.>"} {
			if got := KeepOf(agent, stored(origin)).Origin; got != agent {
				t.Errorf("a copy on %s with origin %q reads origin %q, want the subject it is stored on", agent, origin, got)
			}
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
