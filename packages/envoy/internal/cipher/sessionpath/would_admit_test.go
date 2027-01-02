package sessionpath

import (
	"errors"
	"fmt"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/testpool"
)

func readOnly(t *testing.T, s Store) Store {
	t.Helper()
	address, err := url.Parse(s.Pool.Config().ConnString())
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	query := address.Query()
	query.Set("default_transaction_read_only", "on")
	address.RawQuery = query.Encode()
	pool, err := testpool.NewPool(t.Context(), address.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return Store{Pool: pool, Schema: s.Schema, PoolReadsByKey: s.PoolReadsByKey}
}

func TestWouldAdmitSaysWhatAdmitDoes(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	type question struct {
		state string
		rules Rules
		login Login
		link  string
	}
	var questions []question
	var states pgx.Batch
	for _, row := range []struct {
		name, unused string
		path         Path
		counts       bool
	}{
		{name: "no row"},
		{"on legacy", "1 hour", Legacy, true},
		{"on native", "1 hour", Native, true},
		{"on legacy, unused for two days", "2 days", Legacy, true},
		{"on native, unused for 34 days", "34 days", Native, true},
		{"on legacy, unused for 34 days", "34 days", Legacy, false},
		{"on an unknown path", "1 hour", "example-later", true},
	} {
		for _, changed := range []Path{"", Legacy, Native, "example-later"} {
			for _, told := range []Told{{}, {Path: Legacy}, {Path: Native}, {Path: "example-later"}, {Problem: TryAgain}} {
				for _, programs := range [][]Path{nil, {Legacy}, both} {
					for _, actor := range []bool{false, true} {
						for _, offer := range []Offer{NotOffered, Offered, Restoring} {
							q := question{
								state: fmt.Sprintf("%s, moved to %q, told %+v, runs %q, actor %t, offer %v", row.name, changed, told, programs, actor, offer),
								rules: Rules{Offer: offer},
								login: Login{Session: fmt.Sprintf("example-session-%d", len(questions)), Holder: owner, Told: told, Programs: programs, Actor: actor},
							}
							if changed != "" {
								link := logindb.NewID()
								states.Queue(`insert into session_path_changes (session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by)
									values ($1, 1, $1, 'legacy', $2, $3, now(), now(), 'example-operator')`, q.login.Session, changed, link)
								if changed == Native {
									q.link = link
								}
							}
							if row.path != "" {
								link := logindb.NewID()
								states.Queue(`insert into session_paths (session, path, link, set_at, used_at) values ($1, $2, $3, now(), now() - $4::interval)`,
									q.login.Session, row.path, link, row.unused)
								if row.counts {
									q.link = link
								}
							}
							questions = append(questions, q)
						}
					}
				}
			}
		}
	}
	if err := s.Pool.SendBatch(t.Context(), &states).Close(); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		admission Admission
		refused   string
		unknown   bool
	}
	answered := func(q question, a Admission, refused *Refused, err error) answer {
		t.Helper()
		if err != nil && !errors.Is(err, ErrUnknownPath) {
			t.Fatalf("%s: %v", q.state, err)
		}
		if refused != nil {
			return answer{a, refused.Code, err != nil}
		}
		return answer{a, "", err != nil}
	}
	before, reader := everyRow(t, s), readOnly(t, s)
	would := make([]answer, len(questions))
	for i, q := range questions {
		a, refused, err := reader.WouldAdmit(t.Context(), q.rules, q.login)
		would[i] = answered(q, a, refused, err)
	}
	if after := everyRow(t, s); after != before {
		t.Fatal("WouldAdmit changed what is stored")
	}
	for i, q := range questions {
		a, refused, err := s.Admit(t.Context(), q.rules, q.login)
		does := answered(q, a, refused, err)
		if does.admission.Path != "" {
			checkLink(t, does.admission.Link)
			if q.link == "" {
				does.admission.Link = ""
			}
		}
		if would[i] != does {
			t.Errorf("%s: WouldAdmit = %+v, and Admit = %+v", q.state, would[i], does)
		}
	}
}
