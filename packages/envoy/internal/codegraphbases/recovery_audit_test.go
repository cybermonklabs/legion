package codegraphbases

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
		holdLeases    bool
	}{
		{name: "same engine reuses owner base"},
		{name: "foreign engine resumes selection", foreignEngine: true},
		{name: "foreign engine refuses fourth base with held leases", foreignEngine: true, holdLeases: true},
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
			waiterRaw := []byte("verified waiter database")
			if tc.holdLeases {
				waiterRaw = bytes.Repeat(waiterRaw, 4)
			}
			waiter := seedPrepareContractBase(t, fake, waiterEngine, 4, waiterRevision, waiterRaw)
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
					prepared, err := c.prepareRepo(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine, []string{objectTestBucket}, objectTestBucket)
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
			stageLock := filepath.Join(stage, "staging.lock")
			var ownerStageFD int
			if tc.foreignEngine {
				ownerStageFD = recoveryStageOwnerFD(t, stageLock)
			}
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
			assertPrepareContractStageWaiter(t, fetchLock, stageLock)
			if got := waiterGETs.Load(); got != 0 {
				t.Fatalf("waiting prepare requested its database %d times during owner recovery", got)
			}
			assertCapacityDownloads(t, fake.history()[beforeWaiter:])
			lifecycleExists(t, filepath.Join(waiterRepo, "staging", waiter.entry.Generation), false)
			var stageHold *os.File
			if tc.foreignEngine {
				fd, err := unix.FcntlInt(uintptr(ownerStageFD), unix.F_DUPFD_CLOEXEC, 0)
				if err != nil {
					t.Fatalf("retain owner staging lock across installation: %v", err)
				}
				stageHold = os.NewFile(uintptr(fd), stageLock)
				defer stageHold.Close()
			}
			if !tc.holdLeases {
				for _, lease := range leases {
					lifecycleRelease(t, lease)
				}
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
			ownerBase := filepath.Join(ownerRepo, "bases", owner.entry.Generation)
			assertPrepareContractBase(t, ownerBase, owner)
			assertPrepareContractRegistration(t, ownerRepo, ownerCheckout, owner)
			if tc.foreignEngine {
				ownerLease := filepath.Join(ownerBase, "lease")
				assertRecoveryExclusiveLock(t, ownerLease, nil)
				leases = append(leases, lifecycleFlock(t, ownerLease, unix.LOCK_SH))
			}

			if tc.holdLeases {
				heldSizes[owner.entry.Generation] = owner.entry.Raw.Size
				heldBytes += owner.entry.Raw.Size
				assertRecoveryExclusiveLock(t, filepath.Join(ownerBase, "staging.lock"), unix.EWOULDBLOCK)
				for _, lease := range leases {
					assertRecoveryExclusiveLock(t, lease.Name(), unix.EWOULDBLOCK)
				}
				assertCapacityStore(t, ownerRepo, heldSizes, heldBytes)
				assertRecoveryEmptyWaiterStore(t, waiterRepo)
				if waiter.entry.Raw.Size < heldBytes {
					t.Fatalf("fixture would exceed the byte limit too: installed %d raw bytes, proposed %d", heldBytes, waiter.entry.Raw.Size)
				}
				if room, err := hasFreeSpace(c.Root, waiter.entry.Raw.Size); err != nil || !room {
					t.Fatalf("fixture needs free space for the waiter database plus the reserve: room=%t err=%v", room, err)
				}
				t.Logf("before foreign-engine admission: three leased bases %v, %d raw bytes installed, %d proposed", heldSizes, heldBytes, waiter.entry.Raw.Size)
			}
			if stageHold != nil {
				if err := stageHold.Close(); err != nil {
					t.Fatalf("release the waiter from the installed owner's staging lock: %v", err)
				}
			}

			var got outcome
			select {
			case got = <-waiterFinished:
			case <-ctx.Done():
				t.Fatalf("waiting prepare remained blocked after owner recovery: %v", ctx.Err())
			}
			if tc.holdLeases {
				for _, lease := range leases {
					assertRecoveryExclusiveLock(t, lease.Name(), unix.EWOULDBLOCK)
				}
				assertCapacityStore(t, ownerRepo, heldSizes, heldBytes)
				if got.err == nil && got.prepared.Generation == waiter.entry.Generation {
					assertPrepareContractBase(t, filepath.Join(waiterRepo, "bases", waiter.entry.Generation), waiter)
					assertCapacityStore(t, waiterRepo, map[string]int64{waiter.entry.Generation: waiter.entry.Raw.Size}, waiter.entry.Raw.Size)
					assertCapacityDownloads(t, fake.history(), owner.entry, waiter.entry)
					t.Fatalf("foreign-engine prepare admitted a fourth retained generation: %+v, waiter database GETs=%d", got.prepared, waiterGETs.Load())
				}
				if got.prepared != (Prepared{}) || !errors.Is(got.err, ErrBaseMissing) {
					t.Errorf("foreign-engine prepare with three leased bases = %+v, %v, want empty Prepared and ErrBaseMissing", got.prepared, got.err)
				}
				if n := waiterGETs.Load(); n != 0 {
					t.Errorf("waiter database GETs = %d, want 0", n)
				}
				assertRecoveryEmptyWaiterStore(t, waiterRepo)
				assertCapacityDownloads(t, fake.history(), owner.entry)
				return
			}

			wantFixture := owner
			var wantBytes int64
			wantDownloads := []Entry{owner.entry}
			if tc.foreignEngine {
				wantFixture = waiter
				wantBytes = waiter.entry.Database.Size
				wantDownloads = append(wantDownloads, waiter.entry)
				lifecycleExists(t, filepath.Join(waiterRepo, "bases", owner.entry.Generation), false)
			}
			want := Prepared{Generation: wantFixture.entry.Generation, Store: filepath.Join(c.Root, waiterEngine.index.Hash), DownloadedBytes: wantBytes}
			if got.err != nil {
				t.Fatalf("waiting prepare after owner installed %s returned %v, want generation %s (waiter database GETs=%d)", owner.entry.Generation, got.err, want.Generation, waiterGETs.Load())
			}
			if got.prepared != want {
				t.Fatalf("waiting prepare = %+v, want %+v", got.prepared, want)
			}
			assertPrepareContractBase(t, filepath.Join(waiterRepo, "bases", wantFixture.entry.Generation), wantFixture)
			assertPrepareContractRegistration(t, waiterRepo, waiterCheckout, wantFixture)
			assertCapacityDownloads(t, fake.history(), wantDownloads...)
			assertPrepareContractNoStaging(t, ownerRepo)
			assertPrepareContractNoStaging(t, waiterRepo)
		})
	}
}

func recoveryStageOwnerFD(t *testing.T, path string) int {
	t.Helper()
	lock, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	const procFD = "/proc/self/fd"
	descriptors, err := os.ReadDir(procFD)
	if err != nil {
		t.Fatal(err)
	}
	fd := -1
	for _, descriptor := range descriptors {
		info, err := os.Stat(filepath.Join(procFD, descriptor.Name()))
		if err != nil || !os.SameFile(lock, info) {
			continue
		}
		if fd != -1 {
			t.Fatalf("multiple descriptors opened the owner staging lock %s before the waiter started", path)
		}
		fd, err = strconv.Atoi(descriptor.Name())
		if err != nil {
			t.Fatal(err)
		}
	}
	if fd == -1 {
		t.Fatalf("no descriptor held the owner staging lock %s before the waiter started", path)
	}
	return fd
}

func assertRecoveryExclusiveLock(t *testing.T, path string, want error) {
	t.Helper()
	probe, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if err := unix.Flock(int(probe.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, want) {
		t.Fatalf("exclusive lock probe for %s returned %v, want %v", path, err, want)
	}
}

func assertRecoveryEmptyWaiterStore(t *testing.T, repoDir string) {
	t.Helper()
	bases, err := os.ReadDir(filepath.Join(repoDir, "bases"))
	if len(bases) != 0 || (err != nil && !errors.Is(err, os.ErrNotExist)) {
		t.Fatalf("waiter installed bases = %v, %v, want empty", bases, err)
	}
	assertPrepareContractNoStaging(t, repoDir)
}

func TestPrepareAfterFailedRecoveryReservation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("checking the staging lock handoff requires Linux procfs")
	}
	for _, tc := range []struct {
		name          string
		foreignEngine bool
	}{
		{"same-engine-base-missing", false},
		{"foreign-engine-resumes-selection", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			ownerCheckout, ownerRevision := prepareContractCheckout(t)
			waiterCheckout, waiterRevision := prepareContractCheckout(t)
			ownerEngine := prepareContractIdentity(1000)
			waiterEngine := ownerEngine
			if tc.foreignEngine {
				waiterEngine = prepareContractIdentity(2000)
			}
			owner := seedPrepareContractBase(t, fake, ownerEngine, 3, ownerRevision, []byte("owner database"))
			waiter := seedPrepareContractBase(t, fake, waiterEngine, 4, waiterRevision, []byte("waiter database"))
			c := prepareContractConsumer(t, objects)
			ownerRepo := prepareContractRepo(c, owner.engine.Hash)
			waiterRepo := prepareContractRepo(c, waiter.engine.Hash)
			index := Index{Engine: owner.engine, Entries: []Entry{owner.entry}}
			for _, sequence := range []int64{1, 2} {
				held := seedPrepareContractBase(t, fake, ownerEngine, sequence, ownerRevision, []byte("occupied base slot"))
				installSparseCapacityBase(t, ownerRepo, held)
				lifecycleFlock(t, filepath.Join(ownerRepo, "bases", held.entry.Generation, "lease"), unix.LOCK_SH)
				index.Withdrawn = append(index.Withdrawn, held.entry.Generation)
			}
			fake.putJSON(prepareContractIndexName(owner.engine.Hash), index)

			const refusal = "owner recovery database refused"
			ownerTransfer, releaseOwner := make(chan struct{}), make(chan struct{})
			waiterReadIndex := make(chan struct{})
			waiterIndexName := prepareContractIndexName(waiter.engine.Hash)
			var readIndexOnce sync.Once
			var ownerGETs atomic.Int32
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || r.URL.Query().Get("alt") != "media" {
					return false
				}
				if strings.HasSuffix(r.URL.Path, "/o/"+owner.entry.Database.Object) {
					if ownerGETs.Add(1) == 1 {
						close(ownerTransfer)
					}
					select {
					case <-releaseOwner:
						storageTestHTTPError(w, http.StatusForbidden, refusal)
					case <-r.Context().Done():
					}
					return true
				}
				if strings.HasSuffix(r.URL.Path, "/o/"+waiterIndexName) {
					select {
					case <-ownerTransfer:
						readIndexOnce.Do(func() { close(waiterReadIndex) })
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
			startPrepare := func(consumer Consumer, checkout, engine string) <-chan outcome {
				done := make(chan outcome, 1)
				prepares.Go(func() {
					prepared, err := consumer.prepareRepo(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine, []string{objectTestBucket}, objectTestBucket)
					done <- outcome{prepared, err}
				})
				return done
			}
			var ownerLog bytes.Buffer
			ownerConsumer := c
			ownerConsumer.Log = &ownerLog
			ownerDone := startPrepare(ownerConsumer, ownerCheckout, owner.engine.Hash)
			select {
			case <-ownerTransfer:
			case got := <-ownerDone:
				t.Fatalf("owner prepare exited before its database GET: %+v, %v", got.prepared, got.err)
			case <-ctx.Done():
				t.Fatalf("owner prepare did not start its database GET: %v", ctx.Err())
			}
			stage := filepath.Join(ownerRepo, "staging", owner.entry.Generation)
			lifecycleExists(t, filepath.Join(stage, "recovery"), true)
			ownerBase := filepath.Join(ownerRepo, "bases", owner.entry.Generation)
			lifecycleExists(t, ownerBase, false)

			waiterIndex := Index{Engine: waiter.engine, Entries: []Entry{waiter.entry}}
			if !tc.foreignEngine {
				waiterIndex.Withdrawn = index.Withdrawn
			}
			fake.putJSON(waiterIndexName, waiterIndex)
			beforeWaiter := len(fake.history())
			waiterDone := startPrepare(c, waiterCheckout, waiter.engine.Hash)
			select {
			case <-waiterReadIndex:
			case got := <-waiterDone:
				t.Fatalf("waiting prepare exited before reading its index: %+v, %v", got.prepared, got.err)
			case <-ctx.Done():
				t.Fatalf("waiting prepare did not read its index: %v", ctx.Err())
			}
			fetchLock, err := lockRepo(ctx, c.Root, objectTestRepo)
			if err != nil {
				t.Fatalf("waiting prepare did not release fetch.lock: %v", err)
			}
			assertPrepareContractStageWaiter(t, fetchLock, filepath.Join(stage, "staging.lock"))
			assertCapacityDownloads(t, fake.history()[beforeWaiter:])
			lifecycleExists(t, filepath.Join(waiterRepo, "staging", waiter.entry.Generation), false)
			close(releaseOwner)

			select {
			case got := <-ownerDone:
				if got.err == nil || errors.Is(got.err, ErrBaseMissing) || got.prepared != (Prepared{}) ||
					!strings.Contains(got.err.Error(), refusal) || !strings.Contains(ownerLog.String(), refusal) {
					t.Fatalf("owner prepare = %+v, %v with log %q, want the database refusal %q", got.prepared, got.err, ownerLog.String(), refusal)
				}
			case <-ctx.Done():
				t.Fatalf("owner prepare did not finish after the database refusal: %v", ctx.Err())
			}
			if got := ownerGETs.Load(); got != 1 {
				t.Fatalf("owner database GETs = %d, want 1", got)
			}
			lifecycleExists(t, ownerBase, false)

			var got outcome
			select {
			case got = <-waiterDone:
			case <-ctx.Done():
				t.Fatalf("waiting prepare did not finish after the database refusal: %v", ctx.Err())
			}
			waiterBase := filepath.Join(waiterRepo, "bases", waiter.entry.Generation)
			if tc.foreignEngine {
				want := Prepared{
					Generation:      waiter.entry.Generation,
					Store:           filepath.Join(c.Root, waiter.engine.Hash),
					DownloadedBytes: waiter.entry.Database.Size,
				}
				if got.err != nil || got.prepared != want {
					t.Fatalf("foreign-engine prepare after failed recovery %s = %+v, %v, want %+v", owner.entry.Generation, got.prepared, got.err, want)
				}
				assertCapacityDownloads(t, fake.history()[beforeWaiter:], waiter.entry)
				assertPrepareContractBase(t, waiterBase, waiter)
				assertPrepareContractRegistration(t, waiterRepo, waiterCheckout, waiter)
				assertPrepareContractNoStaging(t, waiterRepo)
			} else {
				if !errors.Is(got.err, ErrBaseMissing) || got.prepared != (Prepared{}) {
					t.Fatalf("same-engine prepare after failed recovery %s = %+v, %v, want base missing", owner.entry.Generation, got.prepared, got.err)
				}
				assertCapacityDownloads(t, fake.history()[beforeWaiter:])
				lifecycleExists(t, waiterBase, false)
			}
			assertPrepareContractNoStaging(t, ownerRepo)
		})
	}
}

//nolint:paralleltest // install and syncDirectoryFile read the testhooks globals installBoundary and directorySyncForTest, which other tests set
func TestRecoveryReservationWaitEndsWithTheCallersContext(t *testing.T) {
	const callerDeadline = 15 * time.Minute
	late := callerDeadline - time.Second
	type ownerEnd int
	const (
		ownerInstalls ownerEnd = iota
		ownerAbandons
		ownerExits
	)
	for _, tc := range []struct {
		name     string
		waitFor  string
		deadline time.Duration
		release  time.Duration
		end      ownerEnd
	}{
		{name: "prompt_install_reaches_same_generation_waiter", waitFor: objectTestGeneration, deadline: callerDeadline, end: ownerInstalls},
		{name: "late_install_reaches_same_generation_waiter", waitFor: objectTestGeneration, deadline: callerDeadline, release: late, end: ownerInstalls},
		{name: "prompt_install_reaches_recovery_waiter", waitFor: objectTestOtherGeneration, deadline: callerDeadline, end: ownerInstalls},
		{name: "late_install_reaches_recovery_waiter", waitFor: objectTestOtherGeneration, deadline: callerDeadline, release: late, end: ownerInstalls},
		{name: "prompt_abandonment_reports_base_missing", waitFor: objectTestOtherGeneration, deadline: callerDeadline, end: ownerAbandons},
		{name: "late_abandonment_reports_base_missing", waitFor: objectTestOtherGeneration, deadline: callerDeadline, release: late, end: ownerAbandons},
		{name: "prompt_owner_exit_reports_base_missing", waitFor: objectTestOtherGeneration, deadline: callerDeadline, end: ownerExits},
		{name: "late_owner_exit_reports_base_missing", waitFor: objectTestOtherGeneration, deadline: callerDeadline, release: late, end: ownerExits},
		{name: "early_caller_deadline_ends_wait", waitFor: objectTestOtherGeneration, deadline: 30 * time.Second, release: callerDeadline, end: ownerAbandons},
		{name: "caller_deadline_ends_wait", waitFor: objectTestOtherGeneration, deadline: callerDeadline, release: callerDeadline + time.Second, end: ownerAbandons},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := Consumer{Root: t.TempDir()}
				checkout := t.TempDir()
				identity := prepareContractIdentity(1000)
				engine := identity.index.Hash
				repoDir := prepareContractRepo(c, engine)
				raw := []byte("recovery handoff graph")
				publishedAt := time.Now()
				entry := Entry{
					RepositoryID: objectTestRepositoryID, Generation: objectTestGeneration, Commit: objectTestCommit, Tree: objectTestTree,
					Created: publishedAt.Add(-time.Minute), PublishedAt: publishedAt, Run: "fixture", RunSequence: 2, Kind: "full", Raw: objectTestDigest(raw),
				}
				stage, err := reserve(repoDir, entry, true)
				if err != nil {
					t.Fatal(err)
				}
				defer stage.close()
				best := candidate{id: entry.Generation, bucket: objectTestBucket, entry: entry}
				if tc.waitFor != entry.Generation {
					other := Entry{RepositoryID: objectTestRepositoryID, Generation: tc.waitFor, Raw: Digest{Size: 1}}
					best = candidate{id: other.Generation, bucket: objectTestBucket, entry: other}
				}

				started := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), tc.deadline)
				defer cancel()
				lock, err := lockRepo(ctx, c.Root, objectTestRepo)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				type outcome struct {
					prepared Prepared
					resume   bool
					err      error
				}
				done := make(chan outcome, 1)
				go func() {
					prepared, resume, err := c.tryRemote(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine, objectTestBucket, best, candidate{}, lock)
					done <- outcome{prepared, resume, err}
				}()
				synctest.Wait()
				select {
				case got := <-done:
					t.Fatalf("waiting prepare returned before it waited on the owner's staging lock: %+v", got)
				default:
				}
				var got outcome
				returned := true
				select {
				case got = <-done:
				case <-time.After(tc.release):
					returned = false
				}
				elapsed := time.Since(started)

				if tc.deadline < tc.release {
					if !returned {
						stage.close()
						got = <-done
						t.Fatalf("waiting prepare outlived the caller's deadline %s while the owner held the staging lock; after the owner left at %s it returned %+v, resume=%t, err=%v",
							tc.deadline, elapsed, got.prepared, got.resume, got.err)
					}
					if !errors.Is(got.err, context.DeadlineExceeded) || !errors.Is(ctx.Err(), context.DeadlineExceeded) || elapsed != tc.deadline {
						t.Fatalf("wait ended after %s with %v (caller context: %v), want the caller's context.DeadlineExceeded at its deadline %s",
							elapsed, got.err, ctx.Err(), tc.deadline)
					}
					if got.resume || got.prepared != (Prepared{}) {
						t.Fatalf("wait that ended at the caller's deadline returned %+v, resume=%t, want no selection or retry", got.prepared, got.resume)
					}
					fd, err := tryGenerationLock(filepath.Join(stage.dir, "staging.lock"))
					if err == nil {
						unix.Close(fd)
					}
					if !errors.Is(err, unix.EWOULDBLOCK) {
						t.Fatalf("owner staging lock after the caller's deadline = %v, want it held by the owner", err)
					}
					return
				}

				if returned {
					t.Fatalf("waiting prepare returned after %s, before the owner released the staging lock at %s and the caller's deadline at %s: %+v, resume=%t, err=%v",
						elapsed, tc.release, tc.deadline, got.prepared, got.resume, got.err)
				}
				if tc.end == ownerExits {
					if err := stage.file.Close(); err != nil {
						t.Fatal(err)
					}
				} else {
					ownerLock, err := lockRepo(ctx, c.Root, objectTestRepo)
					if err != nil {
						t.Fatalf("waiting prepare kept the fetch lock while it waited on the staging lock: %v", err)
					}
					if tc.end == ownerInstalls {
						manifest := Manifest{
							Repo: objectTestRepo, RepositoryID: entry.RepositoryID, Generation: entry.Generation,
							Commit: entry.Commit, Tree: entry.Tree, Engine: identity.manifest,
						}
						if err := writeJSONFile(filepath.Join(stage.dir, "manifest.json"), manifest); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(filepath.Join(stage.dir, "codegraph.db"), raw, 0400); err != nil {
							t.Fatal(err)
						}
						lifecycleWrite(t, filepath.Join(stage.dir, "lease"), "")
						lifecycleWrite(t, filepath.Join(stage.dir, "source-bucket"), objectTestBucket+"\n")
						if err := install(repoDir, entry, stage.dir); err != nil {
							t.Fatal(err)
						}
					}
					stage.close()
					if err := ownerLock.Close(); err != nil {
						t.Fatal(err)
					}
				}
				got = <-done

				registration := filepath.Join(repoDir, "overlays", prepareRegistrationName(checkout, entry.Generation))
				if tc.end == ownerInstalls {
					want := Prepared{Generation: entry.Generation, Store: filepath.Join(c.Root, engine)}
					if got.err != nil || got.resume || got.prepared != want {
						t.Fatalf("waiting prepare after the owner installed %s at %s = %+v, resume=%t, err=%v, want %+v",
							entry.Generation, tc.release, got.prepared, got.resume, got.err, want)
					}
					if body, err := os.ReadFile(filepath.Join(repoDir, "newest")); err != nil || string(body) != entry.Generation+"\n" {
						t.Fatalf("newest after the handoff = %q, %v, want %s", body, err, entry.Generation)
					}
					lifecycleExists(t, registration, true)
					return
				}
				if !errors.Is(got.err, ErrBaseMissing) || got.resume || got.prepared != (Prepared{}) {
					t.Fatalf("waiting prepare after the owner left at %s without installing = %+v, resume=%t, err=%v, want base missing",
						tc.release, got.prepared, got.resume, got.err)
				}
				lifecycleExists(t, filepath.Join(repoDir, "bases", entry.Generation), false)
				lifecycleExists(t, registration, false)
			})
		})
	}
}

func TestRecoveryReservationHandoffHonorsCancellation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wantResume bool
		wantErr    error
	}{
		{name: "live-foreign-waiter", wantResume: true},
		{name: "canceled-foreign-waiter", wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Consumer{Root: t.TempDir()}
			checkout := t.TempDir()
			ownerEngine := prepareContractIdentity(1000).index.Hash
			waiterEngine := prepareContractIdentity(2000).index.Hash
			entry := Entry{RepositoryID: objectTestRepositoryID, Generation: objectTestGeneration, Raw: Digest{Size: 1}}
			best := candidate{id: entry.Generation, bucket: objectTestBucket, entry: entry}

			stage, err := reserve(prepareContractRepo(c, ownerEngine), entry, true)
			if err != nil {
				t.Fatal(err)
			}
			defer stage.close()
			fd, err := tryGenerationLock(filepath.Join(stage.dir, "staging.lock"))
			if err == nil {
				unix.Close(fd)
			}
			if !errors.Is(err, unix.EWOULDBLOCK) {
				t.Fatalf("owner staging lock before release = %v, want it held by the owner", err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lock, err := lockRepo(ctx, c.Root, objectTestRepo)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if tc.wantErr == context.Canceled {
				cancel()
			}
			lifecycleRelease(t, stage.file)
			prepared, resume, err := c.tryRemote(ctx, checkout, objectTestRepo, objectTestRepositoryID, waiterEngine, objectTestBucket, best, candidate{}, lock)
			if prepared != (Prepared{}) || resume != tc.wantResume || !errors.Is(err, tc.wantErr) {
				t.Fatalf("foreign recovery handoff = %+v, resume=%t, err=%v, want empty prepared, resume=%t, err=%v",
					prepared, resume, err, tc.wantResume, tc.wantErr)
			}
		})
	}
}

func TestRecoveryHandoffValidatesSelectedSupplierBeforeAdvancingNewest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		receipt string
	}{
		{name: "valid_supplier", receipt: objectTestBucket + "\n"},
		{name: "legacy_absence"},
		{name: "malformed_selected_supplier", receipt: "invalid bucket\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := Consumer{Root: t.TempDir()}
				checkout := t.TempDir()
				identity := prepareContractIdentity(1000)
				engine := identity.index.Hash
				repoDir := prepareContractRepo(c, engine)
				prior := filepath.Join(repoDir, "bases", objectTestOtherGeneration)
				rev := prepareContractRevision{commit: objectTestCommit, tree: objectTestTree}
				publishedAt := time.Now()
				writeNarrowAuditBase(t, repoDir, objectTestBucket, identity, rev, objectTestOtherGeneration, publishedAt.Add(-time.Minute))
				priorManifest, err := readJSONFile[Manifest](filepath.Join(prior, "manifest.json"))
				if err != nil {
					t.Fatal(err)
				}
				priorManifest.RepositoryID = 0
				if err := writeJSONFile(filepath.Join(prior, "manifest.json"), priorManifest); err != nil {
					t.Fatal(err)
				}
				if _, err := localManifest(prior, objectTestRepo, objectTestRepositoryID, engine, objectTestOtherGeneration); !errors.Is(err, errUnboundInstalledManifest) {
					t.Fatalf("prior newest must be structurally valid and unbound: %v", err)
				}
				newest := filepath.Join(repoDir, "newest")
				lifecycleWrite(t, newest, objectTestOtherGeneration+"\n")

				raw := []byte("sealed recovery graph")
				entry := Entry{
					RepositoryID: objectTestRepositoryID, Generation: objectTestGeneration, Commit: rev.commit, Tree: rev.tree,
					Created: publishedAt.Add(-time.Minute), PublishedAt: publishedAt, Run: "fixture", RunSequence: 2, Kind: "full", Raw: objectTestDigest(raw),
				}
				stage, err := reserve(repoDir, entry, true)
				if err != nil {
					t.Fatal(err)
				}
				defer stage.close()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				lock, err := lockRepo(ctx, c.Root, objectTestRepo)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()

				type outcome struct {
					prepared Prepared
					resume   bool
					err      error
				}
				done := make(chan outcome, 1)
				go func() {
					best := candidate{id: entry.Generation, bucket: objectTestBucket, entry: entry}
					prepared, resume, err := c.tryRemote(ctx, checkout, objectTestRepo, objectTestRepositoryID, engine, objectTestBucket, best, candidate{}, lock)
					done <- outcome{prepared, resume, err}
				}()
				synctest.Wait()
				select {
				case got := <-done:
					t.Fatalf("waiter returned before the owner released its recovery reservation: %+v", got)
				default:
				}
				ownerLock, err := lockRepo(ctx, c.Root, objectTestRepo)
				if err != nil {
					t.Fatalf("waiter did not release the fetch lock: %v", err)
				}
				defer ownerLock.Close()
				base := filepath.Join(repoDir, "bases", entry.Generation)
				lifecycleExists(t, base, false)

				manifest := Manifest{
					Repo: objectTestRepo, RepositoryID: entry.RepositoryID, Generation: entry.Generation,
					Commit: entry.Commit, Tree: entry.Tree, Engine: identity.manifest,
				}
				if err := writeJSONFile(filepath.Join(stage.dir, "manifest.json"), manifest); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(stage.dir, "codegraph.db"), raw, 0400); err != nil {
					t.Fatal(err)
				}
				lifecycleWrite(t, filepath.Join(stage.dir, "lease"), "")
				if tc.receipt != "" {
					lifecycleWrite(t, filepath.Join(stage.dir, "source-bucket"), tc.receipt)
				}
				if err := install(repoDir, entry, stage.dir); err != nil {
					t.Fatal(err)
				}
				if err := ownerLock.Close(); err != nil {
					t.Fatal(err)
				}
				lifecycleRelease(t, stage.file)

				got := <-done
				body, err := os.ReadFile(newest)
				if err != nil {
					t.Fatal(err)
				}
				registration := filepath.Join(repoDir, "overlays", prepareRegistrationName(checkout, entry.Generation))
				if tc.name == "malformed_selected_supplier" {
					if got.prepared != (Prepared{}) || got.resume || got.err == nil ||
						!strings.Contains(got.err.Error(), "source-bucket") || string(body) != objectTestOtherGeneration+"\n" {
						t.Fatalf("handoff accepted malformed selected supplier: prepared=%+v resume=%t err=%v newest=%q", got.prepared, got.resume, got.err, body)
					}
					lifecycleExists(t, registration, false)
					return
				}
				want := Prepared{Generation: entry.Generation, Store: filepath.Join(c.Root, engine)}
				if got.err != nil || got.resume || got.prepared != want || string(body) != entry.Generation+"\n" {
					t.Fatalf("handoff of usable generation = %+v, want %+v and newest %q, got newest %q", got, want, entry.Generation, body)
				}
				lifecycleExists(t, registration, true)
			})
		})
	}
}
