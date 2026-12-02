package machine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openBoxApprove records a new box's first trade. An already-expired fixture inserts
// its request with an old deadline, since the request's deadline cannot be changed.
func openBoxApprove(t *testing.T, svc *Service, expired bool) (store.SignInTrade, store.ApproveRequest) {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	in := store.SignInTrade{
		Person: "operator@example.com", Thumbprint: thumbprint, MachineAccount: "fleet@example-project.iam.gserviceaccount.com",
		Account:    store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "example-operator"},
		AskApprove: !expired, NewCode: oauth.NewUserCode,
	}
	ctx := t.Context()
	var request store.ApproveRequest
	err = pgx.BeginFunc(ctx, svc.Store.Pool, func(tx pgx.Tx) error {
		state, err := store.RecordPersonSignIn(ctx, tx, in)
		if err != nil {
			return err
		}
		if !expired {
			request = *state.Request
			return nil
		}
		request.ID = strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
		request.Code, err = in.NewCode()
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into person_signin_approve_requests (id, person, thumbprint, code, expires_at)
			values ($1, $2, $3, $4, now() - interval '1 minute')`, request.ID, in.Person, in.Thumbprint, request.Code)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return in, request
}

// requireBoxApprove checks the persisted bit even for a revoked sign-in.
func requireBoxApprove(t *testing.T, svc *Service, in store.SignInTrade, want bool) {
	t.Helper()
	var got bool
	if err := svc.Store.Pool.QueryRow(t.Context(), `select approve from person_signins where person=$1 and thumbprint=$2`, in.Person, in.Thumbprint).Scan(&got); err != nil || got != want {
		t.Fatalf("approve on %s = %t, %v; want %t", in.Thumbprint, got, err, want)
	}
}

func TestASignInApproveDecisionBindsPersonCodeAndKey(t *testing.T) {
	svc := newFixture(t)
	scopes := []string{oauthwire.ScopeApprove}
	first, request := openBoxApprove(t, svc, false)
	other, _ := openBoxApprove(t, svc, false)
	t.Run("the named person confirms only this key once", func(t *testing.T) {
		typed := strings.ToLower(strings.ReplaceAll(request.Code, "-", " "))
		state, err := svc.DecideSignInApprove(t.Context(), request.ID, true, first.Person, typed, &scopes)
		if err != nil || state != oauthwire.ApproveRequestApproved {
			t.Fatalf("confirm = %q, %v; want approved", state, err)
		}
		requireBoxApprove(t, svc, first, true)
		requireBoxApprove(t, svc, other, false)
		if _, err := svc.DecideSignInApprove(t.Context(), request.ID, false, first.Person, request.Code, &scopes); !errors.Is(err, ErrAlreadyDecided) {
			t.Fatalf("second decision with scopes = %v; want ErrAlreadyDecided before scopes", err)
		}
	})

	for _, row := range []struct {
		name                                           string
		wrongPerson, wrongCode, expired, revoked, deny bool
		scopes                                         *[]string
		want                                           error
	}{
		{name: "another person", wrongPerson: true, want: record.ErrNotApprover},
		{name: "wrong code before person", wrongCode: true, wrongPerson: true, want: ErrCodeMismatch},
		{name: "expiry before scopes", expired: true, want: ErrLoginExpired},
		{name: "revocation before scopes", revoked: true, want: ErrSignInEnded},
		{name: "no scopes", want: ErrScopesRequired},
		{name: "empty scopes", scopes: new([]string{}), want: ErrScopesRequired},
		{name: "too many scopes", scopes: new([]string{"approve", "person"}), want: ErrScopesRequired},
		{name: "scopes on denial", deny: true, scopes: &scopes, want: ErrDenialTakesNoScopes},
		{name: "deny", deny: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			in, req := openBoxApprove(t, svc, row.expired)
			if row.revoked {
				if err := revokeBox(t.Context(), svc, in, boxSignInID(t, svc, in)); err != nil {
					t.Fatal(err)
				}
			}
			login, code := in.Person, req.Code
			if row.wrongPerson {
				login = "other@example.com"
			}
			if row.wrongCode {
				code = request.Code
			}
			state, err := svc.DecideSignInApprove(t.Context(), req.ID, !row.deny, login, code, row.scopes)
			if !errors.Is(err, row.want) || (row.want == nil && state != oauthwire.ApproveRequestRefused) {
				t.Fatalf("decide = %q, %v; want %v (refused if denied)", state, err, row.want)
			}
			requireBoxApprove(t, svc, in, false)
			if row.want != nil {
				var stored string
				if err := svc.Store.Pool.QueryRow(t.Context(), `select state from person_signin_approve_requests where id=$1`, req.ID).Scan(&stored); err != nil || stored != "pending" {
					t.Fatalf("stored state after refusal = %q, %v; want pending", stored, err)
				}
			}
		})
	}
}

func TestConcurrentConfirmsOfOneSignInApproveDecideItOnce(t *testing.T) {
	svc := newFixture(t)
	in, req := openBoxApprove(t, svc, false)
	start := make(chan struct{})
	answers := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := svc.DecideSignInApprove(t.Context(), req.ID, true, in.Person, req.Code, new([]string{"approve"}))
			answers <- err
		}()
	}
	close(start)
	first := testwait.Receive(t, "first confirm to finish", answers)
	second := testwait.Receive(t, "second confirm to finish", answers)
	if !((first == nil && errors.Is(second, ErrAlreadyDecided)) || (second == nil && errors.Is(first, ErrAlreadyDecided))) {
		t.Fatalf("concurrent confirms = %v and %v; want one success and one ErrAlreadyDecided", first, second)
	}
	requireBoxApprove(t, svc, in, true)
}

func TestADecisionRacingARevokeLeavesNoLiveApproveToken(t *testing.T) {
	svc := newFixture(t)
	in, req := openBoxApprove(t, svc, false)
	id := boxSignInID(t, svc, in)
	ctx := t.Context()
	in.AskApprove = false

	// As in the exchange, the recorder and token insert share one transaction. If a
	// trade gets through after approval and before revocation, its token must end too.
	trade := func() error {
		return pgx.BeginFunc(ctx, svc.Store.Pool, func(tx pgx.Tx) error {
			state, err := store.RecordPersonSignIn(ctx, tx, in)
			if err != nil || !state.Approve {
				return err
			}
			signature := uuid.NewString()
			_, err = tx.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, expires_at)
				values ($1, $1, jsonb_build_object('granted_scopes', array['person','approve'], 'session',
				jsonb_build_object('jwk_thumbprint', $2::text, 'extra', jsonb_build_object('person', $3::text))),
				now() + interval '15 minutes')`, signature, in.Thumbprint, in.Person)
			return err
		})
	}
	start := make(chan struct{})
	decided, revoked := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		_, err := svc.DecideSignInApprove(ctx, req.ID, true, in.Person, req.Code, new([]string{"approve"}))
		if err == nil {
			err = trade()
			if errors.Is(err, store.ErrSignInRevoked) {
				err = nil
			}
		}
		decided <- err
	}()
	go func() {
		<-start
		revoked <- revokeBox(ctx, svc, in, id)
	}()
	close(start)
	if err := testwait.Receive(t, "decision to finish", decided); err != nil && !errors.Is(err, ErrSignInEnded) {
		t.Errorf("decision racing revoke = %v; want success or ErrSignInEnded", err)
	}
	if err := testwait.Receive(t, "revoke to finish", revoked); err != nil {
		t.Fatal(err)
	}
	if err := trade(); !errors.Is(err, store.ErrSignInRevoked) {
		t.Fatalf("trade after revoke = %v; want ErrSignInRevoked", err)
	}
	var active int
	if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from oauth_access_tokens where active`).Scan(&active); err != nil || active != 0 {
		t.Fatalf("live tokens after race = %d, %v; want zero", active, err)
	}
}

// boxSignInID reads the live sign-in's ID from its person's list, as the revoke caller does.
func boxSignInID(t *testing.T, svc *Service, in store.SignInTrade) string {
	t.Helper()
	rows, err := svc.Store.PersonSignIns(t.Context(), in.Person)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Thumbprint == in.Thumbprint {
			return row.ID
		}
	}
	t.Fatal("no sign-in for the box key")
	return ""
}

// revokeBox ends the sign-in and its tokens in a single transaction, as the Settings route does.
func revokeBox(ctx context.Context, svc *Service, in store.SignInTrade, id string) error {
	return pgx.BeginFunc(ctx, svc.Store.Pool, func(tx pgx.Tx) error {
		_, _, err := store.RevokePersonSignInTx(ctx, tx, id, in.Person)
		return err
	})
}
