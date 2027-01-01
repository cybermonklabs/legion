//go:build testhooks

package access

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errDatabaseGone = errors.New("the database is not answering")

// failingRow is the row of a read the database did not answer.
type failingRow struct{}

func (failingRow) Scan(...any) error { return errDatabaseGone }

// failAtTx is a transaction whose statement number failAt fails as a database that stopped
// answering fails it, and whose every other statement runs on the real transaction.
type failAtTx struct {
	pgx.Tx
	failAt, seen int
}

func (tx *failAtTx) Unwrapped() pgx.Tx { return tx.Tx }

func (tx *failAtTx) fails() bool {
	tx.seen++
	return tx.seen == tx.failAt
}

func (tx *failAtTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if tx.fails() {
		return pgconn.CommandTag{}, errDatabaseGone
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx *failAtTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if tx.fails() {
		return nil, errDatabaseGone
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *failAtTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if tx.fails() {
		return failingRow{}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// SendBatch counts a batch as one statement: where it is the one that fails, each of its results
// answers the failure as it is read, as a database that stopped answering mid-batch does.
func (tx *failAtTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if tx.fails() {
		return failingBatch{}
	}
	return tx.Tx.SendBatch(ctx, batch)
}

// failingBatch is the results of a batch the database did not answer. It embeds the interface for
// the methods no read of a batch calls.
type failingBatch struct{ pgx.BatchResults }

func (failingBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, errDatabaseGone }
func (failingBatch) Query() (pgx.Rows, error)         { return nil, errDatabaseGone }
func (failingBatch) QueryRow() pgx.Row                { return failingRow{} }
func (failingBatch) Close() error                     { return errDatabaseGone }

// The person every read and write below is about, a full member. Each part of the address is
// distinctive, so a part that reached an error is found whichever part it is.
const (
	hiddenLocal  = "zq.hidden.person"
	hiddenDomain = "zq-secret.example"
	hiddenEmail  = hiddenLocal + "@" + hiddenDomain
)

// namesThePerson reports the part of hiddenEmail that text holds, or "" when it holds none.
func namesThePerson(text string) string {
	for _, part := range []string{hiddenEmail, hiddenLocal, hiddenDomain} {
		if strings.Contains(strings.ToLower(text), part) {
			return part
		}
	}
	return ""
}

// TestNoAccessErrorNamesAPerson: every read and write of the access package, about one person,
// is run once for each statement it makes, with that statement failing as a database that
// stopped answering fails it. Each failure answers an error that wraps the database's and names
// no part of the person's email: every caller knows whom it asked, and a caller that logs an error
// (the API's failed-handler line, which the access routes write through) would otherwise
// write the address (CodeQL go/clear-text-logging, alert #143). The person is named wherever a
// read or a write takes one: the login read, the listed person, the owner given, the group's owner
// and member, and the actor of each write.
func TestNoAccessErrorNamesAPerson(t *testing.T) {
	database := seedAccess(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ($1, 'full');
	`, hiddenEmail); err != nil {
		t.Fatalf("seed the person: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set slack_channels = '{C0SHARED001}' where key = 'OTHER'`); err != nil {
		t.Fatalf("name OTHER's channel: %v", err)
	}
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: hiddenEmail}
	steps := []struct {
		name string
		run  func(tx pgx.Tx) error
	}{
		{"MemberKind", func(tx pgx.Tx) error {
			_, err := MemberKind(ctx, tx, " "+strings.ToUpper(hiddenEmail)+" ")
			return err
		}},
		{"PersonAnswer", func(tx pgx.Tx) error { _, err := PersonAnswer(ctx, tx, hiddenEmail); return err }},
		{"Answer", func(tx pgx.Tx) error { _, err := Answer(ctx, tx, "PRIV", hiddenEmail); return err }},
		{"Invited", func(tx pgx.Tx) error { _, err := Invited(ctx, tx, hiddenEmail); return err }},
		{"RemoveRegistration of a colleague", func(tx pgx.Tx) error {
			// The person is registered, and stamped by a request, on the real transaction, so this
			// step's counted statements are RemoveRegistration's alone, and it keeps their row.
			if _, err := tx.(*failAtTx).Tx.Exec(ctx, `update people set registered_at = now(), last_request_at = now() where email = $1`, hiddenEmail); err != nil {
				t.Fatalf("register the person: %v", err)
			}
			_, err := RemoveRegistration(ctx, tx, hiddenEmail, false, by.ID)
			return err
		}},
		// The removal of an outsider's full registration, which ends every login of theirs: their
		// sessions, their tokens, their machine logins and their unused links.
		{"RemoveRegistration of an outsider's full registration", func(tx pgx.Tx) error {
			if _, err := tx.(*failAtTx).Tx.Exec(ctx, `update people set registered_at = now(), last_request_at = now() where email = $1`, hiddenEmail); err != nil {
				t.Fatalf("register the person: %v", err)
			}
			_, err := RemoveRegistration(ctx, tx, hiddenEmail, true, by.ID)
			return err
		}},
		{"RemovalOwes", func(tx pgx.Tx) error { _, err := RemovalOwes(ctx, tx, "PRIV", hiddenEmail); return err }},
		{"Resolve", func(tx pgx.Tx) error { _, err := Resolve(ctx, tx, cookie(hiddenEmail)); return err }},
		{"ReadProject", func(tx pgx.Tx) error {
			_, err := ReadProject(ctx, tx, "PRIV", viewerArg(t, *model.ServerViewer))
			return err
		}},
		{"ReadGroup", func(tx pgx.Tx) error { _, err := ReadGroup(ctx, tx, "crew"); return err }},
		{"LockForAccessWrite", func(tx pgx.Tx) error { _, err := LockForAccessWrite(ctx, tx, "PRIV", "crew", ""); return err }},
		{"SetOwner", func(tx pgx.Tx) error { _, _, err := SetOwner(ctx, tx, broker, "PRIV", hiddenEmail, by); return err }},
		{"SetVisibility", func(tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, broker, "PRIV", model.ProjectPublic, by)
			return err
		}},
		{"ReadPrivacy", func(tx pgx.Tx) error { _, err := ReadPrivacy(ctx, tx, map[string]int64{"PRIV": 1}); return err }},
		{"RestorePrivate of a project", func(tx pgx.Tx) error {
			_, err := RestorePrivate(ctx, tx, broker, LostPrivacy{Project: "PRIV", Revision: 1, State: "committed"}, nil)
			return err
		}},
		{"RestorePrivate of a project the database does not have", func(tx pgx.Tx) error {
			_, err := RestorePrivate(ctx, tx, broker, LostPrivacy{Project: "LOST", Revision: 1, State: "committed"}, []string{hiddenEmail})
			return err
		}},
		{"CreateProject", func(tx pgx.Tx) error {
			_, _, err := CreateProject(ctx, tx, broker, NewProject{Key: "FRESH", Name: "Fresh", DefaultAssignee: hiddenEmail}, by)
			return err
		}},
		{"SetSlackChannels", func(tx pgx.Tx) error {
			_, _, err := SetSlackChannels(ctx, tx, broker, "PRIV", []string{"C0123456789"}, by, model.ServerViewer)
			return err
		}},
		// OTHER lists C0SHARED001, so this write is refused once it has read who lists the channel:
		// the refusal itself is this step succeeding.
		{"SetSlackChannels of a channel another private project lists", func(tx pgx.Tx) error {
			_, _, err := SetSlackChannels(ctx, tx, broker, "PRIV", []string{"C0SHARED001"}, by, model.ServerViewer)
			if errors.Is(err, ErrSlackChannelShared) {
				return nil
			}
			return err
		}},
		{"SharedSlackChannel", func(tx pgx.Tx) error {
			_, _, err := SharedSlackChannel(ctx, tx, "PRIV", []string{"C0SHARED001"})
			return err
		}},
		{"AddPrincipal of the person", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "PRIV", PrincipalPerson, hiddenEmail, by)
			return err
		}},
		{"RemovePrincipal of the person", func(tx pgx.Tx) error {
			_, _, err := RemovePrincipal(ctx, tx, broker, "PRIV", PrincipalPerson, hiddenEmail, by)
			return err
		}},
		{"AddPrincipal of a group", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "PRIV", PrincipalGroup, "crew", by)
			return err
		}},
		{"RemovePrincipal of a group", func(tx pgx.Tx) error {
			_, _, err := RemovePrincipal(ctx, tx, broker, "OTHER", PrincipalGroup, "crew", by)
			return err
		}},
		{"PutGroup", func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "hidden-crew", hiddenEmail, []string{hiddenEmail, dave}, by)
			return err
		}},
		{"DeleteGroup", func(tx pgx.Tx) error { _, err := DeleteGroup(ctx, tx, broker, "crew", by); return err }},
		// The person's machine-login approval lock and the record of a revocation of their machine
		// logins, which a removal reaches and whose errors the handler's error line writes.
		{"store.LockMachineLoginApprovals", func(tx pgx.Tx) error { return store.LockMachineLoginApprovals(ctx, tx, hiddenEmail) }},
		{"store.RecordMachineLoginRevocation", func(tx pgx.Tx) error { return store.RecordMachineLoginRevocation(ctx, tx, hiddenEmail) }},
		{"ListMembers", func(tx pgx.Tx) error { _, _, err := ListMembers(ctx, tx, 10, 0); return err }},
		// A change of the person's kind to restricted, which reads every project they see as a full
		// member, holds their row and records what they lost, and back to full.
		{"SetMemberKind to restricted", func(tx pgx.Tx) error {
			_, err := SetMemberKind(ctx, tx, hiddenEmail, model.MemberRestricted)
			return err
		}},
		{"SetMemberKind to full", func(tx pgx.Tx) error {
			// The person is made restricted on the real transaction, so this step's counted
			// statements are SetMemberKind's alone.
			if _, err := tx.(*failAtTx).Tx.Exec(ctx, `update people set member_kind = 'restricted' where email = $1`, hiddenEmail); err != nil {
				t.Fatalf("make the person restricted: %v", err)
			}
			_, err := SetMemberKind(ctx, tx, hiddenEmail, model.MemberFull)
			return err
		}},
		// A removal's read before its locks, and the approval lock of the person it takes off, which
		// it takes where that read finds the list names them and they are a restricted member: the
		// step makes the person one that PRIV lists, and comes last, since SetOwner and PutGroup above
		// need them a full member.
		{"LockForAccessWrite of a removal of the person, a restricted member PRIV lists", func(tx pgx.Tx) error {
			for _, statement := range []string{
				`update people set member_kind = 'restricted' where email = $1`,
				`insert into project_access (project_key, principal_kind, principal, added_by)
					values ('PRIV', 'person', $1, '{"kind":"user","id":"olga@example.com"}') on conflict do nothing`,
			} {
				if _, err := database.Pool.Exec(ctx, statement, hiddenEmail); err != nil {
					t.Fatalf("make the person a restricted member PRIV lists: %v", err)
				}
			}
			_, err := LockForAccessWrite(ctx, tx, "PRIV", "", hiddenEmail)
			return err
		}},
	}
	for _, step := range steps {
		failed := 0
		for failAt := 1; ; failAt++ {
			if failAt > 64 {
				t.Fatalf("%s still makes a statement at number 64; it has no end this test finds", step.name)
			}
			inner, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			tx := &failAtTx{Tx: inner, failAt: failAt}
			err = step.run(tx)
			if rollback := inner.Rollback(ctx); rollback != nil {
				t.Fatalf("roll back: %v", rollback)
			}
			if tx.seen < failAt {
				// The step ended before it made statement failAt: every statement it makes has failed.
				if err != nil {
					t.Errorf("%s with no statement failing = %v, want it to succeed", step.name, err)
				}
				break
			}
			at := fmt.Sprintf("%s with its statement %d failing", step.name, failAt)
			if err == nil {
				t.Errorf("%s = nil error, want the database's failure", at)
				continue
			}
			failed++
			if !errors.Is(err, errDatabaseGone) {
				t.Errorf("%s = %q, want it to wrap the database's failure", at, err)
			}
			if part := namesThePerson(err.Error()); part != "" {
				t.Errorf("%s = %q, which names %q of the person it was about", at, err, part)
			}
		}
		if failed == 0 {
			t.Errorf("%s made no statement, so this test failed none of them", step.name)
		}
	}
}
