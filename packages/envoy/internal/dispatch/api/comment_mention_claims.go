package api

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const mentionClaimRefresh = model.DeliveryClaimLapse / 3

type mentionClaim struct {
	key       mentionKey
	claimedAt time.Time
}

func (m mentionSend) claim() mentionClaim {
	return mentionClaim{key: m.key(), claimedAt: m.claimed}
}

type mentionClaimState struct {
	claimed time.Time
	unsure  bool
	lost    uint64
	trying  bool
}

func (m *mentionSender) markTrying(key mentionKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state, mine := m.held[key]; mine {
		state.trying = true
		m.held[key] = state
	}
}

func (m *mentionSender) claimKnown(item mentionSend) (_ mentionSend, ok bool) {
	key := item.key()
	m.mu.Lock()
	began := m.held[key]
	m.mu.Unlock()
	if !began.unsure {
		return item, true
	}
	read, err := m.reread(m.ctx, []mentionClaim{item.claim()})
	if err != nil {
		m.log().Error("dispatch: read the claim of a comment mention a lost refresh may have written",
			"comment", item.comment.ID, "target", item.mention.Target, "error", err)
		return item, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.held[key]
	switch {
	case !state.claimed.Equal(item.claimed):
		item.claimed = state.claimed
	case state.lost != began.lost:
	default:
		state.unsure = false
		if len(read) == 1 {
			item.claimed = read[0].claimedAt
			state.claimed = item.claimed
		}
		m.held[key] = state
	}
	return item, true
}

func (m *mentionSender) keepClaims(on clock.Clock) {
	refresh := clock.NewTicker(on, m.claimRefresh, false)
	defer refresh.Stop()
	for {
		select {
		case <-m.lifetime.Done():
			return
		case <-m.stopped:
			return
		case <-refresh.C():
		}
		refresh.Took()
		m.refreshHeldClaims(m.ctx)
		refresh.Next()
	}
}

func (m *mentionSender) refreshHeldClaims(ctx context.Context) {
	m.rereadUnsure(ctx)
	m.mu.Lock()
	queued := make([]mentionClaim, 0, len(m.held))
	snapshot := make(map[mentionKey]time.Time, len(m.held))
	for key, state := range m.held {
		queued = append(queued, mentionClaim{key: key, claimedAt: state.claimed})
		snapshot[key] = state.claimed
	}
	m.mu.Unlock()
	if len(queued) == 0 {
		return
	}
	refreshed, err := m.refresh(ctx, queued)
	if err != nil {
		m.log().Error("dispatch: write the claims of the queued comment mentions again; the claims it named are unknown until read",
			"attempts", len(queued), "error", err)
	}
	m.mu.Lock()
	if err != nil {
		for key, claimed := range snapshot {
			if state, mine := m.held[key]; mine && state.claimed.Equal(claimed) {
				state.unsure = true
				state.lost++
				m.held[key] = state
			}
		}
		m.mu.Unlock()
		m.rereadUnsure(ctx)
		return
	}
	defer m.mu.Unlock()
	for _, claim := range refreshed {
		if state, mine := m.held[claim.key]; mine && state.claimed.Equal(snapshot[claim.key]) {
			state.claimed, state.unsure = claim.claimedAt, false
			m.held[claim.key] = state
		}
	}
}

func (m *mentionSender) rereadUnsure(ctx context.Context) {
	m.mu.Lock()
	var unsure []mentionClaim
	lost := map[mentionKey]uint64{}
	for key, state := range m.held {
		if state.unsure && !state.trying {
			unsure = append(unsure, mentionClaim{key: key, claimedAt: state.claimed})
			lost[key] = state.lost
		}
	}
	m.mu.Unlock()
	if len(unsure) == 0 {
		return
	}
	read, err := m.reread(ctx, unsure)
	if err != nil {
		m.log().Error("dispatch: read the claims of the comment mentions a lost refresh may have written",
			"attempts", len(unsure), "error", err)
		return
	}
	rows := make(map[mentionKey]time.Time, len(read))
	for _, claim := range read {
		rows[claim.key] = claim.claimedAt
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, claim := range unsure {
		state, mine := m.held[claim.key]
		if !mine || !state.unsure || state.trying || !state.claimed.Equal(claim.claimedAt) || state.lost != lost[claim.key] {
			continue
		}
		state.unsure = false
		if row, ok := rows[claim.key]; ok {
			state.claimed = row
		}
		m.held[claim.key] = state
	}
}

func mentionClaimArrays(claims []mentionClaim) (comments, targets []string, attempts []int32, claimed []time.Time) {
	comments = make([]string, len(claims))
	targets = make([]string, len(claims))
	attempts = make([]int32, len(claims))
	claimed = make([]time.Time, len(claims))
	for i, claim := range claims {
		comments[i], targets[i] = claim.key.comment, claim.key.target
		attempts[i], claimed[i] = int32(claim.key.attempt), claim.claimedAt
	}
	return comments, targets, attempts, claimed
}

func (s *server) refreshMentionClaims(ctx context.Context, queued []mentionClaim) ([]mentionClaim, error) {
	comments, targets, attempts, claimed := mentionClaimArrays(queued)
	rows, err := s.deps.Store.Pool.Query(ctx, `
		update comment_deliveries d set claimed_at = now()
		from unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[])
			as queued(comment_id, target, attempt, claimed_at)
		where d.comment_id = queued.comment_id and d.target = queued.target and d.attempt = queued.attempt
		  and d.state = 'pending' and d.claimed_at = queued.claimed_at
		  and `+model.DeliveryClaimLiveSQL("queued.claimed_at")+`
		returning d.comment_id::text, d.target, d.attempt, d.claimed_at
	`, comments, targets, attempts, claimed)
	if err != nil {
		return nil, err
	}
	return collectMentionClaims(rows)
}

func (s *server) rereadMentionClaims(ctx context.Context, unsure []mentionClaim) ([]mentionClaim, error) {
	comments, targets, attempts, claimed := mentionClaimArrays(unsure)
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select d.comment_id::text, d.target, d.attempt, d.claimed_at
		from comment_deliveries d
		join unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[])
			as recorded(comment_id, target, attempt, claim)
			on d.comment_id = recorded.comment_id and d.target = recorded.target and d.attempt = recorded.attempt
		where d.state = 'pending' and `+model.DeliveryClaimSinceSQL("recorded.claim"), comments, targets, attempts, claimed)
	if err != nil {
		return nil, err
	}
	return collectMentionClaims(rows)
}

func collectMentionClaims(rows pgx.Rows) ([]mentionClaim, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mentionClaim, error) {
		var claim mentionClaim
		err := row.Scan(&claim.key.comment, &claim.key.target, &claim.key.attempt, &claim.claimedAt)
		return claim, err
	})
}

func (s *server) releaseMentionClaims(ctx context.Context, held []mentionClaim) error {
	comments, targets, attempts, claimed := mentionClaimArrays(held)
	_, err := s.deps.Store.Pool.Exec(ctx, `
		update comment_deliveries d set claimed_at = null
		from unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[])
			as held(comment_id, target, attempt, claimed_at)
		where d.comment_id = held.comment_id and d.target = held.target and d.attempt = held.attempt
		  and d.state = 'pending' and d.claimed_at = held.claimed_at
	`, comments, targets, attempts, claimed)
	return err
}

func (s *server) claimQueuedMention(ctx context.Context, key mentionKey) (claimed time.Time, ok bool, err error) {
	err = s.deps.Store.Pool.QueryRow(ctx, `
		update comment_deliveries set claimed_at = now()
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and `+model.DeliveryClaimFreeSQL+`
		returning claimed_at
	`, key.comment, key.target, key.attempt).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return claimed, true, nil
}
