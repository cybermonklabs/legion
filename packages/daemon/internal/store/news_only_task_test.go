package store

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestATaskOfNewsAloneIsReadBackMarkedSoByBothReadersOfAClaimsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		newsOnly bool
	}{
		{name: "a task of news alone", newsOnly: true},
		{name: "a phase task carrying news"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newToldRig(t)
			task := r.newsTask("outbox:7")
			news, err := json.Marshal(record.DeliveryNews{Items: []record.DeliveryNewsItem{
				{Issue: toldChild, Audience: record.AudienceHolder, Step: record.DesignStepSpec, Artifact: "artifact-spec", From: new(3), To: 5}}})
			if err != nil {
				t.Fatal(err)
			}
			task.News, task.NewsOnly = news, tc.newsOnly

			claims, err := everyStoredClaim(r.ctx, r.store)
			if err != nil {
				t.Fatalf("read the claims back: %v", err)
			}
			for _, c := range claims {
				if c.Token == r.reviewer.Token {
				}
			}
			var held map[claim.Token]*record.RoleClaim
			if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				held, err = record.NewStore().RoleClaims(ctx, tx, []claim.Token{r.reviewer.Token})
				return err
			}); err != nil {
				t.Fatalf("read the role claim: %v", err)
			}
			run := held[r.reviewer.Token]
			if run == nil {
				t.Fatalf("the role run read %+v, want its pending task with NewsOnly %t", run, tc.newsOnly)
			}
		})
	}
}
