package projection

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestTheStateCountsAndListsTheProjectsOpenGiveUps(t *testing.T) {
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_projection_giveups"))
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	records := record.NewStore()
	const consumer = "legion-go-LEGION-dispatch"
	base := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	message := func(project string, seq uint64) record.IntakeMessage {
		return record.IntakeMessage{Project: project, Consumer: "legion-go-" + project + "-dispatch",
			Subject: fmt.Sprintf("notifications.dispatch.issue.%s-%d.issue.updated", project, seq), StreamSeq: seq,
			StoredAt: base.Add(-time.Hour), Payload: []byte(`{}`), EventSource: "dispatch", EventID: fmt.Sprintf("dispatch-%d", seq)}
	}
	giveUp := func(m record.IntakeMessage, at time.Time) int64 {
		t.Helper()
		var id int64
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			// A give-up keeps its record only while a Legion issue owns its event.
			if _, err := tx.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $2, $1, 'an issue whose event is given up', 'implementing', 1, 'in_progress', 'A', 1)`,
				fmt.Sprintf("%s-%d", m.Project, m.StreamSeq), m.Project); err != nil {
				return err
			}
			failure, err := records.NoteFailure(ctx, tx, m, 21, "the handler failed", base)
			if err != nil {
				return err
			}
			given, gaveUp, err := records.GiveUpIntakeMessage(ctx, tx, m.Project, failure.ID, record.GiveUpBound, "the handler failed", at)
			if err == nil && !gaveUp {
				err = fmt.Errorf("message %d had no open failure", m.StreamSeq)
			}
			id = given.ID
			return err
		}); err != nil {
			t.Fatalf("give up %s's message %d: %v", m.Project, m.StreamSeq, err)
		}
		return id
	}

	var decoded []int64
	for i := range 51 {
		decoded = append(decoded, giveUp(message("LEGION", uint64(100+i)), base.Add(time.Duration(i)*time.Minute)))
	}
	longError := strings.Repeat("日", 400)
	undecodable := message("LEGION", 200)
	undecodable.Subject += "\x00\xff"
	undecodable.EventSource, undecodable.EventID = "", ""
	var newest record.IntakeFailure
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		// No issue owns a message whose subject does not decode, so only a release before this one
		// kept a record of it; the state still lists the records such a release kept.
		var err error
		if newest, err = records.NoteFailure(ctx, tx, undecodable, 1, longError, base.Add(time.Hour)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update intake_failures set given_up_at = $2, give_up_reason = $3, ended_delivery = deliveries,
			updated_at = $2 where id = $1`, newest.ID, base.Add(time.Hour), string(record.GiveUpUndecodable))
		return err
	}); err != nil {
		t.Fatalf("record the undecodable message: %v", err)
	}
	closed := giveUp(message("LEGION", 300), base.Add(2*time.Hour))
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.DiscardIntakeGiveUps(ctx, tx, "LEGION", record.IntakeSelector{ID: closed}, "operator", "a test discard", time.Minute, base.Add(3*time.Hour))
		return err
	}); err != nil {
		t.Fatalf("discard give-up %d: %v", closed, err)
	}
	theirs := giveUp(message("OTHER", 150), base.Add(4*time.Hour))

	project := func(name string) api.State {
		t.Helper()
		var state api.State
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: name, Now: base.Add(5 * time.Hour)})
			return err
		}); err != nil {
			t.Fatalf("project %s's state: %v", name, err)
		}
		return state
	}
	state := project("LEGION")
	listed := make([]int64, len(state.IntakeGiveUps.Newest))
	for i, view := range state.IntakeGiveUps.Newest {
		listed[i] = view.ID
	}

	t.Run("none open answers both lists empty", func(t *testing.T) {
		encoded, err := json.Marshal(project("EMPTY").IntakeGiveUps)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"consumers":[],"newest":[]}`; string(encoded) != want {
			t.Errorf("a project with no give-up open carries %s, want %s", encoded, want)
		}
	})
	t.Run("fifty-two open of one consumer are counted whole and the fifty newest listed", func(t *testing.T) {
		want := []api.IntakeGiveUpCountView{{Name: consumer, Open: 52, NewestSeq: 200}}
		if !slices.Equal(state.IntakeGiveUps.Consumers, want) {
			t.Fatalf("the consumers = %+v, want %+v", state.IntakeGiveUps.Consumers, want)
		}
		if len(listed) != stateNewestGiveUps {
			t.Fatalf("the state lists %d give-ups, want the %d newest", len(listed), stateNewestGiveUps)
		}
		wantListed := []int64{newest.ID}
		for i := len(decoded) - 1; len(wantListed) < stateNewestGiveUps; i-- {
			wantListed = append(wantListed, decoded[i])
		}
		if !slices.Equal(listed, wantListed) {
			t.Fatalf("the state lists %v, want the newest given up first, %v", listed, wantListed)
		}
		eventID := "dispatch-150"
		wantView := api.IntakeGiveUpView{ID: decoded[50], Consumer: consumer, Subject: "notifications.dispatch.issue.LEGION-150.issue.updated",
			StreamSeq: 150, StoredAt: base.Add(-time.Hour), EventID: &eventID, Deliveries: 21, GaveUpAt: base.Add(50 * time.Minute),
			Reason: record.GiveUpBound, LastError: "the handler failed"}
		got := state.IntakeGiveUps.Newest[1]
		if got.EventID == nil || *got.EventID != eventID {
			t.Fatalf("the second listed give-up's event id = %v, want %q", got.EventID, eventID)
		}
		got.EventID = wantView.EventID
		if got != wantView {
			t.Errorf("the second listed give-up = %+v, want %+v", got, wantView)
		}
	})
	t.Run("a closed record is neither counted nor listed", func(t *testing.T) {
		if slices.Contains(listed, closed) {
			t.Errorf("the state lists the discarded give-up %d", closed)
		}
	})
	t.Run("another project's record is neither counted nor listed", func(t *testing.T) {
		if slices.Contains(listed, theirs) {
			t.Errorf("LEGION's state lists OTHER's give-up %d", theirs)
		}
		for _, count := range state.IntakeGiveUps.Consumers {
			if count.Name != consumer {
				t.Errorf("LEGION's state counts the give-ups of %s", count.Name)
			}
		}
	})
	t.Run("an error of 400 multi-byte characters is cut to 300 on a rune boundary", func(t *testing.T) {
		got := state.IntakeGiveUps.Newest[0]
		if got.ID != newest.ID || got.EventID != nil || got.Reason != record.GiveUpUndecodable || got.Deliveries != 1 {
			t.Fatalf("the newest listed give-up = %+v, want the undecodable message %d with a null event id", got, newest.ID)
		}
		if !utf8.ValidString(got.LastError) || got.LastError != strings.Repeat("日", stateGiveUpErrorRunes) {
			t.Errorf("the listed error is %d bytes, %d runes, valid UTF-8 %t; want the first %d characters whole",
				len(got.LastError), utf8.RuneCountInString(got.LastError), utf8.ValidString(got.LastError), stateGiveUpErrorRunes)
		}
	})
	t.Run("a subject that is no storable text is shown as the store keeps text", func(t *testing.T) {
		got := state.IntakeGiveUps.Newest[0]
		if want := storetext.Text(undecodable.Subject); got.ID != newest.ID || got.Subject != want {
			t.Errorf("the newest listed give-up = %+v, want the undecodable message %d with the subject %q", got, newest.ID, want)
		}
	})
}
