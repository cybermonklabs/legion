package bus

import (
	"context"
	"fmt"
	"math"
	"time"
)

func (p *PrivateProjects) open(ctx context.Context) error {
	conn := p.client.ConnectedConn()
	if conn == nil {
		return ErrReconnecting
	}
	if wait := CopiedBucketGrantWait(conn, PrivateProjectsBucket); wait > 0 {
		return fmt.Errorf("KV_%s: %w: asks again in %s, when the backoff after the refusal of its open ends (%w)",
			PrivateProjectsBucket, ErrPublishDenied, wait.Round(time.Second), ErrCopiedBucketGrantBackoff)
	}
	if p.kv.Conn() != conn {
		kv, err := OpenKeyValue(ctx, conn, p.client.JS(), PrivateProjectsBucket)
		if err != nil {
			return fmt.Errorf("open KV bucket %s: %w", PrivateProjectsBucket, err)
		}
		p.kv = kv
	}
	return nil
}

// MayWrite checks the publish grant without changing the list. No real subject revision
// can equal the reserved maximum sequence used by this conditional update.
func (p *PrivateProjects) MayWrite(ctx context.Context) error {
	if err := p.mu.lock(ctx); err != nil {
		return err
	}
	defer p.mu.unlock()
	if err := p.open(ctx); err != nil {
		return err
	}
	_, err := refusedByContext(p.client, ctx, p.kv.keySubjects(PrivateProjectsSyncedKey), func(sends context.Context) (uint64, error) {
		return p.kv.UpdateWithin(sends, PrivateProjectsSyncedKey, nil, math.MaxUint64)
	})
	if IsCASConflict(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("private-projects write probe unexpectedly matched its reserved sequence")
}
