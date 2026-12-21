package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The lines of a process's own log the row below reads, as the binary writes them.
const (
	// registeredLine is joinRegistry's, once the process's row is written.
	registeredLine = `msg="dispatch: registered this server process"`
	// embeddingQueueLaunchLine is startEmbeddingQueue's synchronous log on the boot goroutine.
	embeddingQueueLaunchLine = `msg="dispatch: starting embedding queue"`
	// coveragePassLine is the embedding queue's coverage pass (embedqueue.Cover), which
	// embedqueue.Run starts each time the process takes the queue's hold, and which names the
	// identity the process looked up as active (activeIdentity) and how many other identities'
	// vectors it dropped (foreignVectorsDropped). Both INFO lines of the pass hold it: the one with
	// the search coverage counts and the one logged while the counts loop has not filled them yet,
	// since the pass can run before that loop's first fill.
	coveragePassLine = `level=INFO msg="dispatch embedqueue: coverage pass`
	// queueHoldLine is embedqueue.Run's, once the process takes the queue's one hold
	// (embedqueue.HoldName), which only a process whose identity is the active one takes.
	queueHoldLine = `msg="dispatch embedqueue: took the hold"`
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
// The embedding queue runs under one hold (embedqueue.HoldName), which only a process whose
// identity is the active one takes, and only while the fleet gate is on; each process looks the
// active identity up over the live registry rows and, when no live row carries an identity, takes
// its own (embedqueue, active.go).
//
// The test holds both processes in their registration together, as a live peer whose signing
// keys they do not share holds a deploy's processes (processes.Register's wait): a server_processes
// row of a key neither holds, carrying no embedder identity, written in one statement with its row
// of server_process_search_upkeep as this build's admission writes them, so its row does not hold
// the fleet gate off, stamped an hour ahead so it stays live without a heartbeat. Once both
// processes have logged that they wait on that peer, the test deletes the peer's rows, as its own
// deregistration does, and both register. Each process logs its queue launch synchronously on the
// boot goroutine, so an early launch is detected even if its queue goroutine does not run until
// after registration.
//
// The database holds three vectors of each process's identity, windows of no comment, which no
// step of the coverage pass but the identity steps touches, and embedder_active records an
// identity neither process carries. Then:
//   - each process launched its queue after it registered, which is the order serve has
//     (startup_http.go);
//   - one process took the queue's hold and ran its coverage pass after it registered;
//   - the identity its pass names active is its own, and every seeded vector of it is the one
//     seeded: no process dropped the vectors of the identity found active. The holder drops the
//     other identity's vectors as its pass exists to, so those are not read;
//   - embedder_active records the identity the pass names active;
//   - the other process, whose identity is not active, ran no pass and took no hold.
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

	// The synchronous queue-launch lines show an early launch even if neither queue goroutine
	// runs here.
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
	// The queue's hold goes to the process whose identity is active once the search upkeep worker
	// has turned the fleet gate on, and that process's coverage pass runs under it.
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
// answers every deployment's every call with one unit vector per text, and the file of its
// certificate, which a process trusts through SSL_CERT_FILE as it trusts a real endpoint's
// authority: the process's embedder is the one DISPATCH_EMBEDDER=azure builds, unchanged.
type azureEmbeddingsFake struct {
	endpoint string
	roots    string
}

// startAzureEmbeddingsFake serves the fake until the test ends.
func startAzureEmbeddingsFake(t *testing.T) *azureEmbeddingsFake {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []string `json:"input"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/models/embeddings" || json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, `{"error":{"code":"BadRequest"}}`, http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		answer := struct {
			Data []item `json:"data"`
		}{}
		for index := range request.Input {
			vector := make([]float32, embed.Dimension)
			vector[0] = 1
			answer.Data = append(answer.Data, item{Index: index, Embedding: vector})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	roots := filepath.Join(t.TempDir(), "azure-fake.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatalf("write the fake's certificate: %v", err)
	}
	return &azureEmbeddingsFake{endpoint: server.URL + "/models", roots: roots}
}

// settings is the environment that gives a process the fake's deployment as its embedder.
func (f *azureEmbeddingsFake) settings(deployment string) map[string]string {
	return map[string]string{
		"DISPATCH_EMBEDDER":                      "azure",
		"DISPATCH_AZURE_EMBED_ENDPOINT":          f.endpoint,
		"DISPATCH_AZURE_EMBED_DEPLOYMENT":        deployment,
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "1000000",
		"DISPATCH_AZURE_EMBED_KEY":               fakeAzureEmbedKey,
		"SSL_CERT_FILE":                          f.roots,
	}
}

// fakeAzureEmbedKey is the key every process of the fake is given; the fake checks none.
const fakeAzureEmbedKey = "azure-fake-key"

// identity is the identity a process given settings(deployment) registers and embeds as, read
// from the embedder that setting builds (azureEmbedderFor), as the process builds it.
func (f *azureEmbeddingsFake) identity(t *testing.T, deployment string) string {
	t.Helper()
	return azureEmbedderFor(t, f.settings(deployment)).Identity()
}
