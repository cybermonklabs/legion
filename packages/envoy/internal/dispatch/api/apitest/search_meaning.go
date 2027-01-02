//go:build testhooks

package apitest

import (
	"context"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// EmbedWait is how long a query's vector takes, and EmbedDone when the last one came.
var EmbedWait time.Duration

// EmbedDone is in microseconds.
var EmbedDone atomic.Int64

type FakeEmbedder struct {
	Vectors          map[string][]float32
	Err              error
	ErrFor           map[embed.InputType]error
	HoldDocuments    atomic.Bool
	DocumentsHeld    chan struct{}
	ReleaseDocuments chan struct{}
	Holding          atomic.Int32

	CallsMu sync.Mutex
	Calls   int
}

func (f *FakeEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	f.CallsMu.Lock()
	f.Calls++
	f.CallsMu.Unlock()
	if inputType == embed.InputQuery {
		time.Sleep(EmbedWait)
		EmbedDone.Store(time.Now().UnixMicro())
	}
	if inputType == embed.InputDocument && f.HoldDocuments.Load() {
		f.Holding.Add(1)
		select {
		case f.DocumentsHeld <- struct{}{}:
		default:
		}
		select {
		case <-f.ReleaseDocuments:
		case <-ctx.Done():
		}
		f.Holding.Add(-1)
	}
	err := f.Err
	if e, ok := f.ErrFor[inputType]; ok {
		err = e
	}
	if err != nil {
		return nil, err
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if v, ok := f.Vectors[text]; ok {
			out[i] = v
		} else {
			out[i] = DefaultVector()
		}
	}
	return out, nil
}

// Identity and Limits are Bedrock's: the identity embedqueue records today for the vectors these
// tests embed.
func (f *FakeEmbedder) Identity() string     { return embed.BedrockModel }
func (f *FakeEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func AngledVector(similarity float64, axis int) []float32 {
	v := make([]float32, embed.Dimension)
	v[0] = float32(similarity)
	v[axis] = float32(math.Sqrt(1 - similarity*similarity))
	return v
}

func QueryVector() []float32 { return AngledVector(1, 1) }

func DefaultVector() []float32 { return AngledVector(0, 1) }

func IssueEmbeddingText(title, spec string) string {
	if strings.TrimSpace(spec) == "" {
		return title
	}
	return title + "\n\n" + spec + "\n"
}

func ApplySearchUpkeep(t testing.TB, database *store.Store) {
	t.Helper()
	leases := storetest.RawLeases(t, database.Pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	defer func() { cancel(); testwait.Receive(t, "the search upkeep worker to stop", done) }()
	testwait.Eventually(t, "committed issue texts to reach the embedding queue", func() bool {
		var ready bool
		if err := database.Pool.QueryRow(ctx, `select activated_at is not null
			and not exists (select from search_upkeep_marks where source=any($1)) from search_upkeep_state where id`,
			upkeep.OwnSources).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		return ready
	})
}

func HeldSearchQueue(t testing.TB, database *store.Store, embedder embed.Embedder) (embedqueue.Deps, func()) {
	t.Helper()
	deps := embedqueue.Deps{Store: database, Embedder: embedder, Holder: uuid.New()}
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, database.Pool), embedqueue.HoldName,
		deps.Holder, duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
	if err != nil || hold == nil {
		t.Fatalf("take the test queue hold: %v", err)
	}
	release := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := hold.Release(ctx); err != nil {
			t.Errorf("release the test queue hold: %v", err)
		}
	})
	testcleanup.Add(t, release)
	return deps, release
}

func ProcessAllPending(t testing.TB, database *store.Store, embedder embed.Embedder) {
	t.Helper()
	ApplySearchUpkeep(t, database)
	deps, release := HeldSearchQueue(t, database, embedder)
	defer release()
	for {
		succeeded, failed, blocked, _, err := embedqueue.ProcessBatch(context.Background(), deps)
		if err != nil {
			t.Fatalf("process pending embeddings: %v", err)
		}
		if succeeded+failed == 0 || blocked {
			return
		}
	}
}

func WindowTexts(t *testing.T, database *store.Store, kind, ownerKey string) map[string]string {
	t.Helper()
	WindowOwedItems(t, database)
	rows, err := database.Pool.Query(context.Background(),
		`select id, coalesce(q.text_snapshot, e.text_snapshot) from embeddings e full join embedding_queue q using (kind, id)
			where kind = $1 and split_part(id, '#', 1) = $2`, kind, ownerKey)
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	defer rows.Close()
	texts := map[string]string{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			t.Fatalf("scan a window of %s %s: %v", kind, ownerKey, err)
		}
		texts[strings.TrimPrefix(id, ownerKey+"#")] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	if len(texts) == 0 {
		t.Fatalf("%s %s holds no window; its blocks are not indexed", kind, ownerKey)
	}
	return texts
}

func WindowOwedItems(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemAsk} {
		owed, err := refs.ItemsOwedWindows(ctx, database.Pool, kind, "", 500)
		if err != nil {
			t.Fatalf("list the %ss owed their windows: %v", kind, err)
		}
		for _, id := range owed {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the window arm's transaction: %v", err)
			}
			written, err := refs.WriteItemWindows(ctx, tx, kind, id)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("window %s %s: %v", kind, id, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the window arm's transaction: %v", err)
			}
			if !written {
				t.Fatalf("the window arm wrote no window for %s %s", kind, id)
			}
		}
	}
}

func EmbedWindowsAs(t *testing.T, database *store.Store, embedder *FakeEmbedder, kind, ownerKey string, vector []float32) {
	t.Helper()
	for _, text := range WindowTexts(t, database, kind, ownerKey) {
		embedder.Vectors[text] = vector
	}
}

func AskPartID(t *testing.T, database *store.Store, askID string, position int) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(),
		`select block_id from ask_blocks where ask_id = $1::uuid and position = $2`, askID, position).Scan(&id); err != nil {
		t.Fatalf("read part %d of ask %s: %v", position, askID, err)
	}
	return id
}
