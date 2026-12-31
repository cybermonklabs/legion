package builder

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

// withdrawalParentStore serves a fixed index, or a read error, for each bucket
// and records every download it is asked for.
type withdrawalParentStore struct {
	indexes   map[string]codegraphbases.Index
	readErrs  map[string]error
	mu        sync.Mutex
	downloads []string
}

func (s *withdrawalParentStore) ReadParentCandidates(_ context.Context, bucket, _ string, _ int64, _ string) (codegraphbases.Index, error) {
	return s.indexes[bucket], s.readErrs[bucket]
}

func (s *withdrawalParentStore) Download(_ context.Context, bucket, _ string, _ int64, _ string, entry codegraphbases.Entry, stage string) (int64, error) {
	s.mu.Lock()
	s.downloads = append(s.downloads, bucket+"/"+entry.Generation)
	s.mu.Unlock()
	contents := "parent database " + entry.Generation
	return int64(len(contents)), os.WriteFile(filepath.Join(stage, "codegraph.db"), []byte(contents), 0600)
}

// Rulings 196 and 196b and requirement R20: a generation that any index
// withdraws is never a parent, whichever bucket lists a usable copy of it.
// A withdrawal that the read parsed counts also when the rest of that index
// read failed; an index read that failed outright supplies nothing. An index
// read with an error can still supply entries, and it must not offer a
// generation that it withdraws itself.
func TestInstallParentHonoursWithdrawalFromEveryIndex(t *testing.T) {
	const (
		westRegion, westBucket       = "us-west1", "fixture-west"
		centralRegion, centralBucket = "us-central1", "fixture-central"
		withdrawn                    = "7c1f0d64-5b2e-4f3a-9d8e-2a6b4c1e0f93"
		older                        = "3e9a2b71-0c4d-4e8f-a1b5-6d7c8e9f0a12"
	)
	entry := func(generation string, sequence int64, isWithdrawn bool) codegraphbases.Entry {
		return codegraphbases.Entry{RepositoryID: publicationRepositoryID, Generation: generation, RunSequence: sequence, Withdrawn: isWithdrawn}
	}
	index := func(entries []codegraphbases.Entry, withdrawals ...string) codegraphbases.Index {
		return codegraphbases.Index{Engine: publicationEngine(), Entries: entries, Withdrawn: append([]string{}, withdrawals...)}
	}
	// A read that fails after the object answered returns no entries, only
	// the withdrawals that parsed on their own, together with its error.
	withdrawalsOnly := func(withdrawals ...string) codegraphbases.Index {
		return codegraphbases.Index{Withdrawn: withdrawals}
	}
	// West lists both generations as usable; the withdrawn one has the higher
	// run sequence, so only a withdrawal can make selection pass it over.
	westBoth := index([]codegraphbases.Entry{entry(withdrawn, 3, false), entry(older, 2, false)})
	centralBoth := index([]codegraphbases.Entry{entry(withdrawn, 3, false), entry(older, 2, false)})
	// ReadParentCandidates returns the entries it could use together with this
	// error when it skipped an invalid one.
	partialWest := fmt.Errorf("%w: parent index in %s contains invalid entries", codegraphbases.ErrObjectIntegrity, westBucket)
	partialCentral := fmt.Errorf("%w: parent index in %s contains invalid entries", codegraphbases.ErrObjectIntegrity, centralBucket)
	answeredWest := errors.New("west index body ended after the object answered")
	answeredCentral := errors.New("central index body ended after the object answered")
	for _, tc := range []struct {
		name        string
		west        codegraphbases.Index
		central     codegraphbases.Index
		westErr     error
		centralErr  error
		predecessor string
		want        string // "" wants the parent-missing stage failure
		from        string // region of the installed parent; "" means west
	}{
		{name: "central_withdrawal_list", west: westBoth, central: index(nil, withdrawn), want: older},
		{name: "central_withdrawn_entry", west: westBoth, central: index([]codegraphbases.Entry{entry(withdrawn, 3, true)}), want: older},
		{name: "withdrawn_predecessor", west: westBoth, central: index(nil, withdrawn), predecessor: withdrawn, want: older},
		{name: "only_candidate_withdrawn", west: index([]codegraphbases.Entry{entry(withdrawn, 3, false)}), central: index(nil, withdrawn)},
		{name: "no_withdrawal", west: westBoth, central: index(nil), want: withdrawn},
		// Ruling 196b: a read that failed outright returns an empty index,
		// which withdraws nothing, so the generation that no parsed entry
		// withdraws stays selectable.
		{name: "unreadable_central", west: westBoth, central: codegraphbases.Index{}, centralErr: errors.New("central index unavailable"), want: withdrawn},
		// Ruling 196b: central's read failed after the object answered, and the
		// withdrawal that it parsed still keeps west's usable copy out.
		{name: "partial_central_withdrawal_list", west: westBoth, central: withdrawalsOnly(withdrawn), centralErr: answeredCentral, want: older},
		// Ruling 196b: central's read skipped an entry and returned the rest,
		// one of which withdraws the generation that west lists as usable.
		{name: "partial_central_withdrawn_entry", west: westBoth, central: index([]codegraphbases.Entry{entry(withdrawn, 3, true)}), centralErr: partialCentral, want: older},
		// The mirror cases: west's partial read withdraws central's copy.
		{name: "partial_west_withdraws_central_list", west: withdrawalsOnly(withdrawn), westErr: answeredWest, central: centralBoth, want: older, from: centralRegion},
		{name: "partial_west_withdraws_central_entry", west: index([]codegraphbases.Entry{entry(withdrawn, 3, true)}), westErr: partialWest, central: centralBoth, want: older, from: centralRegion},
		// A partial read withdraws only the generation that its parsed entry
		// names: the higher-sequence generation stays selectable.
		{name: "partial_central_other_withdrawal", west: westBoth, central: withdrawalsOnly(older), centralErr: answeredCentral, want: withdrawn},
		// West's read returns both entries with an error. Its withdrawal of the
		// higher-sequence generation joins the withdrawal set (ruling 196b) and
		// is also west's own mark, so the older one installs.
		{name: "partial_west_withdrawal_list", west: index([]codegraphbases.Entry{entry(withdrawn, 3, false), entry(older, 2, false)}, withdrawn), westErr: partialWest, central: index(nil), want: older},
		{name: "partial_west_withdrawn_entry", west: index([]codegraphbases.Entry{entry(withdrawn, 3, true), entry(older, 2, false)}), westErr: partialWest, central: index(nil), want: older},
		{name: "partial_west_no_withdrawal", west: westBoth, westErr: partialWest, central: index(nil), want: withdrawn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &withdrawalParentStore{
				indexes:  map[string]codegraphbases.Index{westBucket: tc.west, centralBucket: tc.central},
				readErrs: map[string]error{westBucket: tc.westErr, centralBucket: tc.centralErr},
			}
			buckets := codegraphbases.BucketPair{westRegion: westBucket, centralRegion: centralBucket}
			req := Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: publicationEngine(),
				Buckets:     buckets,
				Predecessor: tc.predecessor,
			}
			scratch, engineStore := t.TempDir(), t.TempDir()
			parent, bytes, err := installParent(t.Context(), store, req, scratch, engineStore)
			if tc.want == "" {
				var failure *stageFailure
				if parent != nil || bytes != 0 || !errors.As(err, &failure) || failure.outcome != "parent-missing" {
					t.Errorf("installParent = (%+v, %d, %v), want the parent-missing stage failure", parent, bytes, err)
				}
				if len(store.downloads) != 0 {
					t.Errorf("downloads = %v, want none", store.downloads)
				}
			} else {
				from := cmp.Or(tc.from, westRegion)
				contents := "parent database " + tc.want
				if err != nil || parent == nil || parent.Generation != tc.want || parent.Bucket != from || bytes != int64(len(contents)) {
					t.Errorf("installParent = (%+v, %d, %v), want %s from %s", parent, bytes, err, tc.want, from)
				}
				if want := []string{buckets[from] + "/" + tc.want}; !slices.Equal(store.downloads, want) {
					t.Errorf("downloads = %v, want %v", store.downloads, want)
				}
				db := filepath.Join(engineStore, filepath.FromSlash(req.Repo), "bases", tc.want, "codegraph.db")
				if installed, readErr := os.ReadFile(db); readErr != nil || string(installed) != contents {
					t.Errorf("installed parent = %q, %v, want %q", installed, readErr, contents)
				}
			}
			if tc.want != withdrawn {
				base := filepath.Join(engineStore, filepath.FromSlash(req.Repo), "bases", withdrawn)
				if _, statErr := os.Stat(base); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("withdrawn generation %s installed: %v", withdrawn, statErr)
				}
			}
		})
	}
}
