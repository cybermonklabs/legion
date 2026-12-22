package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The lines of a process's own log the row below reads, as the binary writes them.
const (
	// registeredLine is joinRegistry's, once the process's row is written.
	registeredLine = `msg="dispatch: registered this server process"`
	// embeddingQueueLaunchLine is startEmbeddingQueue's synchronous log on the boot goroutine.
	embeddingQueueLaunchLine = `msg="dispatch: starting embedding queue"`
	// coveragePassLine is the embedding queue's boot coverage pass (embedqueue.Cover), which
	// names the identity the process looked up as active (activeIdentity) and how many other
	// identities' vectors it dropped (foreignVectorsDropped). Both INFO lines of the pass hold it:
	// the one with the search coverage counts and the one logged while the counts loop has not
	// filled them yet, since the pass can run before that loop's first fill.
	coveragePassLine = `level=INFO msg="dispatch embedqueue: coverage pass`
)

// seededEmbeddedAt is when every seeded vector says it was embedded: long before the row runs,
// so a vector the row's processes dropped and embedded again is told from the one seeded.
var seededEmbeddedAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

// retiredIdentity is the identity embedder_active records when the row starts: an embedder no
// process of the row is configured with, as one a fleet ran before every process carrying it
// left.
const retiredIdentity = "azure:retired.example/embed-v-4-0"

// Two processes that start at once with different embedders, while no live process carries an
// embedder identity, agree on one active identity and drop none of its vectors.
// Each process's queue embeds and drops only while its identity is the active one, which it
// looks up over the live registry rows and, when no live row carries an identity, takes as its
// own (embedqueue, active.go).
//
// The test holds both processes in their registration together, as a live peer whose signing
// keys they do not share holds a deploy's processes (processes.Register's wait): a server_processes
// row of a key neither holds, carrying no embedder identity, stamped an hour ahead so it stays
// live without a heartbeat. Once both processes have logged that they wait on that peer, the
// test deletes the peer's row, as its own deregistration does, and both register. Each process
// logs its queue launch synchronously on the boot goroutine, so an early launch is detected even
// if its queue goroutine does not run until after registration.
//
// The database holds three vectors of each process's identity, windows of no comment, which no
// step of the coverage pass but the identity steps touches, and embedder_active records an
// identity neither process carries. Then:
//   - each process launched its queue and ran its coverage pass after it registered, which is
//     the order serve has (startup_http.go);
//   - the identity each process's pass names active is one a process carries, and every seeded
//     vector of it is the one seeded: neither process dropped the vectors of an identity a
//     process found active. The process whose identity is active drops the other identity's
//     vectors as its pass exists to, so those are not read;
//   - a process whose pass names the other identity active dropped nothing;
//   - both passes name one active identity, and embedder_active records it.
func TestTwoProcessesStartingAtOnceWithDifferentEmbeddersAgreeOnOneAndKeepItsVectors(t *testing.T) {
	// Not parallel: both refusals must be observed and the peer deleted before either process
	// gives up admission, processes.LiveWindow and one processes.HeartbeatInterval after its
	// first refusal, on the wall clock.
	//
	// Both processes run at once, so the test reserves both slots before its first start, and
	// neither start sets requireRunsAlone's marker in the environment cmdtest.Build's memo key holds.
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	fake := startAzureEmbeddingsFake(t)
	ctx := context.Background()

	if _, err := database.Pool.Exec(ctx, `insert into embedder_active (identity) values ($1)`, retiredIdentity); err != nil {
		t.Fatalf("record the retired identity active: %v", err)
	}
	seeded := map[string][]string{}
	for _, deployment := range []string{"embed-x", "embed-y"} {
		identity := fake.identity(t, deployment)
		seeded[identity] = seedWindowVectors(t, database, identity, 3)
	}
	var peer string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), array['a-key-neither-process-holds'], now() + interval '1 hour', $1)
		returning instance::text`, store.OwnerLockProtocol).Scan(&peer); err != nil {
		t.Fatalf("register the refusing peer: %v", err)
	}

	url := databaseURLOf(t, database)
	named := map[string]*dispatchProcess{
		"A": startDispatchProcessWith(t, url, dispatchOptions{SigningKey: multiprocessSigningKey, Env: fake.settings("embed-x")}),
		"B": startDispatchProcessWith(t, url, dispatchOptions{SigningKey: multiprocessSigningKey, Env: fake.settings("embed-y")}),
	}
	names := []string{"A", "B"}

	// The synchronous queue-launch lines show an early launch even if neither queue goroutine
	// runs here.
	for _, name := range names {
		named[name].awaitLog(t, registryRefusalLine)
	}
	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1::uuid`, peer); err != nil {
		t.Fatalf("deregister the refusing peer: %v", err)
	}

	passes := map[string]map[string]string{}
	for _, name := range names {
		process := named[name]
		process.awaitLog(t, registeredLine)
		process.awaitLog(t, coveragePassLine)
		process.awaitLog(t, embeddingQueueLaunchLine)
		pass, registered := process.logLines(coveragePassLine)[0], process.logLines(registeredLine)[0]
		output := process.Output.String()
		if strings.Index(output, embeddingQueueLaunchLine) < strings.Index(output, registeredLine) {
			t.Errorf("%s launched its embedding queue before it registered, while no live row carried its identity:\n%s",
				name, output)
		}
		if strings.Index(output, coveragePassLine) < strings.Index(output, registeredLine) {
			t.Errorf("%s ran its coverage pass before it registered, while no live row carried its identity:\n%s\n%s",
				name, pass, registered)
		}
		passes[name] = logAttributes(pass)
		t.Logf("%s's coverage pass: identity=%s activeIdentity=%s foreignVectorsDropped=%s identityStepsSkipped=%s",
			name, passes[name]["identity"], passes[name]["activeIdentity"], passes[name]["foreignVectorsDropped"],
			passes[name]["identityStepsSkipped"])
	}

	for _, name := range names {
		pass := passes[name]
		active, own := pass["activeIdentity"], pass["identity"]
		if seeded[active] == nil {
			t.Errorf("%s's coverage pass found %q active, which neither process carries", name, active)
		} else if dropped := droppedVectors(t, database, seeded[active], active); len(dropped) > 0 {
			t.Errorf("%s's coverage pass found %s active, and %d of its %d seeded vectors are no longer the ones seeded "+
				"(A's pass dropped %s vectors, B's %s): %s", name, active, len(dropped), len(seeded[active]),
				passes["A"]["foreignVectorsDropped"], passes["B"]["foreignVectorsDropped"], strings.Join(dropped, ", "))
		}
		if active != own && pass["foreignVectorsDropped"] != "0" {
			t.Errorf("%s's coverage pass found %s active, not its own %s, and dropped %s vectors",
				name, active, own, pass["foreignVectorsDropped"])
		}
	}
	var recorded string
	if err := database.Pool.QueryRow(ctx, `select identity from embedder_active`).Scan(&recorded); err != nil {
		t.Fatalf("read the active identity: %v", err)
	}
	if passes["A"]["activeIdentity"] != passes["B"]["activeIdentity"] || passes["A"]["activeIdentity"] != recorded {
		t.Errorf("A's coverage pass found %s active and B's %s, and embedder_active records %s; want one identity",
			passes["A"]["activeIdentity"], passes["B"]["activeIdentity"], recorded)
	}
}

// logAttributes is every key=value of one slog text line (logAttribute), a quoted value unquoted,
// and the first of a key that repeats.
func logAttributes(line string) map[string]string {
	attributes := map[string]string{}
	for _, match := range logAttribute.FindAllStringSubmatch(line, -1) {
		value := match[2]
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		}
		if _, ok := attributes[match[1]]; !ok {
			attributes[match[1]] = value
		}
	}
	return attributes
}

// seedWindowVectors writes count comment windows holding a vector identity made, embedded at
// their current text at seededEmbeddedAt, and returns their ids. The windows belong to no
// comment: the coverage pass builds and repairs no window, so only its identity steps touch them,
// and the queue has nothing to embed in them while they hold their vector.
func seedWindowVectors(t *testing.T, database *store.Store, identity string, count int) []string {
	t.Helper()
	vector := make([]float32, embed.Dimension)
	vector[0] = 1
	rows, err := database.Pool.Query(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		select 'comment_block', 'comment/' || gen_random_uuid()::text || '#b1', 'a window ' || $1 || ' embedded',
		       md5($1 || n::text), md5($1 || n::text), $1, $2::vector, $3, array['b1']
		from generate_series(1, $4) n
		returning id`, identity, embed.Literal(vector), seededEmbeddedAt, count)
	if err != nil {
		t.Fatalf("seed %d vectors of %s: %v", count, identity, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("seed %d vectors of %s: %v", count, identity, err)
	}
	if len(ids) != count {
		t.Fatalf("seed %d vectors of %s: wrote %d", count, identity, len(ids))
	}
	return ids
}

// droppedVectors is each of ids whose row no longer holds the vector identity made at
// seededEmbeddedAt: a vector dropped, whether or not it has been embedded again since.
func droppedVectors(t *testing.T, database *store.Store, ids []string, identity string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id from embeddings
		where kind = 'comment_block' and id = any($1)
		  and (embedding is null or model is distinct from $2 or embedded_at is distinct from $3)
		order by id`, ids, identity, seededEmbeddedAt)
	if err != nil {
		t.Fatalf("read the seeded vectors of %s: %v", identity, err)
	}
	dropped, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the seeded vectors of %s: %v", identity, err)
	}
	return dropped
}

// azureEmbeddingsFake is an Azure AI Foundry embeddings endpoint on loopback over TLS, which
// answers every deployment's every call with one vector per text, the dev embedder's word hash of
// it (embed.DevClient), so a query that shares a word with a stored text is near it; and the file
// of its certificate, which a process trusts through SSL_CERT_FILE as it trusts a real endpoint's
// authority: the process's embedder is the one DISPATCH_EMBEDDER=azure builds, unchanged. It
// records each call with its texts and the api-key it came with, so a row that gives each build a
// key of its own (settingsKeyed) reads which build made each call, and it can hold the calls
// whose texts a row names until the row lets them through (hold).
type azureEmbeddingsFake struct {
	endpoint string
	roots    string

	mu    sync.Mutex
	calls []azureEmbeddingsCall
	holds []azureEmbeddingsHold
}

// azureEmbeddingsCall is one call the fake answered: the key it came with and its texts.
type azureEmbeddingsCall struct {
	key   string
	texts []string
}

// azureEmbeddingsHold keeps each call one of whose texts matches unanswered until release closes.
type azureEmbeddingsHold struct {
	matches func(text string) bool
	held    chan struct{}
	release chan struct{}
}

// startAzureEmbeddingsFake serves the fake until the test ends.
func startAzureEmbeddingsFake(t *testing.T) *azureEmbeddingsFake {
	t.Helper()
	f := &azureEmbeddingsFake{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []string `json:"input"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/models/embeddings" || json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, `{"error":{"code":"BadRequest"}}`, http.StatusBadRequest)
			return
		}
		for _, hold := range f.holdsOf(request.Input) {
			select {
			case hold.held <- struct{}{}:
			default:
			}
			select {
			case <-hold.release:
			case <-r.Context().Done():
				return
			}
		}
		vectors, err := embed.NewDev().Embed(r.Context(), request.Input, embed.InputDocument)
		if err != nil {
			http.Error(w, `{"error":{"code":"BadRequest"}}`, http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, azureEmbeddingsCall{key: r.Header.Get("api-key"), texts: slices.Clone(request.Input)})
		f.mu.Unlock()
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		answer := struct {
			Data []item `json:"data"`
		}{}
		for index, vector := range vectors {
			answer.Data = append(answer.Data, item{Index: index, Embedding: vector})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(func() {
		f.mu.Lock()
		for _, hold := range f.holds {
			select {
			case <-hold.release:
			default:
				close(hold.release)
			}
		}
		f.mu.Unlock()
		server.Close()
	})
	roots := filepath.Join(t.TempDir(), "azure-fake.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatalf("write the fake's certificate: %v", err)
	}
	f.endpoint, f.roots = server.URL+"/models", roots
	return f
}

// holdsOf is each hold standing now that one of texts matches.
func (f *azureEmbeddingsFake) holdsOf(texts []string) []azureEmbeddingsHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	var holding []azureEmbeddingsHold
	for _, hold := range f.holds {
		select {
		case <-hold.release:
			continue
		default:
		}
		if slices.ContainsFunc(texts, hold.matches) {
			holding = append(holding, hold)
		}
	}
	return holding
}

// hold keeps every call one of whose texts matches unanswered from now on: held receives once a
// first such call has arrived, and release lets each held call through and ends the hold.
func (f *azureEmbeddingsFake) hold(matches func(text string) bool) (held <-chan struct{}, release func()) {
	h := azureEmbeddingsHold{matches: matches, held: make(chan struct{}, 1), release: make(chan struct{})}
	f.mu.Lock()
	f.holds = append(f.holds, h)
	f.mu.Unlock()
	var once sync.Once
	return h.held, func() { once.Do(func() { close(h.release) }) }
}

// callsOf is every call the fake answered, in order, made with key; every call where key is "".
func (f *azureEmbeddingsFake) callsOf(key string) []azureEmbeddingsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var of []azureEmbeddingsCall
	for _, call := range f.calls {
		if key == "" || call.key == key {
			of = append(of, call)
		}
	}
	return of
}

// textCalls is how many times each text was embedded by a call made with key, every key where key
// is "".
func (f *azureEmbeddingsFake) textCalls(key string) map[string]int {
	counts := map[string]int{}
	for _, call := range f.callsOf(key) {
		for _, text := range call.texts {
			counts[text]++
		}
	}
	return counts
}

// settings is the environment that gives a process the fake's deployment as its embedder.
func (f *azureEmbeddingsFake) settings(deployment string) map[string]string {
	return f.settingsKeyed(deployment, fakeAzureEmbedKey)
}

// settingsKeyed is settings with key as the process's DISPATCH_AZURE_EMBED_KEY, which the fake
// records on each call and checks for nothing; the key is no part of the embedder's identity, so
// processes given one deployment under different keys share one active identity.
func (f *azureEmbeddingsFake) settingsKeyed(deployment, key string) map[string]string {
	return map[string]string{
		"DISPATCH_EMBEDDER":                      "azure",
		"DISPATCH_AZURE_EMBED_ENDPOINT":          f.endpoint,
		"DISPATCH_AZURE_EMBED_DEPLOYMENT":        deployment,
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "1000000",
		"DISPATCH_AZURE_EMBED_KEY":               key,
		"SSL_CERT_FILE":                          f.roots,
	}
}

// fakeAzureEmbedKey is the key every process of the fake is given unless a row names its own.
const fakeAzureEmbedKey = "azure-fake-key"

// identity is the identity a process given settings(deployment) registers and embeds as, read
// from the embedder that setting builds (azureEmbedderFor), as the process builds it.
func (f *azureEmbeddingsFake) identity(t *testing.T, deployment string) string {
	t.Helper()
	return azureEmbedderFor(t, f.settings(deployment)).Identity()
}
