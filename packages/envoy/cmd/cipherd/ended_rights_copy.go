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

// A copying begins every copyEvery. One that hangs is given up after copyLate, so that an end that the next one
// copies still has its connections cut within ten seconds.
const (
	copyEvery = time.Second
	copyLate  = 2 * time.Second

	rightsAtOnce = 10_000
	rightsLate   = copyLate / 4
)

// endedRightsCopy copies the ends that stand in the broker's own database into the login's, where the looks of each
// program read them (natslogin.Cut).
type endedRightsCopy struct {
	rights  *oauthstore.Store
	ends    ends.Store
	clock   clock.Clock
	failing bool
}

// openEndedRightsCopy opens a connection of the copying's own, which close ends. A portion of rights stays locked over
// one of the broker's pool until its rows stand, and where the login has no other database they would be written over
// that same pool.
func openEndedRightsCopy(login *natslogin.Login, rights *oauthstore.Store) (*endedRightsCopy, error) {
	pool, err := login.Database.OpenPool("the copying of ended rights", 1, func(context.Context, *pgx.Conn) error { return nil })
	if err != nil {
		return nil, err
	}
	return &endedRightsCopy{rights: rights, ends: ends.Store{Pool: pool, Schema: login.Database.Schema}, clock: clock.Real()}, nil
}

func (c *endedRightsCopy) close() { c.ends.Pool.Close() }

// run copies every copyEvery until ctx ends, from the moment at which ready says that the login's tables are there.
// After a failure it waits that long too, so that another broker gets the rights that this one held until then.
func (c *endedRightsCopy) run(ctx context.Context, ready <-chan struct{}) {
	select {
	case <-ready:
	case <-ctx.Done():
		return
	}
	for {
		next := c.clock.Now().Add(copyEvery)
		err := c.copyEnds(ctx)
		if ctx.Err() != nil {
			return
		}
		c.logEnded(err)
		if err != nil {
			next = c.clock.Now().Add(copyEvery)
		}
		if c.clock.Sleep(ctx, next.Sub(c.clock.Now())) != nil {
			return
		}
	}
}

// copyEnds notes that the copying is done only where nothing failed and no right waits. It asks the login's database
// before it takes a right: a process that gets no answer there would hold the rights back from the other brokers.
func (c *endedRightsCopy) copyEnds(ctx context.Context) error {
	ctx, cancel := c.clock.WithTimeout(ctx, copyLate)
	defer cancel()
	if _, _, err := c.ends.LastLook(ctx, ends.PartCopy); err != nil {
		return err
	}
	waits, err := c.writeEnded(ctx)
	if err != nil || waits {
		return err
	}
	return c.ends.Looked(ctx, ends.PartCopy)
}

// writeEnded writes the end of each token that a loss of access ended and of each right that was revoked.
// It forgets them only after that, so a process that stops in between leaves them to the next copying, and a
// row that stands two times does no harm. Of a large backlog of rights it writes the newest first, in
// portions that each stay written, and leaves to the next copyings what does not fit into rightsLate.
func (c *endedRightsCopy) writeEnded(ctx context.Context) (waits bool, err error) {
	waits, rightsErr := c.writeRevoked(ctx)
	return waits, errors.Join(rightsErr, c.writeLost(ctx))
}

// writeRevoked answers whether a right that was there when it began still waits: another broker holds it, or rightsLate
// was over first. One that ended since does not count: where rights end all the time, no copying would be done.
func (c *endedRightsCopy) writeRevoked(ctx context.Context) (waits bool, err error) {
	began := c.clock.Now()
	newest, err := c.rights.NewestEndedRight(ctx)
	if err != nil {
		return false, err
	}
	for {
		written, err := c.rights.HandOnEndedRights(ctx, rightsAtOnce, func(ctx context.Context, rights []oauthstore.EndedRight) error {
			ended := make([]ends.End, len(rights))
			for i, right := range rights {
				ended[i] = ends.End{Kind: right.Kind, Record: right.Record, Cause: right.Cause}
			}
			return c.writeAll(ctx, ended)
		})
		if err != nil {
			return false, err
		}
		if written < rightsAtOnce || c.clock.Now().Sub(began) >= rightsLate {
			return c.rights.EndedRightWaits(ctx, newest)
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
