package record

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestStartFailureIsFencedByTheLiveEpisodeAndClaim(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	token, err := claim.NewToken("legion", "LEGION-209", claim.RoleImplementer)
	must(t, err)
	a := supervise.StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/implementer/1", Episode: 101}
	b := supervise.StartObligation{Project: "LEGION", Issue: "LEGION-209", Generation: 3, Kind: "step", Subject: "LEGION-209/b/1/implementer/1", Episode: 102}
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Generation: 3, State: supervise.StateLaunching,
		Start: supervise.StartWork{Phase: phase.Implementing, Generation: 3, Obligation: a}}
	must(t, st.PutClaim(ctx, c))
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into core_obligation_tables(core,project,state) values ('workflow','LEGION','{}'::jsonb)`)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into core_live_obligations(core,project,issue,generation,kind,subject,episode)
			values ('workflow','LEGION',$1,$2,$3,$4,$5),('workflow','LEGION',$6,$7,$8,$9,$10)`,
			a.Issue, int64(a.Generation), a.Kind, a.Subject, a.Episode, b.Issue, int64(b.Generation), b.Kind, b.Subject, b.Episode)
		must(t, err)
		// With the claim and the live obligation in place, an issue with no obligation table to lock
		// records nothing, and answers no error.
		written, err := records.RecordLiveStartFailure(ctx, tx, token, a, 3, "no table")
		must(t, err)
		if written {
			t.Fatal("a start of an issue with no obligation table recorded its failure")
		}
		if _, found, err := records.StartFailure(ctx, tx, a.Project, a.Issue, int64(a.Generation), a.Episode); err != nil || found {
			t.Fatalf("an issue with no obligation table holds a failure: found=%t err=%v", found, err)
		}
		_, err = tx.Exec(ctx, `insert into core_issue_tables(core,project,issue,state) values ('workflow','LEGION',$1,'{}'::jsonb),('workflow','LEGION',$2,'{}'::jsonb)`,
			a.Issue, b.Issue)
		must(t, err)
		written, err = records.RecordLiveStartFailure(ctx, tx, token, a, 3, "actual A failure")
		must(t, err)
		if !written {
			t.Fatal("the live claim's exact episode did not record its actual failure")
		}
		text, found, err := records.StartFailure(ctx, tx, a.Project, a.Issue, int64(a.Generation), a.Episode)
		if err != nil || !found || text != "actual A failure" {
			t.Fatalf("A failure %q found=%t err=%v", text, found, err)
		}
	})
	// The same claim is now serving B. A late callback for A must not annotate either episode.
	c.Start.Obligation = b
	must(t, st.PutClaim(ctx, c))
	inTx(t, st, func(tx pgx.Tx) {
		written, err := records.RecordLiveStartFailure(ctx, tx, token, a, 3, "stale A")
		must(t, err)
		if written {
			t.Fatal("a replaced start wrote a failure")
		}
		if text, found, err := records.StartFailure(ctx, tx, b.Project, b.Issue, int64(b.Generation), b.Episode); err != nil || found {
			t.Fatalf("B inherited A: %q found=%t err=%v", text, found, err)
		}
		written, err = records.RecordLiveStartFailure(ctx, tx, token, b, 3, "actual B failure")
		must(t, err)
		if !written {
			t.Fatal("B's own failure was not recorded")
		}
		// An old asynchronous retry arriving after a newer real launch must not replace its
		// error, even while both name the same live obligation.
		_, err = tx.Exec(ctx, `update claims set generation=4 where token=$1`, token)
		must(t, err)
		secret := "ghp_" + strings.Repeat("a1", 20)
		written, err = records.RecordLiveStartFailure(ctx, tx, token, b, 4, "new launch failed with token "+secret+"\x00 "+strings.Repeat("diagnostic ", 600))
		must(t, err)
		if !written {
			t.Fatal("the new launch's failure was not recorded")
		}
		text, found, err := records.StartFailure(ctx, tx, b.Project, b.Issue, int64(b.Generation), b.Episode)
		if err != nil || !found || strings.Contains(text, secret) || strings.ContainsRune(text, '\x00') ||
			!utf8.ValidString(text) || utf8.RuneCountInString(text) > storetext.FarSideErrorRunes {
			t.Errorf("the new failure exposed a planted token or broke the text bound: found=%t err=%v", found, err)
		}
		written, err = records.RecordLiveStartFailure(ctx, tx, token, b, 3, "late old failure")
		must(t, err)
		if written {
			t.Error("an older launch overwrote the newer failure")
		}
		after, found, err := records.StartFailure(ctx, tx, b.Project, b.Issue, int64(b.Generation), b.Episode)
		if err != nil || !found || after != text {
			t.Fatalf("a late failure changed the newest error (found=%t err=%v)", found, err)
		}
		if _, err := tx.Exec(ctx, `delete from core_live_obligations where core='workflow' and project=$1 and kind=$2 and subject=$3 and episode=$4`, b.Project, b.Kind, b.Subject, b.Episode); err != nil {
			t.Fatal(err)
		}
		must(t, records.ClearStartFailure(ctx, tx, b.Project, b.Issue, int64(b.Generation), b.Episode))
		written, err = records.RecordLiveStartFailure(ctx, tx, token, b, 4, "after close")
		must(t, err)
		if written {
			t.Fatal("a closed episode recorded another failure")
		}
		if _, found, err := records.StartFailure(ctx, tx, b.Project, b.Issue, int64(b.Generation), b.Episode); err != nil || found {
			t.Fatalf("closed B failure remains: found=%t err=%v", found, err)
		}
		if text, found, err := records.StartFailure(ctx, tx, a.Project, a.Issue, int64(a.Generation), a.Episode); err != nil || !found || text != "actual A failure" {
			t.Fatalf("A changed: %q found=%t err=%v", text, found, err)
		}
		var body []byte
		must(t, tx.QueryRow(ctx, `select start_obligation from claims where token=$1`, token).Scan(&body))
		var got supervise.StartObligation
		must(t, json.Unmarshal(body, &got))
		if got != b {
			t.Fatalf("claim start identity = %+v, want %+v", got, b)
		}
	})
}
