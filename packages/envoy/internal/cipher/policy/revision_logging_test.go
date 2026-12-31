package policy_test

import (
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // logtest.SetDefault captures Current's process-wide adoption logger.
func TestEachAdoptionLogsOneCanonicalIdentity(t *testing.T) {
	r := newRevisionRig(t)
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	current := r.current()
	r.clock.Advance(time.Minute)
	mustRefresh(t, current)
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	mustReread(t, current, "KEY")
	r.current()
	var identities []policy.HeadIdentity
	for _, record := range capture.Records() {
		if record.Message != policy.PolicyRevisionMessage {
			continue
		}
		if record.Level != slog.LevelInfo || record.NumAttrs() != 1 {
			t.Fatalf("adoption level=%s attributes=%d", record.Level, record.NumAttrs())
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key != "identity" || attr.Value.Kind() != slog.KindString {
				t.Fatalf("adoption attribute=%v", attr)
			}
			var identity policy.HeadIdentity
			if err := json.Unmarshal([]byte(attr.Value.String()), &identity); err != nil {
				t.Fatal(err)
			}
			canonical, err := identity.Canonical()
			if err != nil || string(canonical) != attr.Value.String() {
				t.Fatalf("adoption identity is not canonical: %s %v", attr.Value, err)
			}
			identities = append(identities, identity)
			return true
		})
	}
	if len(identities) != 3 {
		t.Fatalf("adoptions=%d, want first load, changed revision and peer's first adoption", len(identities))
	}
	if identities[0].ValidatedAt == nil || identities[1].ValidatedAt != nil || identities[1].ValidatedRevision != nil || identities[2].ValidatedAt == nil {
		t.Fatalf("validation pairs were not frozen at adoption: %+v", identities)
	}
	if identities[1].Revision != identities[2].Revision {
		t.Fatal("peer adopted a different complete revision")
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // logtest.SetDefault captures the reload ticker's process-wide logger.
func TestAMovedHeadIsNotLoggedAsAStoreFailure(t *testing.T) {
	r := newRevisionRig(t)
	view := &policytest.StaleStore{Store: r.secrets}
	loader := r.loader
	loader.Store = view
	current, err := policy.NewCurrentOn(t.Context(), loader, time.Minute, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	peer := r.current()
	published := current.Get()
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	refreshed := make(chan error, 1)
	view.FirstList = func() {
		r.retag("OTHER", policy.TagGuidance, "a peer changed the head")
		refreshed <- peer.Refresh(t.Context())
	}
	r.clock.AwaitArmedAt(t, "the policy's first reload", r.clock.Now().Add(time.Minute))
	r.clock.Advance(time.Minute)
	if err := testwait.Receive(t, "the peer's refresh inside the reload's listing", refreshed); err != nil {
		t.Fatalf("the peer's refresh inside the reload's listing: %v", err)
	}
	testwait.Until(t, "the ticker to log its publication outcome", func() (int, bool) {
		records := capture.Records()
		for _, record := range records {
			if record.Message == policy.HeadMovedMessage || record.Message == policy.LoadFailedMessage {
				return len(records), true
			}
		}
		return len(records), false
	})
	moved := 0
	for _, record := range capture.Records() {
		if record.Message == policy.LoadFailedMessage {
			t.Fatal("head movement was logged as a store failure")
		}
		if record.Message == policy.HeadMovedMessage {
			if record.Level != slog.LevelInfo {
				t.Fatalf("head movement level=%s, want INFO", record.Level)
			}
			moved++
		}
	}
	if moved != 1 || current.Get() != published {
		t.Fatalf("moved-head lines=%d, published changed=%t", moved, current.Get() != published)
	}
}
