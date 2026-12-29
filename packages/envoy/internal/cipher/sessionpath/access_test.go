package sessionpath

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openList() accesswire.List {
	return accesswire.List{Projects: []accesswire.Project{{Key: "P", State: accesswire.Public}, {Key: "Q", State: accesswire.Public}}}
}

func appliedAccess(t *testing.T, s Store) (Store, func(bool)) {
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
	s.Access = &people.Access{Keys: keys}
	store := people.Store{Pool: s.Pool, Schema: s.Schema, Cuts: ends.Store{Pool: s.Pool, Schema: s.Schema}}
	number := int64(10)
	apply := func(open bool) {
		t.Helper()
		state := accesswire.Private
		if open {
			state = accesswire.Public
		}
		body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{{Key: "P", State: state}, {Key: "Q", State: accesswire.Public}}})
		if err != nil {
			t.Fatal(err)
		}
		pending, err := store.BeginRead(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		answer, err := signer.Answer(pending.Question, number, body, accesswire.MaxWait)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Apply(t.Context(), pending, answer, keys); err != nil {
			t.Fatal(err)
		}
		number++
	}
	apply(true)
	return s, apply
}

func TestFirstPathsCannotOutrunTheListThatJudgedThem(t *testing.T) {
	for _, atHub := range []bool{false, true} {
		for _, lost := range []bool{false, true} {
			name := "listener-kept"
			if atHub {
				name = "hub-kept"
			}
			if lost {
				name += "-lost"
			}
			t.Run(name, func(t *testing.T) {
				s, apply := appliedAccess(t, fixture(t))
				mine, read, _ := oneConnection(t, s, afterItsFirstRead)
				mine.Access = s.Access
				subject := rights.Subject{Person: "person@example.com", Member: rights.MemberFull, Scope: rights.ScopePerson, Granted: []string{"Q"}}
				if lost {
					subject.Granted = []string{"P"}
				}
				login := Login{Session: served, Holder: "person:person@example.com", Told: Told{Path: Legacy}, Programs: both,
					Judge: func(state *people.State) error { return state.Check(subject) }}
				type result struct {
					standing Standing
					refused  *Refused
					err      error
				}
				done := make(chan result, 1)
				go func() {
					var r result
					if atHub {
						_, r.refused, r.err = mine.Admit(t.Context(), offered, login)
					} else {
						r.standing, r.err = mine.Serves(t.Context(), offered, login)
					}
					done <- r
				}()
				testwait.Receive(t, "the first path to read the old list", read.entered)
				apply(false)
				read.open()
				got := testwait.Receive(t, "the guarded first path", done)
				if got.err != nil {
					t.Fatal(got.err)
				}
				var rows int
				scan(t, s, &rows, `select count(*) from session_paths`)
				if lost {
					if rows != 0 || atHub && (got.refused == nil || !errors.Is(got.refused.Cause, rights.ErrRenew)) || !atHub && got.standing.Path != StoredNone {
						t.Fatalf("lost authority stored %d paths, refusal %+v, standing %+v", rows, got.refused, got.standing)
					}
				} else if rows != 1 || got.refused != nil || !atHub && got.standing.Path != string(Legacy) {
					t.Fatalf("kept authority stored %d paths, refusal %+v, standing %+v", rows, got.refused, got.standing)
				}
			})
		}
	}
}

func TestAListenerRenewsAStoredPathDespiteLostAuthority(t *testing.T) {
	base := fixture(t)
	connect(t, base, served, Legacy)
	s, apply := appliedAccess(t, base)
	away(t, s, served, "2 days")
	apply(false)
	subject := rights.Subject{Person: "person@example.com", Member: rights.MemberFull, Scope: rights.ScopePerson, Granted: []string{"P"}}
	standing, err := s.Serves(t.Context(), offered, Login{Session: served, Holder: "person:person@example.com", Judge: func(state *people.State) error { return state.Check(subject) }})
	if err != nil || standing.Path != string(Legacy) || !standing.Refused {
		t.Fatalf("the listener's word = %+v, %v, want the renewed legacy path and refused authority", standing, err)
	}
	var renewed bool
	scan(t, s, &renewed, `select used_at > clock_timestamp() - interval '1 minute' from session_paths where session = $1`, served)
	if !renewed {
		t.Fatal("the refused listener's word left the stored path to lapse")
	}
}
