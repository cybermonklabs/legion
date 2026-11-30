//go:build twobuild

// The vector set half of the two-build suite: the build before this one writing while a next
// vector set that this tree's catalog names is live (dispatch://INFRA-5538, RC4), and this build
// joining it (twobuild_harness_test.go holds the harness every half starts its builds with).

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// twoBuildsNextSet is the next set the row makes live before either build serves: another
// deployment's identity, at text version 2 and 1,024 dimensions. The build before this one reads
// no DISPATCH_NEXT_* setting, so the row registers it as a Go value (vectorsets.Register), as a
// process of this build configured with it registers it at boot, and no process of either build
// fills it.
var twoBuildsNextSet = vectorsets.Key{
	Identity:    "azure:next.example.services.ai.azure.com/embed-next",
	TextVersion: itemblocks.TextTwo,
	Dimension:   1024,
}

// twoBuildsVectorSetWait bounds each wait of the row: for a build's queue to embed, for its block
// index and window arm to write an owner's windows, and for its coverage pass to run.
const twoBuildsVectorSetWait = 3 * time.Minute

// azureStandIn is a stand-in for an Azure AI Foundry deployment's embeddings route: the
// environment that gives a process of either build an Azure embedder calling it, and the identity
// that embedder records. It serves https with httptest's certificate, which SSL_CERT_FILE hands
// each process as its one root, since the boot settings refuse an endpoint that is not https
// (cmd/dispatch/embedder.go, resolveAzureEmbedder). It answers each request one vector a text at
// the size it asks (dimensions).
type azureStandIn struct {
	env      map[string]string
	identity string
}

func newAzureStandIn(t *testing.T) azureStandIn {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input      []string `json:"input"`
			Dimensions int      `json:"dimensions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		dimension := cmp.Or(request.Dimensions, embed.DefaultDimension)
		type datum struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var response struct {
			Data []datum `json:"data"`
		}
		for i := range request.Input {
			vector := make([]float32, dimension)
			for j := range vector {
				vector[j] = 0.01
			}
			response.Data = append(response.Data, datum{Index: i, Embedding: vector})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(server.Close)
	roots := filepath.Join(t.TempDir(), "stand-in.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatalf("write the stand-in's certificate: %v", err)
	}
	const deployment = "embed-two-builds"
	endpoint := server.URL + "/models"
	// The identity is read off a client of the same endpoint and deployment, which makes no call;
	// its credential is a token source, since a client takes exactly one.
	client, err := embed.NewAzure(embed.AzureConfig{Endpoint: endpoint, Deployment: deployment, TokensPerMinute: 300000, Tokens: standInTokens{}})
	if err != nil {
		t.Fatalf("read the stand-in embedder's identity: %v", err)
	}
	return azureStandIn{
		env: map[string]string{
			"DISPATCH_EMBEDDER":                      "azure",
			"DISPATCH_AZURE_EMBED_ENDPOINT":          endpoint,
			"DISPATCH_AZURE_EMBED_DEPLOYMENT":        deployment,
			"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "300000",
			"DISPATCH_AZURE_EMBED_KEY":               "stand-in",
			"SSL_CERT_FILE":                          roots,
		},
		identity: client.Identity(),
	}
}

// standInTokens is the token source newAzureStandIn's identity client takes, which never calls it.
type standInTokens struct{}

func (standInTokens) Token(context.Context) (string, error) { return "", nil }

// vectorSetHolds asks query, which answers one boolean and what the row reads beside it, until it
// answers true or twoBuildsVectorSetWait passes, and fails the test with what and the processes'
// output then.
func vectorSetHolds(t *testing.T, builds *twoBuilds, what, query string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(twoBuildsVectorSetWait)
	for {
		var holds bool
		var reading string
		if err := builds.database.Pool.QueryRow(context.Background(), query, args...).Scan(&holds, &reading); err != nil {
			t.Fatalf("read whether %s: %v", what, err)
		}
		if holds {
			return
		}
		if time.Now().After(deadline) {
			var output strings.Builder
			for _, p := range []*dispatchProcess{builds.previous(), builds.current()} {
				if p != nil {
					fmt.Fprintf(&output, "\n--- %s:\n%s", builds.buildName(p), p.Output.String())
				}
			}
			t.Fatalf("after %v, not yet %s: %s%s", twoBuildsVectorSetWait, what, reading, output.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// requireNextSetUntouchedByAQueue fails the test unless every row of the next set is as the
// enqueue left it (embedding_set_enqueue, migration 20261130135509): no vector, no attempt, not
// dead, and its due time its write's own (next_attempt_at = pending_since), where a claim, a commit
// or a retry of any queue moves it. No process of the row is configured with the next set, so a
// queue that touched a row is one that read or wrote a set it does not fill.
func requireNextSetUntouchedByAQueue(t *testing.T, database *store.Store, next vectorsets.Set, when string) {
	t.Helper()
	var touched []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(kind || '/' || id order by kind, id), '{}')
		from embedding_set_rows
		where set_id = $1
		  and (embedding is not null or embedded_hash is not null or attempt_count <> 0 or confirmed_failures <> 0
		       or dead or next_attempt_at <> pending_since)`, next.ID).Scan(&touched); err != nil {
		t.Fatalf("read the next set's rows: %v", err)
	}
	if len(touched) > 0 {
		t.Errorf("%s, a queue claimed, embedded or retried rows of the next set, which no process fills: %v", when, touched)
	}
}

// RC4 across a roll (dispatch://INFRA-5538): the build before this one writes issues and windows
// while a next set that this tree's catalog names is live, and every write reaches every set,
// while the old build's queue and coverage pass touch no row of the new store.
//
// The row registers the current embedder's set and a next set before either build serves
// (twoBuildsNextSet), both builds embedding with one Azure stand-in (newAzureStandIn). The
// previous build alone then writes an issue with its spec and a comment on it, and its queue
// embeds the issue and every window of the spec and the comment in the embeddings store's set,
// which its window arm wrote; its next boot's coverage pass runs once those writes stand. The
// issue's own row reaches the next set through the issue trigger in the previous build's writing
// transaction, at the next set's text version, and each owner's windows through the marks the
// trigger on the state tables made: once this build serves and the previous build stops, as a roll
// ends, this build's window arm writes each owner's windows in the next set at version 2, under the
// ids of the embeddings store's windows, each naming the issue first. Throughout, every row of the
// next set stays as the enqueue wrote it: neither build's queue nor coverage pass claimed, embedded
// or retried a row of a set it does not fill.
func TestTwoBuildsKeepEverySetWhileOneRolls(t *testing.T) {
	builds := newTwoBuilds(t)
	ctx := context.Background()
	standIn := newAzureStandIn(t)
	env := standIn.env
	sets, err := vectorsets.Register(ctx, builds.database, vectorsets.Setup{
		Current: &vectorsets.Key{Identity: standIn.identity, TextVersion: itemblocks.TextOne, Dimension: embed.DefaultDimension},
		Next:    &twoBuildsNextSet,
	})
	if err != nil {
		t.Fatalf("register the current set and the next set: %v", err)
	}
	next := *sets.State().Next

	builds.startPrevious(t, env)
	t.Logf("the %s serves alone beside a live next set (%s)", builds.previousName(), next)
	project := uniqueProjectKey(t, "VSET")
	const title = "Written by the build before this one"
	builds.previous().createProject(t, project, "Two builds' vector sets")
	issue, spec := builds.previous().createIssueIn(t, project, title, "# Why\n\nEvery live write reaches every live set.\n")
	answer := builds.previous().call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		`{"body":"A comment the build before this one wrote."}`, http.StatusCreated)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the comment's id: %v: %s", err, answer)
	}
	owners := []struct{ kind, key string }{{"document_block", spec}, {"comment_block", "comment/" + comment.ID}}

	vectorSetHolds(t, builds, "the previous build's queue embedded the issue in the embeddings store's set",
		`select coalesce(bool_and(embedding is not null and embedded_hash = content_hash and model = $2), false), count(*)::text || ' rows'
		 from embeddings where kind = 'issue' and id = $1`, issue, standIn.identity)
	for _, owner := range owners {
		vectorSetHolds(t, builds, "the previous build wrote and embedded the windows of "+owner.key+" in the embeddings store's set",
			`select count(*) > 0 and bool_and(embedding is not null and embedded_hash = content_hash and model = $3),
			        count(*)::text || ' windows, ' || count(*) filter (where embedded_hash = content_hash)::text || ' embedded'
			 from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, owner.kind, owner.key, standIn.identity)
	}
	vectorSetHolds(t, builds, "the issue reached the next set at its text version",
		`select coalesce(bool_and(r.text_snapshot = embedding_issue_text(2::smallint, i.key, i.title, issue_embedding_spec(i.key))), false),
		        coalesce(string_agg(r.text_snapshot, ' | '), 'no row')
		 from issues i left join embedding_set_rows r on r.set_id = $2 and r.kind = 'issue' and r.id = i.key
		 where i.key = $1`, issue, next.ID)
	requireNextSetUntouchedByAQueue(t, builds.database, next, "while the previous build served alone")

	stop(t, builds.previous())
	builds.startPrevious(t, env)
	builds.previous().waitForLog(t, twoBuildsVectorSetWait, "dispatch embedqueue: coverage pass")
	requireNextSetUntouchedByAQueue(t, builds.database, next, "once the previous build's coverage pass ran beside the next set's rows")

	builds.startCurrent(t, env)
	t.Logf("the %s serves beside the %s", builds.currentName(), builds.previousName())
	stop(t, builds.previous())
	for _, owner := range owners {
		vectorSetHolds(t, builds, "every window of "+owner.key+" reached the next set at version 2, under the embeddings store's ids",
			`with in_current as (select coalesce(array_agg(id order by id), '{}') as ids from embeddings where kind = $1::text and split_part(id, '#', 1) = $2::text),
			      in_next as (select coalesce(array_agg(id order by id), '{}') as ids,
			                         coalesce(bool_and(starts_with(text_snapshot, $4::text || ': ' || $5::text)), false) as named
			                  from embedding_set_rows where set_id = $3 and kind = $1::text and split_part(id, '#', 1) = $2::text)
			 select cardinality(in_current.ids) > 0 and in_current.ids = in_next.ids and in_next.named,
			        'embeddings ' || in_current.ids::text || ', next set ' || in_next.ids::text || ', each naming the issue first: ' || in_next.named::text
			 from in_current, in_next`, owner.kind, owner.key, next.ID, issue, title)
	}
	requireNextSetUntouchedByAQueue(t, builds.database, next, "once this build served and the previous build stopped")
}
