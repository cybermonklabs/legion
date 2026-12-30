package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/closer"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

const (
	losesP = "loses-p@example.com"
	keepsP = "keeps-p@example.com"
)

type dispatchSource struct {
	store  people.Store
	signer accesswire.Signer
	keys   accesswire.Keys
	public *ecdsa.PublicKey
}

func newDispatchSource(t *testing.T, pool *pgxpool.Pool, schema string) dispatchSource {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accesswire.NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := accesswire.NewKeys(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return dispatchSource{store: people.Store{Pool: pool, Schema: schema, Cuts: ends.Store{Pool: pool, Schema: schema}}, signer: signer, keys: keys, public: &key.PublicKey}
}

func (d dispatchSource) apply(t *testing.T, number int64, p accesswire.ProjectState) []int64 {
	t.Helper()
	return d.applyProjects(t, number, []accesswire.Project{
		{Key: "P", State: p, Named: []string{keepsP}}, {Key: "Q", State: accesswire.Public},
	})
}

func (d dispatchSource) applyProjects(t *testing.T, number int64, projects []accesswire.Project) []int64 {
	return d.applyList(t, number, accesswire.List{Projects: projects})
}

func (d dispatchSource) applyList(t *testing.T, number int64, list accesswire.List) []int64 {
	t.Helper()
	body, err := accesswire.Encode(list)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := d.store.BeginRead(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer, err := d.signer.Answer(pending.Question, number, body, accesswire.MaxWait)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := d.store.Apply(t.Context(), pending, answer, d.keys)
	if err != nil {
		t.Fatal(err)
	}
	return applied.Cuts
}

func (d dispatchSource) losses() *dispatchLosses {
	return newDispatchLosses(d.store, &people.Access{Keys: d.keys, CutOn: d.store.CutOn})
}

func (r *looksRig) dispatch(t *testing.T) dispatchSource {
	t.Helper()
	d := newDispatchSource(t, r.ends.Pool, r.ends.Schema)
	d.apply(t, 10, accesswire.Public)
	r.exec(t, `update nats_cuts set finished_at = clock_timestamp()`)
	r.resolveBy(d.losses())
	return d
}

func (r *looksRig) let(t *testing.T, session, person string, projects ...string) closer.Connection {
	t.Helper()
	id, differs, err := r.lists.Hold(t.Context(), session,
		sessionlist.List{Access: rights.ScopeNamed, Identity: sessionpath.HolderOf(person, ""), Projects: projects, Member: rights.MemberFull}, time.Hour)
	if err != nil || id == "" || differs != nil {
		t.Fatalf("the list of %s is answered %q, %q and %v, want it held", session, id, differs, err)
	}
	return closer.Connection{User: "session/" + session, Labels: []string{r.label("person", person), r.label("list", id)}}
}

func (r *looksRig) openNumbers(t *testing.T) []int64 {
	t.Helper()
	var open []int64
	if err := r.ends.Pool.QueryRow(t.Context(), `select coalesce(array_agg(number order by number), '{}') from nats_cuts where finished_at is null`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	return open
}

func (r *looksRig) lastAskedAbout(t *testing.T, number int64) closer.Row {
	t.Helper()
	if len(r.asked) > 0 {
		for _, row := range r.asked[len(r.asked)-1] {
			if row.Number == number {
				return row
			}
		}
	}
	t.Fatalf("the hub was asked about %v, want the row %d among them", r.asked, number)
	return closer.Row{}
}

func TestALookResolvesALossOfDispatchsListBesideTheEndedRecords(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	d := r.dispatch(t)
	lost, other, kept := r.let(t, "lost", losesP, "P", "Q"), r.let(t, "other", losesP, "Q"), r.let(t, "kept", keepsP, "P")
	admission, refused, err := (sessionpath.Store{Pool: r.ends.Pool, Schema: r.ends.Schema}).Admit(t.Context(), sessionpath.Rules{},
		sessionpath.Login{Session: "old", Holder: sessionpath.HolderOf(losesP, "")})
	if err != nil || refused != nil || admission.Path != sessionpath.Legacy {
		t.Fatalf("the sign-in on the old path = %+v, %+v, %v; want it admitted there", admission, refused, err)
	}
	old := closer.Connection{User: "session/old", Labels: []string{r.label("person", losesP), r.label("path", admission.Link)}}
	loss := d.apply(t, 11, accesswire.Private)
	if len(loss) != 1 {
		t.Fatalf("the loss of P wrote the rows %v, want one", loss)
	}
	path := r.write(t, "gone", 6*time.Second, closer.Waiting)
	r.states[""] = closer.Waiting

	r.looks(t, 1)
	if len(r.asked) != 1 || len(r.asked[0]) != 2 {
		t.Fatalf("one look asked the hub about %v, want one question about both rows", r.asked)
	}
	if row := r.lastAskedAbout(t, path); row.Holds != nil || row.Label != "label-of-path-gone" {
		t.Errorf("the changed path is asked about as %+v, want its label alone", row)
	}
	row := r.lastAskedAbout(t, loss[0])
	if row.Holds == nil || row.Label != "" || row.Cause != "project_lost" {
		t.Fatalf("the loss of P is asked about as %+v, want its connections by their rights", row)
	}
	for name, connection := range map[string]struct {
		closer.Connection
		want bool
	}{"holds P and lost it": {lost, true}, "holds Q alone": {other, false}, "holds P and keeps it": {kept, false}, "is on the old path": {old, false}} {
		if got := row.Holds(connection.Connection); got != connection.want {
			t.Errorf("a connection that %s belongs to the loss: %t, want %t", name, got, connection.want)
		}
	}

	r.states[""] = closer.Finished
	r.looks(t, 1)
	if open := r.openNumbers(t); !slices.Equal(open, []int64{path}) {
		t.Errorf("the rows %v are open once no server holds a connection of the loss, want %d alone", open, path)
	}
}

func TestALateAnswerIsNotJudgedByRightsFromBefore(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	d := r.dispatch(t)
	connection := r.let(t, "lost", losesP, "P")
	loss := d.apply(t, 11, accesswire.Private)
	r.states[""] = closer.ServerSilent
	r.looks(t, 1)
	before := r.lastAskedAbout(t, loss[0])
	if !before.Holds(connection) {
		t.Fatal("the connection does not belong to the loss while P is lost")
	}
	r.looks(t, 1)
	if !before.Holds(connection) {
		t.Error("an answer to the look before is not used while the rights are the same")
	}
	d.apply(t, 12, accesswire.Public)
	r.looks(t, 1)
	if before.Holds(connection) {
		t.Error("an answer to a look from before the return of P ends a connection that has it again")
	}
	if r.lastAskedAbout(t, loss[0]).Holds(connection) {
		t.Error("the open row ends a connection that has P again")
	}
}

func TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut(t *testing.T) {
	t.Parallel()
	r := newLooksRig(t)
	d := r.dispatch(t)
	loss := d.apply(t, 11, accesswire.Private)
	r.exec(t, `update nats_cuts set found_at = clock_timestamp() - interval '9 seconds' where number = $1`, loss[0])
	r.exec(t, `update dispatch_access_state set signed_record = 'unreadable'`)
	r.write(t, "gone", 6*time.Second, closer.Finished)
	r.looks(t, 2)
	if len(r.asked) != 1 || len(r.asked[0]) != 1 || r.asked[0][0].Holds != nil {
		t.Errorf("without a list the hub was asked about %v, want the changed path alone", r.asked)
	}
	if open := r.openNumbers(t); !slices.Equal(open, loss) {
		t.Errorf("the rows %v are open while the list cannot be read, want the loss %v", open, loss)
	}
	r.requireSeries(t, "after two looks without a list", cutSeries(map[string]string{`overdue_total{reason="list_unread"}`: "1"}))
}
