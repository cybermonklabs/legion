package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorMetadataReconcileLoopRepairsRecentCopy(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, sql := range []string{
		`insert into projects (key,name,default_assignee) values ('MVRC','Repair','alice@example.test')`,
		`insert into issues (key,project_key,number,title,created_by,rank) values ('MVRC-1','MVRC',1,'Issue','{"kind":"user","id":"alice"}','A')`,
		`update embeddings set embedding=('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,
		 model='test',embedded_hash=content_hash,embedded_at=now() where kind='issue' and id='MVRC-1'`,
		`update meaning_vectors set author_kind='session' where kind='issue' and id='MVRC-1'`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var author string
	if err := db.Pool.QueryRow(ctx, `select author_kind from meaning_vectors where kind='issue' and id='MVRC-1'`).Scan(&author); err != nil || author != "session" {
		t.Fatalf("control before loop: author=%q error=%v", author, err)
	}
	done := make(chan struct{})
	go func() { defer close(done); RunMeaningVectorMetadataReconcile(ctx, db) }()
	testwait.Eventually(t, "metadata repair loop to correct the copy", func() bool {
		return db.Pool.QueryRow(ctx, `select author_kind from meaning_vectors where kind='issue' and id='MVRC-1'`).Scan(&author) == nil && author == "user"
	})
	cancel()
	testwait.Receive(t, "metadata repair loop to stop", done)
}
