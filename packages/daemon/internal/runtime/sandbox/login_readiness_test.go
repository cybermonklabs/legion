package sandbox

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestRuntimeStartReadinessRequiresTheCurrentLoginAndEpoch(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	later := since.Add(time.Second)
	private := dispatch.Privacy{State: dispatch.PrivacyClosing, ClosingSince: &since, Confirmations: []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since}}}
	returning := dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since, ReturnConfirmations: []dispatch.PrivacyReturnConfirmation{{Stopper: "daemon", PublicSince: since}, {Stopper: "store-fence", PublicSince: since}}}
	privateStart := shimwire.LauncherStart{PrivateReadiness: &shimwire.PrivateReadiness{State: "closing", ClosingSince: &since}}
	for _, row := range []struct {
		name    string
		state   dispatch.Privacy
		command shimwire.LauncherStart
		want    bool
	}{
		{name: "initialPublic", state: dispatch.Privacy{State: dispatch.PrivacyPublic}, want: true},
		{name: "publicRejectsPrivateProof", state: dispatch.Privacy{State: dispatch.PrivacyPublic}, command: privateStart},
		{name: "privateNeedsProof", state: private},
		{name: "currentPrivate", state: private, command: privateStart, want: true},
		{name: "earlierClosing", state: private, command: shimwire.LauncherStart{PrivateReadiness: &shimwire.PrivateReadiness{State: "closing", ClosingSince: &later}}},
		{name: "wrongPrivateState", state: private, command: shimwire.LauncherStart{PrivateReadiness: &shimwire.PrivateReadiness{State: "private", ClosingSince: &since}}},
		{name: "mixedProofs", state: private, command: shimwire.LauncherStart{PublicReadiness: &since, PrivateReadiness: privateStart.PrivateReadiness}},
		{name: "returnNeedsProof", state: returning},
		{name: "currentReturn", state: returning, command: shimwire.LauncherStart{PublicReadiness: &since}, want: true},
		{name: "cancelledReturn", state: private, command: shimwire.LauncherStart{PublicReadiness: &since}},
		{name: "earlierReturn", state: returning, command: shimwire.LauncherStart{PublicReadiness: &later}},
	} {
		t.Run(row.name, func(t *testing.T) {
			opts := testOptions()
			opts.PrivateSessionDSNClass = "project-private-login"
			reader := &placementStateReader{state: row.state}
			opts.Privacy = privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
			opts.Privacy.Refresh(context.Background())
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.startReadiness(row.command); (err == nil) != row.want {
				t.Fatalf("startReadiness = %v, want allowed=%t", err, row.want)
			}
		})
	}
}

func TestPrivateReadinessCannotStandInForTheRuntimeClass(t *testing.T) {
	t.Parallel()
	reader := &placementStateReader{state: dispatch.Privacy{State: dispatch.PrivacyPrivate}}
	opts := testOptions()
	opts.Privacy = privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
	opts.Privacy.Refresh(context.Background())
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.readiness(context.Background()); err == nil {
		t.Fatal("private readiness with no configured class succeeded")
	}
}

func TestCancelledReadinessNeverReachesTheStartSender(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, current := range []bool{false, true} {
		opts := testOptions()
		state := dispatch.Privacy{State: dispatch.PrivacyPublic, PublicSince: &since}
		if current {
			state.ReturnConfirmations = []dispatch.PrivacyReturnConfirmation{
				{Stopper: "daemon", PublicSince: since},
				{Stopper: "store-fence", PublicSince: since},
			}
		}
		opts.Privacy = privacy.New(testProject, &placementStateReader{state: state}, privacy.Options{})
		opts.Privacy.Refresh(t.Context())
		r, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		called := false
		err = r.launchWithReadiness(t.Context(), shimwire.LauncherStart{PublicReadiness: &since}, func(context.Context) error {
			called = true
			return nil
		})
		if called != current || (err == nil) != current {
			t.Fatalf("current=%t: sender called=%t, error=%v", current, called, err)
		}
	}
}
