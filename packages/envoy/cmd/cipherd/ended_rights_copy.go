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

const (
	// lostNamesLate leaves the most of a look for the hub while the broker's own database hangs.
	lostNamesLate = time.Second

	rightsAtOnce = 10_000
	rightsLate   = lostNamesLate / 4
)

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
// row that stands two times does no harm. Of a large backlog of rights it writes the newest first, in
// portions that each stay written, and leaves to the next looks what does not fit into rightsLate.
func (c *endedRightsCopy) writeEnded(ctx context.Context) error {
	ctx, cancel := c.clock.WithTimeout(ctx, lostNamesLate)
	defer cancel()
	rightsErr := c.writeRevoked(ctx)
	return errors.Join(rightsErr, c.writeLost(ctx))
}

func (c *endedRightsCopy) writeRevoked(ctx context.Context) error {
	began := c.clock.Now()
	for {
		written, err := c.rights.HandOnEndedRights(ctx, rightsAtOnce, func(ctx context.Context, rights []oauthstore.EndedRight) error {
			ended := make([]ends.End, len(rights))
			for i, right := range rights {
				ended[i] = ends.End{Kind: right.Kind, Record: right.Record, Cause: right.Cause}
			}
			return c.writeAll(ctx, ended)
		})
		if err != nil || written < rightsAtOnce || c.clock.Now().Sub(began) >= rightsLate {
			return err
		}
	}
}

func (c *endedRightsCopy) writeLost(ctx context.Context) error {
	lost, err := c.rights.UnwrittenEnds(ctx)
	if err != nil || len(lost) == 0 {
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
	if err := c.writeAll(ctx, ended); err != nil {
		return err
	}
	return c.rights.EndsWritten(ctx, losses)
}

func (c *endedRightsCopy) writeAll(ctx context.Context, ended []ends.End) error {
	return logindb.InTx(ctx, c.ends.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		return true, c.ends.WriteAll(ctx, tx, ended)
	})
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
