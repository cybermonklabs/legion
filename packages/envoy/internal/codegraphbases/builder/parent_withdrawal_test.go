package builder

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"google.golang.org/api/googleapi"
)

type withdrawalParentStore struct {
	indexes   map[string]codegraphbases.Index
	readErrs  map[string]error
	download  func(stage string) error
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
	if s.download != nil {
		return 0, s.download(stage)
	}
	contents := "parent database " + entry.Generation
	return int64(len(contents)), os.WriteFile(filepath.Join(stage, "codegraph.db"), []byte(contents), 0600)
}

func breakStagingCleanup(t *testing.T, scratch, stage string) {
	t.Helper()
	if err := os.Rename(scratch, scratch+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(scratch), scratch); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(stage); !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("control: removing the staging directory returned %v, want too many levels of symbolic links", err)
	}
}

// Ruling 145: a parent download whose integrity error quotes manifest bytes keeps them out of
// installParent's error also when a local step fails with it: when removing the staging directory
// fails, and when the integrity error also wraps a local path error. The error still matches the
// store's integrity failure and the local error.
func TestInstallParentWithholdsIntegrityTextWhenALocalStepFails(t *testing.T) {
	const plantedPath = "example-private/source/hidden.go"
	const generation = "5d2e8f14-7a3b-4c6d-9e0f-1a2b3c4d5e6f"
	for _, tc := range []struct {
		name     string
		download func(t *testing.T, scratch, stage string) error
		local    error
	}{
		{name: "staging cleanup fails", local: syscall.ELOOP, download: func(t *testing.T, scratch, stage string) error {
			breakStagingCleanup(t, scratch, stage)
			return fmt.Errorf("%w: malformed manifest member %q", codegraphbases.ErrObjectIntegrity, plantedPath)
		}},
		{name: "integrity error wraps a local path error", local: syscall.ENOENT, download: func(t *testing.T, scratch, stage string) error {
			return fmt.Errorf("%w: manifest member %q: %w", codegraphbases.ErrObjectIntegrity, plantedPath,
				&os.PathError{Op: "open", Path: filepath.Join(stage, "manifest.json"), Err: syscall.ENOENT})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scratch := filepath.Join(t.TempDir(), "scratch")
			if err := os.Mkdir(scratch, 0700); err != nil {
				t.Fatal(err)
			}
			store := &withdrawalParentStore{
				indexes:  map[string]codegraphbases.Index{"example-west": {Entries: []codegraphbases.Entry{{Generation: generation}}}},
				download: func(stage string) error { return tc.download(t, scratch, stage) },
			}
			req := Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: publicationEngine(),
				Buckets: codegraphbases.BucketPair{"us-west1": "example-west"}}
			parent, _, _, err := installParent(t.Context(), store, req, scratch, t.TempDir())
			if parent != nil || !errors.Is(err, tc.local) || !errors.Is(err, codegraphbases.ErrObjectIntegrity) {
				t.Fatalf("installParent = %+v, %v; want no parent and an error that matches %v and the integrity failure", parent, err, tc.local)
			}
			if strings.Contains(err.Error(), plantedPath) {
				t.Errorf("installParent error holds the planted manifest path:\n%v", err)
			}
		})
	}
}

// Ruling 145: a parent download that fails without an integrity failure keeps the store's text out of
// installParent's error, which Execute puts in the run result's reason and main prints to the pod's
// stderr. That text can quote a server's message, a local path or a decoded value. The error names
// the region and the generation, and the HTTP status of a denied read, and it still matches the
// store's error. A missing object still gives parent-missing; every other failure keeps the
// unverified source path.
func TestInstallParentWithholdsDownloadFailureText(t *testing.T) {
	const (
		bucket      = "example-west"
		generation  = "5d2e8f14-7a3b-4c6d-9e0f-1a2b3c4d5e6f"
		plantedPath = "src/private/secret-handler.ts"
		plantedLine = "codegraph: parsed 12 symbols in " + plantedPath
	)
	for _, tc := range []struct {
		name     string
		download func(stage string) error
		matches  func(error) bool
		missing  bool
		want     string
	}{
		{name: "denied read", download: func(string) error {
			return fmt.Errorf("read gs://%s/%s generation 7: %w", bucket, plantedPath, &googleapi.Error{Code: http.StatusForbidden, Message: plantedLine})
		}, matches: func(err error) bool {
			var denied *googleapi.Error
			return errors.As(err, &denied) && denied.Code == http.StatusForbidden
		}, want: "HTTP " + strconv.Itoa(http.StatusForbidden)},
		{name: "missing object", missing: true, download: func(string) error {
			return fmt.Errorf("read gs://%s/%s generation 7: %s: %w", bucket, plantedPath, plantedLine, storage.ErrObjectNotExist)
		}, matches: func(err error) bool { return errors.Is(err, storage.ErrObjectNotExist) }},
		{name: "local staging path", download: func(stage string) error {
			path := filepath.Join(stage, plantedPath)
			return fmt.Errorf("stage %s: %w", path, &os.PathError{Op: "open", Path: path, Err: syscall.ENOSPC})
		}, matches: func(err error) bool { return errors.Is(err, syscall.ENOSPC) }},
		{name: "decoded value", download: func(string) error {
			return fmt.Errorf("manifest engine hash is %q, expected %s", plantedLine, publicationEngine().Hash)
		}, matches: func(err error) bool { return err != nil }},
		{name: "transfer deadline", download: func(string) error {
			return fmt.Errorf("read gs://%s/%s generation 7: %s: %w", bucket, plantedPath, plantedLine, context.DeadlineExceeded)
		}, matches: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &withdrawalParentStore{
				indexes:  map[string]codegraphbases.Index{bucket: {Entries: []codegraphbases.Entry{{Generation: generation}}}},
				download: tc.download,
			}
			req := Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: publicationEngine(),
				Buckets: codegraphbases.BucketPair{"us-west1": bucket}}
			parent, _, bytes, err := installParent(t.Context(), store, req, t.TempDir(), t.TempDir())
			if parent != nil || bytes != 0 || err == nil || !tc.matches(err) {
				t.Fatalf("installParent = (%+v, %d, %v), want no parent and an error that matches the store's error", parent, bytes, err)
			}
			var failure *stageFailure
			if isMissing := errors.As(err, &failure) && failure.outcome == "parent-missing"; isMissing != tc.missing {
				t.Errorf("installParent error %q: parent-missing %t, want %t", err, isMissing, tc.missing)
			}
			text := err.Error()
			for _, private := range []string{plantedPath, plantedLine} {
				if strings.Contains(text, private) {
					t.Errorf("installParent error holds the store's text %q:\n%s", private, text)
				}
			}
			for _, want := range []string{"us-west1 parent " + generation, tc.want} {
				if !strings.Contains(text, want) {
					t.Errorf("installParent error does not hold %q:\n%s", want, text)
				}
			}
		})
	}
}

// Ruling 196b item 2: when central's index read is partial and a local step for west's listed
// parent fails, installParent still returns central's typed index-partial line beside the local
// error, and the failure stays on the unverified source path. No reason and no error holds the
// store's error text or a local path (ruling 145): the error names the region, the generation and
// the errno of the local step, and it still matches the local error.
func TestInstallParentKeepsIndexReasonsWhenALocalStepFails(t *testing.T) {
	const (
		westBucket, centralBucket = "fixture-west", "fixture-central"
		parentGeneration          = "5d2e8f14-7a3b-4c6d-9e0f-1a2b3c4d5e6f"
		plantedLine               = "codegraph: parsed 12 symbols in src/private/secret-handler.ts"
	)
	engine := publicationEngine()
	indexName, err := codegraphbases.IndexObjectName(publicationRepo, publicationRepositoryID, engine.Hash)
	if err != nil {
		t.Fatal(err)
	}
	base := func(engineStore string) string {
		return filepath.Join(engineStore, filepath.FromSlash(publicationRepo), "bases", parentGeneration)
	}
	for _, tc := range []struct {
		name        string
		scratch     func(t *testing.T, root string) string
		engineStore func(t *testing.T, root string) string
		download    func(t *testing.T, scratch, stage string) error
		local       func(error) bool
	}{
		{name: "staging directory", scratch: func(t *testing.T, root string) string { return filepath.Join(root, "missing") },
			local: func(err error) bool { return errors.Is(err, os.ErrNotExist) }},
		{name: "local download failure", download: func(t *testing.T, scratch, stage string) error {
			return &os.PathError{Op: "write", Path: filepath.Join(stage, "codegraph.db"), Err: syscall.ENOSPC}
		}, local: func(err error) bool { return errors.Is(err, syscall.ENOSPC) }},
		{name: "staging cleanup", download: func(t *testing.T, scratch, stage string) error {
			breakStagingCleanup(t, scratch, stage)
			return errors.New("parent transfer interrupted")
		}, local: func(err error) bool { return errors.Is(err, syscall.ELOOP) }},
		{name: "base directory", engineStore: func(t *testing.T, root string) string {
			store := filepath.Join(root, "engine-store")
			if err := os.WriteFile(store, nil, 0600); err != nil {
				t.Fatal(err)
			}
			return store
		}, local: func(err error) bool { return errors.Is(err, syscall.ENOTDIR) }},
		{name: "base rename", engineStore: func(t *testing.T, root string) string {
			store := filepath.Join(root, "engine-store")
			if err := os.MkdirAll(base(store), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base(store), "codegraph.db"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			return store
		}, local: func(err error) bool {
			var link *os.LinkError
			return errors.As(err, &link)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			scratch := filepath.Join(root, "scratch")
			if err := os.Mkdir(scratch, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.scratch != nil {
				scratch = tc.scratch(t, root)
			}
			engineStore := t.TempDir()
			if tc.engineStore != nil {
				engineStore = tc.engineStore(t, root)
			}
			store := &withdrawalParentStore{
				indexes: map[string]codegraphbases.Index{
					westBucket: {Engine: engine, Entries: []codegraphbases.Entry{{RepositoryID: publicationRepositoryID, Generation: parentGeneration, RunSequence: 1}}, Withdrawn: []string{}},
				},
				readErrs: map[string]error{centralBucket: fmt.Errorf("%w: gs://%s/%s: %s", codegraphbases.ErrIndexPartial, centralBucket, indexName, plantedLine)},
			}
			if tc.download != nil {
				store.download = func(stage string) error { return tc.download(t, scratch, stage) }
			}
			req := Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
				Buckets: codegraphbases.BucketPair{"us-west1": westBucket, "us-central1": centralBucket}}
			parent, reasons, bytes, err := installParent(t.Context(), store, req, scratch, engineStore)
			var failure *stageFailure
			if parent != nil || bytes != 0 || err == nil || errors.As(err, &failure) || !tc.local(err) {
				t.Fatalf("installParent = (%+v, %d, %v), want no parent and the local error on the source path", parent, bytes, err)
			}
			want := []string{"index-partial: gs://" + centralBucket + "/" + indexName}
			if !slices.Equal(reasons, want) {
				t.Errorf("reasons after the local failure = %q, want %q", reasons, want)
			}
			var errno syscall.Errno
			if !errors.As(err, &errno) {
				t.Fatalf("installParent error %v matches no errno", err)
			}
			for _, want := range []string{"us-west1 parent " + parentGeneration, errno.Error()} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("installParent error does not hold %q:\n%s", want, err)
				}
			}
			for _, text := range append([]string{err.Error()}, reasons...) {
				if strings.Contains(text, plantedLine) {
					t.Errorf("installParent output holds the store's text %q:\n%s", plantedLine, text)
				}
				for _, local := range []string{root, engineStore} {
					if strings.Contains(text, local) {
						t.Errorf("installParent output holds the local path %s:\n%s", local, text)
					}
				}
			}
		})
	}
}

type cancellingParentStore struct {
	withdrawalParentStore
	cancelAfter string
	cancel      context.CancelFunc
}

func (s *cancellingParentStore) ReadParentCandidates(ctx context.Context, bucket, repo string, repositoryID int64, engine string) (codegraphbases.Index, error) {
	index, err := s.withdrawalParentStore.ReadParentCandidates(ctx, bucket, repo, repositoryID, engine)
	if bucket == s.cancelAfter {
		s.cancel()
	}
	return index, err
}

// Ruling 196b item 2: when the Job's context is cancelled while the parent index reads run, central's
// read is partial and west's lists a parent, installParent returns the cancellation, with no stage
// failure, and central's typed index-partial line, and downloads nothing. No reason and no error holds
// the store's error text (ruling 145).
func TestInstallParentKeepsIndexReasonsWhenCancelledAfterReads(t *testing.T) {
	const (
		westBucket, centralBucket = "fixture-west", "fixture-central"
		parentGeneration          = "5d2e8f14-7a3b-4c6d-9e0f-1a2b3c4d5e6f"
		plantedLine               = "codegraph: parsed 12 symbols in src/private/secret-handler.ts"
	)
	engine := publicationEngine()
	indexName, err := codegraphbases.IndexObjectName(publicationRepo, publicationRepositoryID, engine.Hash)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := &cancellingParentStore{
		withdrawalParentStore: withdrawalParentStore{
			indexes: map[string]codegraphbases.Index{
				westBucket: {Engine: engine, Entries: []codegraphbases.Entry{{RepositoryID: publicationRepositoryID, Generation: parentGeneration, RunSequence: 1}}, Withdrawn: []string{}},
			},
			readErrs: map[string]error{centralBucket: fmt.Errorf("%w: gs://%s/%s: %s", codegraphbases.ErrIndexPartial, centralBucket, indexName, plantedLine)},
		},
		cancelAfter: westBucket,
		cancel:      cancel,
	}
	req := Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
		Buckets: codegraphbases.BucketPair{"us-west1": westBucket, "us-central1": centralBucket}}
	parent, reasons, bytes, err := installParent(ctx, store, req, t.TempDir(), t.TempDir())
	var failure *stageFailure
	if parent != nil || bytes != 0 || !errors.Is(err, context.Canceled) || errors.As(err, &failure) {
		t.Fatalf("installParent after cancellation = (%+v, %d, %v), want no parent and the cancellation", parent, bytes, err)
	}
	want := []string{"index-partial: gs://" + centralBucket + "/" + indexName}
	if !slices.Equal(reasons, want) {
		t.Errorf("reasons after cancellation = %q, want %q", reasons, want)
	}
	if len(store.downloads) != 0 {
		t.Errorf("downloads after cancellation = %v, want none", store.downloads)
	}
	for _, text := range append([]string{err.Error()}, reasons...) {
		if strings.Contains(text, plantedLine) {
			t.Errorf("installParent output holds the store's text %q:\n%s", plantedLine, text)
		}
	}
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
	withdrawalsOnly := func(withdrawals ...string) codegraphbases.Index {
		return codegraphbases.Index{Withdrawn: withdrawals}
	}
	westBoth := index([]codegraphbases.Entry{entry(withdrawn, 3, false), entry(older, 2, false)})
	centralBoth := index([]codegraphbases.Entry{entry(withdrawn, 3, false), entry(older, 2, false)})
	partialWest := fmt.Errorf("%w: parent index in %s skipped an invalid entry", codegraphbases.ErrIndexPartial, westBucket)
	partialCentral := fmt.Errorf("%w: parent index in %s skipped an invalid entry", codegraphbases.ErrIndexPartial, centralBucket)
	answeredWest := fmt.Errorf("%w: west index body ended after the object answered", codegraphbases.ErrIndexPartial)
	answeredCentral := fmt.Errorf("%w: central index body ended after the object answered", codegraphbases.ErrIndexPartial)
	for _, tc := range []struct {
		name        string
		west        codegraphbases.Index
		central     codegraphbases.Index
		westErr     error
		centralErr  error
		predecessor string
		want        string
		from        string
	}{
		{name: "central_withdrawal_list", west: westBoth, central: index(nil, withdrawn), want: older},
		{name: "central_withdrawn_entry", west: westBoth, central: index([]codegraphbases.Entry{entry(withdrawn, 3, true)}), want: older},
		{name: "withdrawn_predecessor", west: westBoth, central: index(nil, withdrawn), predecessor: withdrawn, want: older},
		{name: "only_candidate_withdrawn", west: index([]codegraphbases.Entry{entry(withdrawn, 3, false)}), central: index(nil, withdrawn)},
		{name: "no_withdrawal", west: westBoth, central: index(nil), want: withdrawn},
		{name: "unreadable_central", west: westBoth, central: codegraphbases.Index{}, centralErr: errors.New("central index unavailable"), want: withdrawn},
		{name: "partial_central_withdrawal_list", west: westBoth, central: withdrawalsOnly(withdrawn), centralErr: answeredCentral, want: older},
		{name: "partial_central_withdrawn_entry", west: westBoth, central: index([]codegraphbases.Entry{entry(withdrawn, 3, true)}), centralErr: partialCentral, want: older},
		{name: "partial_west_withdraws_central_list", west: withdrawalsOnly(withdrawn), westErr: answeredWest, central: centralBoth, want: older, from: centralRegion},
		{name: "partial_west_withdraws_central_entry", west: index([]codegraphbases.Entry{entry(withdrawn, 3, true)}), westErr: partialWest, central: centralBoth, want: older, from: centralRegion},
		{name: "partial_central_other_withdrawal", west: westBoth, central: withdrawalsOnly(older), centralErr: answeredCentral, want: withdrawn},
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
			parent, _, bytes, err := installParent(t.Context(), store, req, scratch, engineStore)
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

// Rulings 196b item 2 and 196d items 1 and 2: installParent names each index read that was partial
// (its error matches codegraphbases.ErrIndexPartial) or that failed outright with one typed reason,
// index-partial or index-unreadable followed by the index object's gs:// name, one for each read in
// the order of the region names. It returns those reasons when a parent installs, also after a
// partial read of the installing bucket's own index: a read that skipped a malformed entry returns
// the good entries with an ErrIndexPartial error (the s2 contract of its review finding 3). When no
// parent installs, partial reads alone give parent-missing, a full build, and an index that could
// not be read keeps the unverified source path; the error then holds each reason on its own line.
// No reason and no error holds the store's error text (ruling 145).
func TestInstallParentReportsEachPartialOrUnreadableIndexRead(t *testing.T) {
	const (
		westRegion, westBucket       = "us-west1", "fixture-west"
		centralRegion, centralBucket = "us-central1", "fixture-central"
		parentGeneration             = "5d2e8f14-7a3b-4c6d-9e0f-1a2b3c4d5e6f"
		plantedPath                  = "src/private/secret-handler.ts"
		plantedLine                  = "codegraph: parsed 12 symbols in src/private/secret-handler.ts"
	)
	engine := publicationEngine()
	indexName, err := codegraphbases.IndexObjectName(publicationRepo, publicationRepositoryID, engine.Hash)
	if err != nil {
		t.Fatal(err)
	}
	buckets := codegraphbases.BucketPair{westRegion: westBucket, centralRegion: centralBucket}
	listing := codegraphbases.Index{Engine: engine, Entries: []codegraphbases.Entry{{RepositoryID: publicationRepositoryID, Generation: parentGeneration, RunSequence: 1}}, Withdrawn: []string{}}
	empty := codegraphbases.Index{Engine: engine, Entries: []codegraphbases.Entry{}, Withdrawn: []string{}}
	partial := func(bucket string) error {
		return fmt.Errorf("%w: gs://%s/%s: %s: %s", codegraphbases.ErrIndexPartial, bucket, indexName, plantedPath, plantedLine)
	}
	unreadable := func(bucket string) error {
		return fmt.Errorf("read gs://%s/%s: %s: %s", bucket, indexName, plantedPath, plantedLine)
	}
	install := func(t *testing.T, store parentStore, req Request) (*codegraphbases.RunParent, []string, int64, error) {
		return installParent(t.Context(), store, req, t.TempDir(), t.TempDir())
	}
	type indexRead struct {
		index codegraphbases.Index
		err   error
	}
	for _, tc := range []struct {
		name          string
		west, central indexRead
		outcome       string
		problems      map[string]string
	}{
		{name: "partial read of the other index", west: indexRead{listing, nil}, central: indexRead{codegraphbases.Index{}, partial(centralBucket)},
			problems: map[string]string{centralRegion: "index-partial"}},
		{name: "partial read of the installing index", west: indexRead{listing, partial(westBucket)}, central: indexRead{empty, nil},
			problems: map[string]string{westRegion: "index-partial"}},
		{name: "partial reads of both indexes", west: indexRead{listing, partial(westBucket)}, central: indexRead{codegraphbases.Index{}, partial(centralBucket)},
			problems: map[string]string{centralRegion: "index-partial", westRegion: "index-partial"}},
		{name: "unreadable other index", west: indexRead{listing, nil}, central: indexRead{codegraphbases.Index{}, unreadable(centralBucket)},
			problems: map[string]string{centralRegion: "index-unreadable"}},
		{name: "complete reads", west: indexRead{listing, nil}, central: indexRead{empty, nil}},
		{name: "partial read and no parent", west: indexRead{empty, nil}, central: indexRead{codegraphbases.Index{}, partial(centralBucket)},
			outcome: "parent-missing", problems: map[string]string{centralRegion: "index-partial"}},
		{name: "partial reads of both indexes and no parent", west: indexRead{codegraphbases.Index{}, partial(westBucket)}, central: indexRead{codegraphbases.Index{}, partial(centralBucket)},
			outcome: "parent-missing", problems: map[string]string{centralRegion: "index-partial", westRegion: "index-partial"}},
		{name: "unreadable index and no parent", west: indexRead{empty, nil}, central: indexRead{codegraphbases.Index{}, unreadable(centralBucket)},
			outcome: "source", problems: map[string]string{centralRegion: "index-unreadable"}},
		{name: "partial and unreadable reads and no parent", west: indexRead{codegraphbases.Index{}, partial(westBucket)}, central: indexRead{codegraphbases.Index{}, unreadable(centralBucket)},
			outcome: "source", problems: map[string]string{centralRegion: "index-unreadable", westRegion: "index-partial"}},
		{name: "complete reads and no parent", west: indexRead{empty, nil}, central: indexRead{empty, nil}, outcome: "parent-missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &withdrawalParentStore{
				indexes:  map[string]codegraphbases.Index{westBucket: tc.west.index, centralBucket: tc.central.index},
				readErrs: map[string]error{westBucket: tc.west.err, centralBucket: tc.central.err},
			}
			req := Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine, Buckets: buckets}
			var want []string
			for _, region := range slices.Sorted(maps.Keys(buckets)) {
				if kind := tc.problems[region]; kind != "" {
					want = append(want, kind+": gs://"+buckets[region]+"/"+indexName)
				}
			}
			parent, reasons, bytes, err := install(t, store, req)
			if tc.outcome == "" {
				if err != nil || parent == nil || parent.Generation != parentGeneration || parent.Bucket != westRegion || bytes == 0 {
					t.Fatalf("installParent = (%+v, %d, %v), want %s from %s", parent, bytes, err, parentGeneration, westRegion)
				}
				if !slices.Equal(reasons, want) {
					t.Errorf("reasons after the install = %q, want %q", reasons, want)
				}
				return
			}
			if parent != nil || bytes != 0 || err == nil || len(reasons) != 0 {
				t.Fatalf("installParent = (%+v, %q, %d, %v), want no parent and an error", parent, reasons, bytes, err)
			}
			var failure *stageFailure
			isFailure := errors.As(err, &failure)
			if tc.outcome == "parent-missing" && (!isFailure || failure.outcome != tc.outcome) {
				t.Errorf("installParent error %q is not the parent-missing stage failure", err)
			}
			if tc.outcome == "source" && isFailure {
				t.Errorf("installParent error %q is the %s stage failure, want the unverified source path", err, failure.outcome)
			}
			lines := strings.Split(err.Error(), "\n")
			for _, reason := range want {
				if n := len(slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return line != reason })); n != 1 {
					t.Errorf("error holds %d lines %q, want 1; error:\n%s", n, reason, err)
				}
			}
			for _, line := range lines {
				if (strings.HasPrefix(line, "index-partial") || strings.HasPrefix(line, "index-unreadable")) && !slices.Contains(want, line) {
					t.Errorf("error line %q is not an expected typed reason; error:\n%s", line, err)
				}
			}
			for _, private := range []string{plantedPath, plantedLine} {
				if strings.Contains(err.Error(), private) {
					t.Errorf("error holds the store's text %q:\n%s", private, err)
				}
			}
		})
	}
}
