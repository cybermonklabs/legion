// Package agreements holds each person's agreement with an answer or with a decision. It is the only writer of the table
// agreements.
package agreements

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Thing is what a person agrees with: an Answer or a Decision.
type Thing interface{ row() row }

// Answer is the answer that the event EventID gave to an ask, with the time that the event holds.
type Answer struct {
	AskID   string
	EventID int64
	At      string
}

// Decision is a decision with the text that the person agrees with. The sum is empty where nobody knows the text.
type Decision struct {
	ArtifactID, BlockID string
	TextSHA256          string
	ChangedVersion      int
}

// Maker is the token or the session through which an agent agrees for the person. The zero Maker is the person.
type Maker struct{ TokenID, Session *string }

// Agreement is one person's agreement as it is stored. Its text and version are those of a decision, and empty for an answer.
type Agreement struct {
	Login          string    `json:"login"`
	TokenID        *string   `json:"token_id"`
	Session        *string   `json:"session"`
	At             time.Time `json:"at"`
	TextSHA256     string    `json:"text_sha256"`
	ChangedVersion int       `json:"changed_version"`
}

type row struct {
	constraint, columns string
	thing, words        string
	document            string
	key, rest           []any
}

func (a Answer) row() row {
	return row{
		constraint: "agreements_answer", columns: "ask_id, answer_event_id, answer_at",
		thing: "ask_id = $4::uuid and answer_event_id = $5::bigint", words: "true",
		key: []any{a.AskID, a.EventID}, rest: []any{a.At},
	}
}

func (d Decision) row() row {
	return row{
		constraint: "agreements_decision", columns: "artifact_id, block_id, text_sha256, changed_version",
		thing: "artifact_id = $4::uuid and block_id = $5::text", words: "text_sha256 = $6::text", document: d.ArtifactID,
		key: []any{d.ArtifactID, d.BlockID, d.TextSHA256}, rest: []any{d.ChangedVersion},
	}
}

func (r row) places() string {
	places := make([]string, len(r.key)+len(r.rest))
	for index := range places {
		places[index] = fmt.Sprintf("$%d", index+4)
	}
	return strings.Join(places, ", ")
}

func arguments(login string, maker Maker, values ...[]any) []any {
	return slices.Concat(append([][]any{{login, maker.TokenID, maker.Session}}, values...)...)
}

// MakerOf is the maker that an act of who records: the token and the session of the act, or the person where it names none.
func MakerOf(who model.Actor) Maker {
	var maker Maker
	if who.Act == nil {
		return maker
	}
	if who.Act.TokenID != "" {
		maker.TokenID = &who.Act.TokenID
	}
	if who.Act.Session != "" {
		maker.Session = &who.Act.Session
	}
	return maker
}

// Agree records that the person agrees with the thing. The person's own agreement stands against a later one of an agent,
// and takes the place of an earlier one. Where nothing changes it writes no row, and changed is false. The caller holds the
// lock of the thing's owner.
func Agree(ctx context.Context, tx pgx.Tx, login string, thing Thing, maker Maker) (agreement Agreement, changed bool, err error) {
	if decision, ok := thing.(Decision); ok && decision.TextSHA256 == "" {
		return Agreement{}, false, errors.New("an agreement with a decision needs the text that the person agrees with")
	}
	r := thing.row()
	const stored = `token_id, session, agreed_at, coalesce(text_sha256, ''), coalesce(changed_version, 0)`
	agreement.Login = login
	if _, err := tx.Exec(ctx, `delete from agreements where login <> $1 and `+strings.NewReplacer("$4", "$2", "$5", "$3").Replace(r.thing), append([]any{login}, r.key[:2]...)...); err != nil {
		return Agreement{}, false, err
	}
	err = tx.QueryRow(ctx, `
		with written as (
			insert into agreements as held (login, token_id, session, agreed_at, `+r.columns+`)
			values ($1, $2, $3, clock_timestamp(), `+r.places()+`)
			on conflict on constraint `+r.constraint+` do update set token_id = excluded.token_id, session = excluded.session,
				agreed_at = case when excluded.token_id is null and excluded.session is null then excluded.agreed_at else held.agreed_at end
				where (held.token_id is not null or held.session is not null)
					and (held.token_id, held.session) is distinct from (excluded.token_id, excluded.session)
			returning *
		)
		select `+stored+`, true from written
		union all
		select `+stored+`, false from agreements where login = $1 and `+r.thing+` and `+r.words+` and not exists (select from written)`,
		arguments(login, maker, r.key, r.rest)...).
		Scan(&agreement.TokenID, &agreement.Session, &agreement.At, &agreement.TextSHA256, &agreement.ChangedVersion, &changed)
	if err != nil {
		return Agreement{}, false, fmt.Errorf("record the agreement of %s: %w", login, err)
	}
	return agreement, changed, nil
}

// TakeBack removes the person's agreements with the thing: with each text of a decision. An agent removes only those that
// an agent made. Where it leaves the person's own agreement with the thing as it is now, kept is the time of that one. The
// caller holds the lock of the thing's owner. It locks the document of a decision before the rows, because a document that
// passes its keys on takes the same rows in another order.
func TakeBack(ctx context.Context, tx pgx.Tx, login string, thing Thing, maker Maker) (removed []Agreement, kept *time.Time, err error) {
	r := thing.row()
	if r.document != "" {
		if err := store.ExecLockWait(ctx, tx, `select from artifacts where id = $1 for key share`, r.document); err != nil {
			return nil, nil, fmt.Errorf("hold the document of a decision: %w", err)
		}
	}
	var gone []byte
	err = tx.QueryRow(ctx, `
		with removed as (
			delete from agreements held where login = $1 and `+r.thing+`
				and (held.token_id is not null or held.session is not null or $2::text is null and $3::text is null)
			returning `+asJSON+` as agreement, agreed_at, id
		)
		select (select coalesce(jsonb_agg(agreement order by agreed_at desc, id desc), '[]') from removed),
			(select agreed_at from agreements where login = $1 and `+r.thing+` and `+r.words+`
				and token_id is null and session is null and ($2::text is not null or $3::text is not null))`,
		arguments(login, maker, r.key)...).Scan(&gone, &kept)
	if err != nil {
		return nil, nil, fmt.Errorf("take back the agreement of %s: %w", login, err)
	}
	if err := json.Unmarshal(gone, &removed); err != nil {
		return nil, nil, fmt.Errorf("read the agreements that %s took back: %w", login, err)
	}
	return removed, kept, nil
}
