package oauthstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

// Origin is the authority that a token of the broker comes from, as the token's row stores it. It is exactly
// one of these: the pod of the platform token that was traded, the Google account of that token with the
// second in which Google made it, or a word for an authority that no end can name.
type Origin struct {
	Pod     string `json:"pod,omitempty"`
	Account string `json:"account,omitempty"`
	Issued  int64  `json:"issued,omitempty"`
	Own     string `json:"own,omitempty"`
}

// The words of Origin.Own.
const (
	// OwnActorRenewal is a renewal that the actor's registered key proves.
	OwnActorRenewal = "actor_renewal"
	// OwnPane is a trade that the key of a pane's registration proves.
	OwnPane = "pane"
	// OwnSignIn is a person's sign-in on a machine.
	OwnSignIn = "sign_in"
	// OwnWorkflow is a run of a GitHub workflow.
	OwnWorkflow = "workflow"
	// OwnGrant is a grant for which the broker makes the token itself.
	OwnGrant = "grant"
	// OwnLogin is a machine login that a person approved.
	OwnLogin = "login"

	ownUnrecorded = "unrecorded"
)

// ErrNoOrigin refuses to store a traded token whose session does not name exactly one origin.
var ErrNoOrigin = errors.New("oauthstore: a traded token's session does not name the one authority that it comes from")

func (o Origin) whole() bool {
	switch {
	case o.Pod != "":
		return o == Origin{Pod: o.Pod}
	case o.Account != "":
		return o.Issued > 0 && o.Own == ""
	}
	return o.Own != "" && o.Issued == 0
}

// Platform is what an end of the origin names: nobody, for an authority of its own.
func (o Origin) Platform() serviceends.Origin {
	return serviceends.Origin{Pod: o.Pod, Account: o.Account, Issued: time.Unix(o.Issued, 0)}
}

func storedOrigin(request oauth2.Requester) ([]byte, error) {
	origin := Origin{Own: OwnLogin}
	if session, traded := request.GetSession().(*ExchangeSession); traded {
		origin = session.Origin
	}
	if !origin.whole() {
		return nil, ErrNoOrigin
	}
	return json.Marshal(origin)
}

// Admit is serviceends.Admit in the transaction that ctx carries.
func (s *Store) Admit(ctx context.Context, origins ...serviceends.Origin) error {
	state, err := txOf(ctx)
	if err != nil {
		return err
	}
	return serviceends.Admit(ctx, state.tx, origins...)
}

// RefuseEnded answers serviceends.ErrEnded for an origin that the operator has ended, and
// serviceends.ErrUnjudged where that cannot be read.
func (s *Store) RefuseEnded(ctx context.Context, origin serviceends.Origin) error {
	ended, err := serviceends.Store{Pool: s.pool}.Ended(ctx, origin)
	if err != nil {
		return fmt.Errorf("%w: %w", serviceends.ErrUnjudged, err)
	}
	if ended[0] {
		return serviceends.ErrEnded
	}
	return nil
}

func textSQL(value string) string {
	return `(jsonb_typeof(` + value + `) = 'string' and ` + value + ` <> '""')`
}

func secondsSQL(value string) string {
	return `case jsonb_typeof(` + value + `) when 'number' then (` + value + `)::numeric between 1 and 253402300799
		and (` + value + `)::numeric % 1 = 0 else false end`
}

// originSQL is a query of one row for the stored request that the SQL expression request names: origin, and
// live, which is whether no end takes it. A row of a release that stored no origin is judged by the platform
// token that its session keeps, whose missing issue time is older than each end. A person's sign-in keeps one
// too, and is the person's own, which the machine in its claims tells. An origin that does not read
// is null and not live, and no value of it fails the statement, which can read many tokens.
func originSQL(request string) string {
	return `(select read.origin, read.origin is not null and not ` + serviceends.EndedSQL(`read.origin ->> 'pod'`, `read.origin ->> 'account'`,
		`to_timestamp((read.origin ->> 'issued')::float8)`) + ` as live
		from (select case
			when stored.origin is null then case
				when ` + textSQL(`stored.shown #> '{kubernetes.io,pod,uid}'`) + ` then jsonb_build_object('pod', stored.shown #> '{kubernetes.io,pod,uid}')
				when stored.machine is null and ` + textSQL(`stored.shown -> 'email'`) + ` then jsonb_build_object('account', stored.shown -> 'email',
					'issued', case when ` + secondsSQL(`stored.shown -> 'iat'`) + ` then stored.shown -> 'iat' else '0' end)
				else '{"own": "` + ownUnrecorded + `"}' end
			when num_nonnulls(stored.origin -> 'pod', stored.origin -> 'account', stored.origin -> 'own') <> 1 then null
			when stored.origin -> 'issued' is null and (` + textSQL(`stored.origin -> 'pod'`) + ` or ` + textSQL(`stored.origin -> 'own'`) + `) then stored.origin
			when ` + textSQL(`stored.origin -> 'account'`) + ` and ` + secondsSQL(`stored.origin -> 'issued'`) + ` then stored.origin
			end as origin
			from (select ` + request + ` #> '{session,origin}' as origin, ` + request + ` #> '{session,subject_token}' as shown,
				` + request + ` #> '{session,extra,machine}' as machine offset 0) stored
			offset 0) read)`
}

func admitToken(ctx context.Context, tx pgx.Tx, signature string) error {
	read := func(lock string) (origin *Origin, err error) {
		var live bool
		err = tx.QueryRow(ctx, `select token.active and token.expires_at > clock_timestamp() and origin.live, origin.origin
			from oauth_access_tokens token cross join lateral `+originSQL("token.request")+` origin
			where token.signature = $1`+lock, signature).Scan(&live, &origin)
		if err != nil {
			return nil, err
		}
		if !live {
			return nil, oauth2.ErrNotFound
		}
		return origin, nil
	}
	before, err := read("")
	if err != nil {
		return err
	}
	if err := serviceends.Admit(ctx, tx, before.Platform()); err != nil {
		return err
	}
	locked, err := read(" for share of token")
	if err != nil {
		return err
	}
	if *locked != *before {
		return fmt.Errorf("oauthstore: the origin of a token changed from %+v to %+v while the token was locked", *before, *locked)
	}
	return nil
}
