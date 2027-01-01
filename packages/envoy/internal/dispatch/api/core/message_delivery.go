package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
)

// UntriedReplacedText and PossiblySentReplacedText are what Dispatch itself says of an attempt that a retry in another mode replaced.
const (
	UntriedReplacedText      = "not sent: replaced by a retry in another mode"
	PossiblySentReplacedText = "superseded by a retry in another mode; it may already have been delivered"
)

const AttemptVisibility = `(select arg from attempt_visibility)`

var WithheldAttemptsSQL = `
		with attempt_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg),
		withheld as materialized (
			select m.id from messages m
			where m.id = any($1::uuid[]) and ` + access.ViewerFlag(AttemptVisibility, "private") + ` and not ` + access.AttemptClause("m", AttemptVisibility) + `
		)
	`

// CallerSeesEveryRow tells whether the caller of ctx reads every row, so that no row has to be asked about.
func CallerSeesEveryRow(ctx context.Context) bool {
	viewer, read := ViewerFrom(ctx)
	return read && access.SeesEveryRow(viewer)
}

// AttemptsWithheld tells whether the caller gets the attempts of one of the messages ids only as they were committed
// (access.AttemptClause).
func AttemptsWithheld(ctx context.Context, q Queryer, ids ...string) (bool, error) {
	if CallerSeesEveryRow(ctx) {
		return false, nil
	}
	defer AuthTimeOf(ctx).Span()()
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return false, err
	}
	var withheld bool
	var reader []byte
	if err := q.QueryRow(ctx, WithheldAttemptsSQL+`select exists (select 1 from withheld), `+AttemptVisibility, ids, credential).Scan(&withheld, &reader); err != nil {
		return false, err
	}
	return withheld, access.KeepArgument(ctx, reader)
}
