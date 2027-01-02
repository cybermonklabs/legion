package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/meaningwork"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

const testEmbedderIdentity = "azure:127.0.0.1:8443/example-embed"

func TestSeedWritesTheAskedAnswersAndIdentity(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{
		"--database-url", databaseURLOf(t, database), "--scale", "0.001", "--no-migrate",
		"--answered-questions", "110", "--answered-in-largest", "57", "--embedder-identity", testEmbedderIdentity,
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("dispatch-seed exited %d: %s\n%s", code, stderr.String(), stdout.String())
	}

	var answered, inLargest, unread int
	if err := database.Pool.QueryRow(t.Context(), `
		with largest as (select project_key from issues group by project_key order by count(*) desc limit 1),
		     answers as (
			select a.id, coalesce(i.project_key, d.project_key) as project_key
			  from asks a left join issues i on i.key = a.issue_key left join artifacts d on d.id = a.artifact_id
			 where a.kind = 'question' and a.state = 'answered')
		select count(*), count(*) filter (where project_key = (select project_key from largest)),
		       count(*) filter (where not exists (
		         select 1 from embeddings e where e.kind = 'ask_part' and split_part(e.id, '#', 1) = 'ask/' || answers.id::text))
		  from answers`).Scan(&answered, &inLargest, &unread); err != nil {
		t.Fatalf("count the answered questions: %v", err)
	}
	if answered != 110 || inLargest != 57 {
		t.Errorf("the seed holds %d answered questions, %d of them in the largest project, want 110 and 57", answered, inLargest)
	}
	if unread != 0 {
		t.Errorf("%d answered questions have no window in embeddings, want none", unread)
	}

	var rows, issues, waiting, foreign, copies int
	var paused bool
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where kind = 'issue'),
		       count(*) filter (where embedding is null or embedded_hash is distinct from content_hash),
		       count(*) filter (where model is distinct from $1),
		       (select count(*) from meaning_vectors where model = $1),
		       (select paused from meaning_vectors_fill where singleton)
		  from embeddings`, testEmbedderIdentity).Scan(&rows, &issues, &waiting, &foreign, &copies, &paused); err != nil {
		t.Fatalf("count the vectors: %v", err)
	}
	if issues == 0 || waiting != 0 || foreign != 0 || copies != rows {
		t.Errorf("of %d embeddings rows (%d of issues) %d wait for a vector, %d name another embedder and %d are copied to meaning_vectors, want issues among them, none waiting, none of another and every one copied",
			rows, issues, waiting, foreign, copies)
	}
	if !paused {
		t.Error("the build of the per-project vector graphs is not paused, so a server would start it during a timed run")
	}
	settled, err := meaningwork.Settled(t.Context(), database.Pool, meaningwork.Conditions{
		PartitionOwed: store.MeaningPartitionOwedSQL, PartitionMustGo: store.MeaningPartitionMustGoSQL, AwaitsGraph: store.MeaningPartitionAwaitsGraphSQL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !settled {
		t.Error("the seed leaves work on meaning vectors that a server would do")
	}
}

func TestSeedRefusesAnswersItCannotWrite(t *testing.T) {
	t.Parallel()
	url := databaseURLOf(t, storetest.Open(t))
	for name, row := range map[string]struct {
		args []string
		want string
	}{
		"one count alone":        {[]string{"--answered-questions", "110"}, "give --answered-questions and --answered-in-largest together"},
		"more there than in all": {[]string{"--answered-questions", "57", "--answered-in-largest", "110"}, "--answered-in-largest 110 is more than --answered-questions 57"},
		"fewer than the corpus":  {[]string{"--answered-questions", "20", "--answered-in-largest", "10"}, "the corpus alone answers"},
		"another profile":        {[]string{"--profile", expertPressProfile, "--answered-questions", "110", "--answered-in-largest", "57"}, "the default corpus alone"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append([]string{"--database-url", url, "--no-migrate", "--scale", "0.001"}, row.args...), &stdout, &stderr); code == 0 {
				t.Fatalf("run %q answered 0, want a refusal", row.args)
			}
			if !strings.Contains(stderr.String(), row.want) {
				t.Errorf("stderr = %q, want %q in it", stderr.String(), row.want)
			}
		})
	}
}
