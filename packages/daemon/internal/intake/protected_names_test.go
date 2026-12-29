package intake

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)

var daemonDurableNames = []struct {
	name   string
	atBoot bool
}{
	{"legion-go-CAPTURE-dispatch", true},
	{"legion-go-CAPTURE-github", false},
	{"legion-go-CAPTURE-kept", true},
	{"legion-go-CAPTURE-wake", true},
	{"legion-go-CAPTURE-wake-project", true},
	{"legion-go-capture-answers", false},
}

func TestEachDaemonDurableNameIsInItsFamilyAndProtectedFromTheListener(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"CAPTURE"}, []string{"m"})
	if err != nil {
		t.Fatal(err)
	}
	family := consumernames.DaemonDurables("CAPTURE")
	deny := pc.Deny(natsgrant.Listener("m"), natsgrant.SessionListenerOwner("m")).PublishDeny
	for _, row := range daemonDurableNames {
		if !slices.Contains(family, row.name) {
			t.Errorf("daemon durable %s absent from its family: %v", row.name, family)
		}
		for _, fixed := range []string{row.name, row.name + "%2"} {
			if subject := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + fixed; !slices.Contains(deny, subject) {
				t.Errorf("listener can delete daemon durable %s: missing %s", fixed, subject)
			}
		}
	}
}

func TestProtectedConsumerNamesHoldEachDaemonDurable(t *testing.T) {
	for _, project := range []string{"INFRA", "LEGION"} {
		t.Run(project, func(t *testing.T) {
			consumers, err := natsgrant.DaemonConsumers(project)
			if err != nil {
				t.Fatal(err)
			}
			pc, err := natsgrant.NewProtectedConsumers([]string{project}, []string{"m"})
			if err != nil {
				t.Fatal(err)
			}
			names := consumernames.DaemonDurables(project)
			grant := pc.Deny(natsgrant.Listener("m"), natsgrant.SessionListenerOwner("m"))
			for _, consumer := range consumers {
				name := consumer.Name
				if !slices.Contains(names, name) {
					t.Errorf("daemon durable %s absent from its family: %v", name, names)
				}
				for _, fixed := range []string{name, name + "%2"} {
					deny := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + fixed
					if !slices.Contains(grant.PublishDeny, deny) {
						t.Errorf("listener can delete daemon durable %s: missing %s", fixed, deny)
					}
				}
			}
		})
	}
}

func TestABootedDaemonWithItsWakeTrustRecordOpensTheNamedDurables(t *testing.T) {
	t.Parallel()
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishWakeTestFact(t, js, wakeTestPrivate, "before-mount")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(boundary.Sequence))
	openIntake(t, js, pool, spec).Close()

	var want []string
	for _, row := range daemonDurableNames {
		if row.atBoot {
			want = append(want, row.name)
		}
	}
	slices.Sort(want)
	held := consumerNames(t, stream)
	if !slices.Equal(held, want) {
		t.Fatalf("the booted daemon holds %q, want %q", held, want)
	}
	var private []string
	for _, name := range held {
		if info := heldInfo(t, stream, name); info != nil && info.Config.FilterSubject == wakeTestPrivate {
			private = append(private, name)
		}
	}
	if !slices.Equal(private, []string{"legion-go-CAPTURE-wake-project"}) {
		t.Fatalf("the durables reading %s = %q, want legion-go-CAPTURE-wake-project", wakeTestPrivate, private)
	}
}
