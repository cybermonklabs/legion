// Package answerstore keeps one stored answer for each original delivery (INFRA-204, "One
// answer"). A grant names the delivery's original recipient, the delivery, the reply route and the
// origin post; the answer key is listenerwire.AnswerKey over those four values. A reservation
// (answer_post_keys) holds the first stored reply for a key with no expiry, so a second keyed
// post from any writer that the grant binds replays the first.
package answerstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var ErrForbidden = errors.New("answer grant does not authorize this session and destination")
var ErrOtherTarget = errors.New("answer key belongs to a different destination")

type Grant struct {
	Recipient, Delivery, Route, Origin string
}

type Binding struct {
	Session, Principal string
}

type Queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func Issue(ctx context.Context, tx pgx.Tx, g Grant, first Binding) error {
	if g.Recipient == "" || g.Delivery == "" || g.Route == "" || g.Origin == "" {
		return ErrForbidden
	}
	inserted, err := tx.Exec(ctx, `insert into answer_grants (recipient,delivery,route,origin)
		values ($1,$2,$3,$4) on conflict (recipient,delivery) do nothing`, g.Recipient, g.Delivery, g.Route, g.Origin)
	if err != nil {
		return err
	}
	if inserted.RowsAffected() == 0 {
		found, err := Authorize(ctx, tx, g, first)
		if err == nil && found != g {
			return ErrForbidden
		}
		return err
	}
	return Bind(ctx, tx, g, first)
}

// RecordOriginal holds the exact initial credential separately from the mutable set of writers.
func RecordOriginal(ctx context.Context, tx pgx.Tx, g Grant, binding Binding) error {
	result, err := tx.Exec(ctx, `insert into answer_original_bindings(recipient,delivery,session,principal)
		values ($1,$2,$3,$4) on conflict (recipient,delivery) do nothing`, g.Recipient, g.Delivery, binding.Session, binding.Principal)
	if err != nil || result.RowsAffected() == 1 {
		return err
	}
	original, err := Original(ctx, tx, g)
	if err == nil && original != binding {
		return ErrForbidden
	}
	return err
}

func Original(ctx context.Context, q Queryer, g Grant) (Binding, error) {
	var binding Binding
	err := q.QueryRow(ctx, `select b.session,b.principal from answer_original_bindings b
		join answer_grants g using(recipient,delivery)
		where b.recipient=$1 and b.delivery=$2 and g.route=$3 and g.origin=$4 and g.revoked_at is null`,
		g.Recipient, g.Delivery, g.Route, g.Origin).Scan(&binding.Session, &binding.Principal)
	return binding, err
}

// RecordCallback is called in the transaction that creates the reply. A lost HTTP response
// leaves the same durable receipt as an acknowledged response.
func RecordCallback(ctx context.Context, tx pgx.Tx, g Grant, attempt int, writer Binding, post string, keyed bool) error {
	_, err := tx.Exec(ctx, `insert into answer_callback_receipts(route,origin,recipient,delivery,attempt,session,principal,post_id,keyed)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9)`, g.Route, g.Origin, g.Recipient, g.Delivery, attempt,
		writer.Session, writer.Principal, post, keyed)
	return err
}

func UnkeyedCallback(ctx context.Context, q Queryer, g Grant, attempt int, session string) (string, Binding, error) {
	binding := Binding{Session: session}
	var post string
	err := q.QueryRow(ctx, `select post_id::text,principal from answer_callback_receipts
		where route=$1 and origin=$2 and recipient=$3 and delivery=$4 and attempt=$5 and session=$6 and not keyed`,
		g.Route, g.Origin, g.Recipient, g.Delivery, attempt, session).Scan(&post, &binding.Principal)
	return post, binding, err
}

func Bind(ctx context.Context, tx pgx.Tx, g Grant, who Binding) error {
	if who.Session == "" || who.Principal == "" {
		return ErrForbidden
	}
	found, err := grant(ctx, tx, g)
	if err != nil {
		return err
	}
	if found != g {
		return ErrForbidden
	}
	_, err = tx.Exec(ctx, `insert into answer_runtime_bindings(recipient,delivery,session,principal)
		values($1,$2,$3,$4) on conflict do nothing`, g.Recipient, g.Delivery, who.Session, who.Principal)
	if err != nil {
		return err
	}
	_, err = Authorize(ctx, tx, g, who)
	return err
}

func grant(ctx context.Context, tx pgx.Tx, g Grant) (Grant, error) {
	found := Grant{Recipient: g.Recipient, Delivery: g.Delivery}
	err := tx.QueryRow(ctx, `select route,origin from answer_grants
		where recipient=$1 and delivery=$2 and revoked_at is null for share`, g.Recipient, g.Delivery).Scan(&found.Route, &found.Origin)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrForbidden
	}
	return found, err
}

func Authorize(ctx context.Context, tx pgx.Tx, identity Grant, who Binding) (Grant, error) {
	if who.Session == "" || who.Principal == "" {
		return Grant{}, ErrForbidden
	}
	g, err := grant(ctx, tx, identity)
	if err != nil {
		return Grant{}, err
	}
	var allowed string
	err = tx.QueryRow(ctx, `select session from answer_runtime_bindings
		where recipient=$1 and delivery=$2 and session=$3 and principal=$4 and revoked_at is null for share`,
		g.Recipient, g.Delivery, who.Session, who.Principal).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrForbidden
	}
	return g, err
}

func Revoke(ctx context.Context, tx pgx.Tx, g Grant) error {
	_, err := tx.Exec(ctx, `update answer_grants set revoked_at=coalesce(revoked_at,clock_timestamp())
		where recipient=$1 and delivery=$2`, g.Recipient, g.Delivery)
	return err
}

func RevokeBinding(ctx context.Context, tx pgx.Tx, g Grant, who Binding) error {
	_, err := tx.Exec(ctx, `update answer_runtime_bindings set revoked_at=coalesce(revoked_at,clock_timestamp())
		where recipient=$1 and delivery=$2 and session=$3 and principal=$4`, g.Recipient, g.Delivery, who.Session, who.Principal)
	return err
}

func RecordAttempt(ctx context.Context, tx pgx.Tx, g Grant, target string, attempt int) error {
	var hadRecipient, hadDelivery string
	err := tx.QueryRow(ctx, `insert into answer_delivery_attempts (route,origin,target,attempt,recipient,delivery)
		values($1,$2,$3,$4,$5,$6)
		on conflict (route,origin,target,attempt) do update set attempt=excluded.attempt
		returning recipient,delivery`, g.Route, g.Origin, target, attempt, g.Recipient, g.Delivery).Scan(&hadRecipient, &hadDelivery)
	if err == nil && (hadRecipient != g.Recipient || hadDelivery != g.Delivery) {
		return ErrForbidden
	}
	return err
}

func Attempt(ctx context.Context, q Queryer, g Grant, target string, attempt int) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `select exists(select 1 from answer_delivery_attempts where
		recipient=$1 and delivery=$2 and route=$3 and origin=$4 and target=$5 and attempt=$6)`,
		g.Recipient, g.Delivery, g.Route, g.Origin, target, attempt).Scan(&found)
	return found, err
}

func LatestAttempt(ctx context.Context, q Queryer, g Grant, who Binding) (string, int, error) {
	var target string
	var attempt int
	err := q.QueryRow(ctx, `select a.target,a.attempt from answer_delivery_attempts a
		join answer_grants g on (g.recipient,g.delivery)=(a.recipient,a.delivery)
		join answer_runtime_bindings b on (b.recipient,b.delivery)=(a.recipient,a.delivery)
		where a.recipient=$1 and a.delivery=$2 and a.route=$3 and a.origin=$4
		and g.route=a.route and g.origin=a.origin and g.revoked_at is null
		and b.session=$5 and b.principal=$6 and b.revoked_at is null order by a.attempt desc limit 1`,
		g.Recipient, g.Delivery, g.Route, g.Origin, who.Session, who.Principal).Scan(&target, &attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrForbidden
	}
	return target, attempt, err
}

func Protected(ctx context.Context, q Queryer, route, origin string, target *string) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `select exists(select 1 from answer_grants
		where route=$1 and origin=$2 and ($3::text is null or recipient=$3))`, route, origin, target).Scan(&found)
	return found, err
}

func Reserve(ctx context.Context, tx pgx.Tx, g Grant, key, post string) (string, error) {
	result, err := tx.Exec(ctx, `insert into answer_post_keys(key,recipient,delivery,route,origin,post_id)
		values($1,$2,$3,$4,$5,$6) on conflict do nothing`, key, g.Recipient, g.Delivery, g.Route, g.Origin, post)
	if err != nil || result.RowsAffected() == 1 {
		return "", err
	}
	var savedKey, id string
	var saved Grant
	err = tx.QueryRow(ctx, `select key,recipient,delivery,route,origin,post_id::text from answer_post_keys
		where key=$1 or (recipient,delivery)=($2,$3) order by (key=$1) desc limit 1`, key, g.Recipient, g.Delivery).
		Scan(&savedKey, &saved.Recipient, &saved.Delivery, &saved.Route, &saved.Origin, &id)
	if err != nil {
		return "", err
	}
	if saved != g || savedKey != key {
		return "", ErrOtherTarget
	}
	return id, nil
}

func Replay(ctx context.Context, tx pgx.Tx, g Grant, key string) (string, error) {
	var id string
	var saved Grant
	err := tx.QueryRow(ctx, `select recipient,delivery,route,origin,post_id::text from answer_post_keys where key=$1`, key).
		Scan(&saved.Recipient, &saved.Delivery, &saved.Route, &saved.Origin, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err == nil && saved != g {
		return "", ErrOtherTarget
	}
	return id, err
}
