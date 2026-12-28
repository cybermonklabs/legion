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
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	registeredLine           = `msg="dispatch: registered this server process"`
	embeddingQueueLaunchLine = `msg="dispatch: starting embedding queue"`
	coveragePassLine         = `level=INFO msg="dispatch embedqueue: coverage pass`
	queueHoldLine            = `msg="dispatch embedqueue: took the hold"`
)

var seededEmbeddedAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

const retiredIdentity = "azure:retired.example/embed-v-4-0"

//nolint:paralleltest // both refusals must be observed and the peer deleted before either process gives up admission, processes.LiveWindow and one processes.HeartbeatInterval after its first refusal, on the wall clock.
func TestTwoProcessesStartingAtOnceWithDifferentEmbeddersAgreeOnOneAndKeepItsVectors(t *testing.T) {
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
		with peer as (
			insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
			values (gen_random_uuid(), array['a-key-neither-process-holds'], now() + interval '1 hour', $1)
			returning instance
		), upkeep as (
			insert into server_process_search_upkeep (instance) select instance from peer
		)
		select instance::text from peer`, store.OwnerLockProtocol).Scan(&peer); err != nil {
		t.Fatalf("register the refusing peer: %v", err)
	}

	url := databaseURLOf(t, database)
	named := map[string]*dispatchProcess{
		"A": startDispatchProcessWith(t, url, dispatchOptions{SigningKey: multiprocessSigningKey, Env: fake.settings("embed-x")}),
		"B": startDispatchProcessWith(t, url, dispatchOptions{SigningKey: multiprocessSigningKey, Env: fake.settings("embed-y")}),
	}
	names := []string{"A", "B"}

	for _, name := range names {
		named[name].awaitLog(t, registryRefusalLine)
	}
	if _, err := database.Pool.Exec(ctx, `
		with gone as (
			delete from server_processes where instance = $1::uuid
			returning instance
		)
		delete from server_process_search_upkeep s using gone where s.instance = gone.instance`, peer); err != nil {
		t.Fatalf("deregister the refusing peer: %v", err)
	}

	for _, name := range names {
		process := named[name]
		process.awaitLog(t, registeredLine)
		process.awaitLog(t, embeddingQueueLaunchLine)
		output := process.Output.String()
		if strings.Index(output, embeddingQueueLaunchLine) < strings.Index(output, registeredLine) {
			t.Errorf("%s launched its embedding queue before it registered, while no live row carried its identity:\n%s",
				name, output)
		}
	}
	var holder string
	both := outputs{{"A", named["A"]}, {"B", named["B"]}}
	testwait.Until(t, "the active identity's process to run a coverage pass under the queue's hold", func() (outputs, bool) {
		for _, name := range names {
			if named[name].logged(coveragePassLine) {
				holder = name
				return both, true
			}
			select {
			case <-named[name].Exited:
				t.Fatalf("%s exited before either process ran a coverage pass:\n%s", name, both)
			default:
			}
		}
		return both, false
	})
	other := "A"
	if holder == "A" {
		other = "B"
	}

	process := named[holder]
	pass, registered := process.logLines(coveragePassLine)[0], process.logLines(registeredLine)[0]
	output := process.Output.String()
	if strings.Index(output, coveragePassLine) < strings.Index(output, registeredLine) {
		t.Errorf("%s ran its coverage pass before it registered, while no live row carried its identity:\n%s\n%s",
			holder, pass, registered)
	}
	if !process.logged(queueHoldLine) {
		t.Errorf("%s ran a coverage pass without taking the queue's hold:\n%s", holder, output)
	}
	attributes := logAttributes(pass)
	active, own := attributes["activeIdentity"], attributes["identity"]
	t.Logf("%s's coverage pass: identity=%s activeIdentity=%s foreignVectorsDropped=%s identityStepsSkipped=%s",
		holder, own, active, attributes["foreignVectorsDropped"], attributes["identityStepsSkipped"])
	if active != own {
		t.Errorf("%s's coverage pass found %s active, not its own %s: only the active identity's process holds the queue", holder, active, own)
	}
	if seeded[active] == nil {
		t.Errorf("%s's coverage pass found %q active, which neither process carries", holder, active)
	} else if dropped := droppedVectors(t, database, seeded[active], active); len(dropped) > 0 {
		t.Errorf("%s's coverage pass found %s active, and %d of its %d seeded vectors are no longer the ones seeded "+
			"(the pass dropped %s vectors): %s", holder, active, len(dropped), len(seeded[active]),
			attributes["foreignVectorsDropped"], strings.Join(dropped, ", "))
	}
	var recorded string
	if err := database.Pool.QueryRow(ctx, `select identity from embedder_active`).Scan(&recorded); err != nil {
		t.Fatalf("read the active identity: %v", err)
	}
	if recorded != active {
		t.Errorf("%s's coverage pass found %s active, and embedder_active records %s; want one identity", holder, active, recorded)
	}
	if named[other].logged(coveragePassLine) || named[other].logged(queueHoldLine) {
		t.Errorf("%s, whose identity is not the active %s, ran a coverage pass or took the queue's hold:\n%s",
			other, active, named[other].Output.String())
	}
}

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

const fakeAzureEmbedKey = "azure-fake-key"

func (f *azureEmbeddingsFake) identity(t *testing.T, deployment string) string {
	t.Helper()
	return azureEmbedderFor(t, f.settings(deployment)).Identity()
}
