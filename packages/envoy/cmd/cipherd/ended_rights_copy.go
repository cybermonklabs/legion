package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// lostNamesLate leaves the most of a look for the hub while the broker's own database hangs.
const lostNamesLate = time.Second

type endedRightsCopy struct {
	rights  *oauthstore.Store
	ends    ends.Store
	clock   clock.Clock
	failing bool
}

func newEndedRightsCopy(login *natslogin.Login, rights *oauthstore.Store) *endedRightsCopy {
	return &endedRightsCopy{rights: rights, ends: ends.Store{Pool: login.Ends, Schema: login.Database.Schema}, clock: clock.Real()}
}

func (c *endedRightsCopy) copyEnds(ctx context.Context) error {
	err := c.writeEnded(ctx)
	c.logEnded(err)
	return err
}

// writeEnded writes the end of each token that a loss of access ended and of each right that was revoked.
// It forgets them only after that, so a process that stops in between leaves them to the next look, and a
// row that stands two times does no harm.
func (c *endedRightsCopy) writeEnded(ctx context.Context) error {
	ctx, cancel := c.clock.WithTimeout(ctx, lostNamesLate)
	defer cancel()
	lost, err := c.rights.UnwrittenEnds(ctx)
	if err != nil {
		return err
	}
	revoked, err := c.rights.EndedRights(ctx)
	if err != nil || len(lost)+len(revoked) == 0 {
		return err
	}
	losses := make([]string, len(lost))
	var ended []ends.End
	for i, loss := range lost {
		losses[i] = loss.Loss
		for _, token := range loss.Tokens {
			ended = append(ended, ends.End{Kind: "token", Record: token, Cause: "access_lost"})
		}
	}
	numbers := make([]int64, len(revoked))
	for i, right := range revoked {
		numbers[i] = right.Number
		ended = append(ended, ends.End{Kind: right.Kind, Record: right.Record, Cause: right.Cause})
	}
	err = logindb.InTx(ctx, c.ends.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		return true, c.ends.WriteAll(ctx, tx, ended)
	})
	if err != nil {
		return err
	}
	return errors.Join(c.rights.EndsWritten(ctx, losses), c.rights.EndedRightsWritten(ctx, numbers))
}

func (c *endedRightsCopy) logEnded(err error) {
	switch {
	case err != nil && !c.failing:
		slog.Error("broker: the tokens, credentials and bindings that ended could not be read or written down for the cut of their NATS connections, so those connections stay until that succeeds", "error", err)
	case err == nil && c.failing:
		slog.Info("broker: the NATS connections of tokens, credentials and bindings that end are cut again")
	}
	c.failing = err != nil
}
