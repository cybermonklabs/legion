package codegraphbases

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPrepareWaitsForRecoveryAcrossEngines(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("checking the staging lock handoff requires Linux procfs")
	}
	for _, tc := range []struct {
		name          string
		foreignEngine bool
	}{
		{"same engine reuses owner base", false},
		{"foreign engine resumes selection", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			ownerCheckout, initial := prepareContractCheckout(t)
			waiterCheckout, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			prepareContractGit(t, ownerCheckout, "-c", "core.hooksPath=/dev/null", "worktree", "add", "--quiet", "--detach", waiterCheckout, initial.commit)
			ownerRevision := prepareContractCommit(t, ownerCheckout, "package owner\n", "owner recovery candidate")
			waiterRevision := prepareContractCommit(t, waiterCheckout, "package waiter\n", "waiter recovery candidate")
			ownerEngine := prepareContractIdentity(1000)
			waiterEngine := ownerEngine
			if tc.foreignEngine {
				waiterEngine = prepareContractIdentity(2000)
			}
			owner := seedPrepareContractBase(t, fake, ownerEngine, 3, ownerRevision, []byte("verified owner database"))
			waiter := seedPrepareContractBase(t, fake, waiterEngine, 4, waiterRevision, []byte("verified waiter database"))
			ownerIndex, waiterIndex := prepareContractIndexName(ownerEngine.index.Hash), prepareContractIndexName(waiterEngine.index.Hash)
			index := Index{Engine: owner.engine, Entries: []Entry{owner.entry}}
			if tc.foreignEngine {
				fake.putJSON(waiterIndex, Index{Engine: waiter.engine, Entries: []Entry{waiter.entry}})
			} else {
				index.Entries = append(index.Entries, waiter.entry)
			}

			c := prepareContractConsumer(t, objects)
			ownerRepo := prepareContractRepo(c, ownerEngine.index.Hash)
			waiterRepo := prepareContractRepo(c, waiterEngine.index.Hash)
			if room, err := hasFreeSpace(c.Root, owner.entry.Raw.Size+waiter.entry.Raw.Size); err != nil || !room {
				t.Fatalf("recovery fixture needs free space for both databases plus the reserve: room=%t err=%v", room, err)
			}
			var leases []*os.File
			heldSizes := make(map[string]int64)
			var heldBytes int64
			for _, sequence := range []int64{1, 2} {
				held := seedPrepareContractBase(t, fake, ownerEngine, sequence, initial, []byte("occupied base slot"))
				installSparseCapacityBase(t, ownerRepo, held)
				generation := held.entry.Generation
				leases = append(leases, lifecycleFlock(t, filepath.Join(ownerRepo, "bases", generation, "lease"), unix.LOCK_SH))
				index.Withdrawn = append(index.Withdrawn, generation)
				heldSizes[generation] = held.entry.Raw.Size
				heldBytes += held.entry.Raw.Size
			}
			fake.putJSON(ownerIndex, index)
			assertCapacityStore(t, ownerRepo, heldSizes, heldBytes)

			ownerTransfer, releaseOwner := make(chan struct{}), make(chan struct{})
			waiterReadIndex := make(chan struct{})
			var signalWaiterIndex sync.Once
			var ownerGETs, waiterGETs atomic.Int32
			fake.handleRequest = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || r.URL.Query().Get("alt") != "media" {
					return false
				}
				switch {
				case strings.HasSuffix(r.URL.Path, "/o/"+owner.entry.Database.Object):
					if ownerGETs.Add(1) == 1 {
						close(ownerTransfer)
						select {
						case <-releaseOwner:
						case <-r.Context().Done():
						}
					}
				case strings.HasSuffix(r.URL.Path, "/o/"+waiter.entry.Database.Object):
					waiterGETs.Add(1)
				case strings.HasSuffix(r.URL.Path, "/o/"+waiterIndex):
					select {
					case <-ownerTransfer:
						signalWaiterIndex.Do(func() { close(waiterReadIndex) })
					default:
					}
				}
				return false
			}

			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			var prepares sync.WaitGroup
			defer func() {
				cancel()
				prepares.Wait()
			}()
			type outcome struct {
				prepared Prepared
				err      error
			}
			startPrepare := func(checkout, engine string) <-chan outcome {
				finished := make(chan outcome, 1)
				prepares.Go(func() {
					prepared, err := c.prepareRepo(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine, []string{objectTestBucket})
					finished <- outcome{prepared, err}
				})
				return finished
			}
			ownerFinished := startPrepare(ownerCheckout, ownerEngine.index.Hash)
			select {
			case <-ownerTransfer:
			case got := <-ownerFinished:
				t.Fatalf("owner exited before its database GET: %+v, %v", got.prepared, got.err)
			case <-ctx.Done():
				t.Fatalf("owner did not start its database GET: %v", ctx.Err())
			}
			stage := filepath.Join(ownerRepo, "staging", owner.entry.Generation)
			lifecycleExists(t, filepath.Join(stage, "recovery"), true)
			wantRawSize := strconv.FormatInt(owner.entry.Raw.Size, 10) + "\n"
			if rawSize, err := os.ReadFile(filepath.Join(stage, "raw-size")); err != nil || string(rawSize) != wantRawSize {
				t.Fatalf("owner recovery raw-size = %q, want %q: %v", rawSize, wantRawSize, err)
			}
			lifecycleExists(t, filepath.Join(ownerRepo, "bases", owner.entry.Generation), false)
			for generation := range heldSizes {
				lifecycleExists(t, filepath.Join(ownerRepo, "bases", generation, "withdrawn"), true)
			}

			beforeWaiter := len(fake.history())
			waiterFinished := startPrepare(waiterCheckout, waiterEngine.index.Hash)
			select {
			case <-waiterReadIndex:
			case got := <-waiterFinished:
				t.Fatalf("waiting prepare exited before reading its index: %+v, %v", got.prepared, got.err)
			case <-ctx.Done():
				t.Fatalf("waiting prepare did not read its index: %v", ctx.Err())
			}
			fetchLock, err := lockRepo(ctx, c.Root, objectTestRepo)
			if err != nil {
				t.Fatalf("waiting prepare did not release fetch.lock during owner recovery: %v", err)
			}
			assertPrepareContractStageWaiter(t, fetchLock, filepath.Join(stage, "staging.lock"))
			if got := waiterGETs.Load(); got != 0 {
				t.Fatalf("waiting prepare requested its database %d times during owner recovery", got)
			}
			assertCapacityDownloads(t, fake.history()[beforeWaiter:])
			lifecycleExists(t, filepath.Join(waiterRepo, "staging", waiter.entry.Generation), false)
			for _, lease := range leases {
				lifecycleRelease(t, lease)
			}
			close(releaseOwner)

			select {
			case got := <-ownerFinished:
				want := Prepared{Generation: owner.entry.Generation, Store: filepath.Join(c.Root, ownerEngine.index.Hash), DownloadedBytes: owner.entry.Database.Size}
				if got.err != nil || got.prepared != want {
					t.Fatalf("owner prepare = %+v, %v, want %+v", got.prepared, got.err, want)
				}
			case <-ctx.Done():
				t.Fatalf("owner prepare did not finish after its database response: %v", ctx.Err())
			}
			assertPrepareContractBase(t, filepath.Join(ownerRepo, "bases", owner.entry.Generation), owner)
			assertPrepareContractRegistration(t, ownerRepo, ownerCheckout, owner)

			wantFixture := owner
			var wantBytes int64
			wantDownloads := []Entry{owner.entry}
			if tc.foreignEngine {
				wantFixture = waiter
				wantBytes = waiter.entry.Database.Size
				wantDownloads = append(wantDownloads, waiter.entry)
				lifecycleExists(t, filepath.Join(waiterRepo, "bases", owner.entry.Generation), false)
			}
			select {
			case got := <-waiterFinished:
				want := Prepared{Generation: wantFixture.entry.Generation, Store: filepath.Join(c.Root, waiterEngine.index.Hash), DownloadedBytes: wantBytes}
				if got.err != nil {
					t.Fatalf("waiting prepare after owner installed %s returned %v, want generation %s (waiter database GETs=%d)", owner.entry.Generation, got.err, want.Generation, waiterGETs.Load())
				}
				if got.prepared != want {
					t.Fatalf("waiting prepare = %+v, want %+v", got.prepared, want)
				}
			case <-ctx.Done():
				t.Fatalf("waiting prepare remained blocked after owner recovery: %v", ctx.Err())
			}
			assertPrepareContractBase(t, filepath.Join(waiterRepo, "bases", wantFixture.entry.Generation), wantFixture)
			assertPrepareContractRegistration(t, waiterRepo, waiterCheckout, wantFixture)
			assertCapacityDownloads(t, fake.history(), wantDownloads...)
			assertPrepareContractNoStaging(t, ownerRepo)
			assertPrepareContractNoStaging(t, waiterRepo)
		})
	}
}
