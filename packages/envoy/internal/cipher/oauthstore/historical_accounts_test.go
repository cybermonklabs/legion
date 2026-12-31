package oauthstore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestHistoricalPrincipalDirectoryPagesEveryMarkedAccountAndKeepsWideNames(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	principals := make([]string, 501)
	for i := range principals {
		principals[i] = fmt.Sprintf("account:historical-%03d", i)
	}
	principals[500] = incompressible(t, 4000)
	if _, err := s.RecordUse(t.Context(), oauthwire.NumberedUse{Kind: oauthwire.BeforeRecords, Session: "old-paired", Principals: principals}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordUse(t.Context(), oauthwire.NumberedUse{Kind: oauthwire.BeforeRecords, Session: "old-again", Principals: []string{principals[0]}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordUse(t.Context(), oauthwire.NumberedUse{Kind: oauthwire.BeforeRecords, Session: "old-unknown", Principals: []string{}}); err != nil {
		t.Fatal(err)
	}
	first, cursor, complete, err := s.HistoricalPrincipals(t.Context(), 0)
	if err != nil || len(first) != 500 || complete || cursor <= 0 {
		t.Fatalf("first directory page=%d cursor=%d complete=%t err=%v", len(first), cursor, complete, err)
	}
	last, next, complete, err := s.HistoricalPrincipals(t.Context(), cursor)
	if err != nil || len(last) != 1 || !complete || next <= cursor {
		t.Fatalf("last directory page=%d cursor=%d complete=%t err=%v", len(last), next, complete, err)
	}
	got := append(first, last...)
	slices.Sort(got)
	slices.Sort(principals)
	if !slices.Equal(got, principals) {
		t.Fatal("directory omitted, duplicated or changed a retained principal")
	}
}

func TestHistoricalPrincipalDirectoryRollsBackAndCapturesOriginalReplay(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `select record_oauth_use('rolled-back',null,null,null,null,null,null,$1,'before_records',array['account:rolled-back'])`, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	principals, _, _, err := s.HistoricalPrincipals(t.Context(), 0)
	if err != nil || len(principals) != 0 {
		t.Fatalf("rolled-back directory=%v %v", principals, err)
	}
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	row := oauthwire.NumberedUse{Number: 100, Kind: oauthwire.BeforeRecords, Session: "restored-old", Principals: []string{"account:restored"}, CoveredBy: []int64{}}
	answer := useAnswer(batch, nil)
	answer.BrokerUses = []oauthwire.NumberedUse{row}
	answer.BrokerNewest = 100
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	principals, _, complete, err := s.HistoricalPrincipals(t.Context(), 0)
	if err != nil || !complete || !slices.Equal(principals, []string{"account:restored"}) {
		t.Fatalf("replayed directory=%v %v", principals, err)
	}
	var original json.RawMessage
	if err := pool.QueryRow(t.Context(), `select payload from oauth_token_facts where number=100`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	var restored oauthwire.NumberedUse
	if err := json.Unmarshal(original, &restored); err != nil || !slices.Equal(restored.Principals, row.Principals) {
		t.Fatalf("immutable mark changed=%s %v", original, err)
	}
}
