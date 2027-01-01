//go:build testhooks

package cistore

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestAStoreKeepsForItsNextWriteWhatItsCopyDecodedOfAnotherStoresWrite(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	a, b := openStore(t, conn), openStore(t, conn)
	h := head{"example-org", "example-repo", "77", strings.Repeat("d", 40)}
	other := h
	other.sha = strings.Repeat("e", 40)
	write := func(s *Store, h head, id uint64) kvwatch.Entry {
		t.Helper()
		if err := record(s, h.check(fmt.Sprintf("check-%d", id), id, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
			t.Fatal(err)
		}
		put, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
		if err != nil {
			t.Fatal(err)
		}
		return kvwatch.Entry{Key: h.key(), Value: put.Value(), Revision: put.Revision()}
	}
	decoded := func(entry kvwatch.Entry) {
		t.Helper()
		if _, keep, err := a.decodeRecord(entry); err != nil || !keep {
			t.Fatalf("the copy of the first store keeps the record: %t, %v", keep, err)
		}
	}

	write(a, h, 501)
	theirs := write(b, h, 502)
	decoded(theirs)
	st, evidence, held := a.written.take(h.key(), theirs.Revision, theirs.Value)
	if !held {
		t.Fatal("the next write of the first store decodes the record of the second again")
	}
	want, _, err := DecodeState(theirs)
	if err != nil {
		t.Fatal(err)
	}
	if path, differs := writtenDifference(reflect.ValueOf(st), reflect.ValueOf(want), "record"); differs {
		t.Errorf("the kept state differs from the stored one at %s", path)
	}
	if got := a.evidenceOf(want); !reflect.DeepEqual(evidence, got) {
		t.Errorf("the kept evidence is %+v, want %+v", evidence, got)
	}

	ours := write(a, h, 503)
	decoded(theirs)
	if _, _, held := a.written.take(h.key(), ours.Revision, ours.Value); !held {
		t.Error("an older record of the second store takes the place of the first store's own write")
	}

	decoded(write(b, other, 504))
	a.written.mu.Lock()
	defer a.written.mu.Unlock()
	if a.written.keys[other.key()] != nil {
		t.Error("the first store keeps the decoded record of a head that it never wrote")
	}
}
