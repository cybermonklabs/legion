//go:build multiprocess

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const accessChangeBound = 10 * time.Second

// noListenerToOutlast skips the wait of a first restriction for the open answers that listeners hold: no listener runs
// here, and that wait alone takes more than half of a case's time limit.
type noListenerToOutlast struct{ clock.Clock }

func (noListenerToOutlast) Sleep(context.Context, time.Duration) error { return nil }

// TestTheRolesOfAServerFollowAnAccessChangeTogether has one process of each role on one database. A document socket in
// the rooms process ends within the bound of each change made elsewhere: the first restriction of the deployment, a
// removal through the api process, and a removal that no notice tells of. The server stores its privacy answer itself, and
// the api process alone answers a listener.
func TestTheRolesOfAServerFollowAnAccessChangeTogether(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	conn := testnats.Connect(t, pair.nats)
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: natsgo.MemoryStorage})

	options := dispatchOptions{NATSURL: pair.nats, SigningKey: multiprocessSigningKey}
	served := map[string]*dispatchProcess{}
	for _, role := range []string{"api", "rooms", "worker"} {
		served[role] = startTaggedRole(t, pair.database, "visibility-"+role, role, options)
	}
	for _, process := range served {
		process.waitHealthy(t)
	}
	client, err := envoybus.ConnectPrivacyAnswer("another-api", []string{pair.nats}, testnats.SeedOnly(""))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, client.Close)
	testwait.Eventually(t, "the privacy-answer connection to connect", client.Connected)
	testwait.Until(t, "the server to store that nothing is restricted, without which a listener delivers nothing", func() (string, bool) {
		stored, err := client.Read(t.Context())
		return fmt.Sprintf("%s (%v)", stored.Value, err), err == nil && string(stored.Value) == envoybus.PrivacyAnswerOpen
	})
	if _, err := pair.database.Pool.Exec(t.Context(), `insert into people (email, member_kind)
		values ('alice', 'full'), ('bob@example.com', 'full'), ('carol@example.com', 'full'), ('dave@example.com', 'full') on conflict do nothing`); err != nil {
		t.Fatalf("seed the readers: %v", err)
	}
	served["api"].createProject(t, "VAULT", "Turns private")
	_, artifactID := served["api"].createIssueIn(t, "VAULT", "Read by four people", "Kept in the vault.")

	storetest.TurnRowSecurityOn(t, pair.database)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writeAccess := func(what string, write func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		var err error
		testwait.Eventually(t, "the transactions from before the switch to end, to "+what, func() bool {
			err = pgx.BeginFunc(t.Context(), pair.database.Pool, func(tx pgx.Tx) error { return write(t.Context(), tx) })
			return !errors.Is(err, store.ErrRowSecurityNotReady)
		})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	writeAccess("give VAULT its owner", func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := access.SetOwner(ctx, tx, events.NewBroker(), "VAULT", "alice", alice)
		return err
	})
	for _, listed := range []string{"carol@example.com", "dave@example.com"} {
		served["api"].call(t, http.MethodPut, "/api/v2/projects/VAULT/access/persons/"+listed, "", http.StatusOK)
	}

	readers := map[string]*docstest.Peer{}
	for _, login := range []string{"alice", "bob@example.com", "carol@example.com", "dave@example.com"} {
		readers[login] = served["rooms"].openEditorAs(t, login, artifactID, "Kept in the vault.\n")
	}
	open := func(login string) bool {
		select {
		case <-readers[login].Ended:
			return false
		default:
			return true
		}
	}
	requireEnds := func(change, gone string, stay ...string) {
		t.Helper()
		waitUntil(t, accessChangeBound, gone+"'s document socket to end after "+change, func() bool { return !open(gone) })
		for _, login := range stay {
			if !open(login) {
				t.Fatalf("%s's document socket ended after %s: %s", login, change, readers[login].Ending())
			}
		}
	}

	another := &privacyanswer.Guard{Client: client, Clock: noListenerToOutlast{clock.Real()}}
	if err := another.Check(t.Context(), pair.database); err != nil || !another.HeldOpen() {
		t.Fatalf("the check with nothing restricted: held open=%t, %v", another.HeldOpen(), err)
	}
	writeAccess("turn VAULT private", func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, events.NewBroker(), "VAULT", model.ProjectPrivate, alice, another.Restrict)
		if err == nil && !open("bob@example.com") {
			t.Errorf("bob's document socket ended before VAULT was private: %s", readers["bob@example.com"].Ending())
		}
		return err
	})
	requireEnds("VAULT turned private", "bob@example.com", "alice", "carol@example.com", "dave@example.com")

	served["api"].call(t, http.MethodDelete, "/api/v2/projects/VAULT/access/persons/carol@example.com", "", http.StatusOK)
	requireEnds("the api process took carol off VAULT", "carol@example.com", "alice", "dave@example.com")

	removed, err := pair.database.Pool.Exec(t.Context(), `delete from project_access where project_key = 'VAULT' and principal = 'dave@example.com'`)
	if err != nil || removed.RowsAffected() != 1 {
		t.Fatalf("take dave off VAULT with no notice: %v, %d rows", err, removed.RowsAffected())
	}
	requireEnds("dave was taken off VAULT with no notice", "dave@example.com", "alice")

	listener, err := bus.ConnectOwningStream([]string{pair.nats}, bus.WithName("visibility-listener"))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, listener.Close)
	ask := func() error {
		_, err := bus.NewDispatchSessionAccess(listener).Request(t.Context(), bus.DispatchSessionAccessRequest{
			Session: "ses_of_the_roles",
			Credential: &bus.SessionCredential{
				Person: "alice", Projects: []string{"VAULT"}, Broker: true,
				SessionUse: &oauthwire.NumberedUse{
					Kind: oauthwire.UseRecord, Session: "ses_of_the_roles", Principal: new("visibility-fixture-principal"),
					TokenUse: oauthwire.TokenUse{
						Person: new("alice"), Service: new(""), ProjectScope: new("person"), Projects: new([]string{"VAULT"}),
					},
				},
			},
		})
		return err
	}
	if err := ask(); err != nil {
		t.Fatalf("the api process answers a listener with %v", err)
	}
	stop(t, served["api"])
	for _, role := range []string{"rooms", "worker"} {
		served[role].waitHealthy(t)
	}
	if err := ask(); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("with the rooms and the worker process alone a listener gets %v, want %v", err, natsgo.ErrNoResponders)
	}
}
