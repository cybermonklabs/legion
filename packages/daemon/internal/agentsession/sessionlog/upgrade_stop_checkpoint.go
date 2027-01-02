package sessionlog

import (
	"context"
	"encoding/base64"
	"fmt"

	"github.com/google/uuid"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func rewriteLegacyCheckpoints(ctx context.Context, tx pg.Tx) error {
	type checkpoint struct {
		id      uuid.UUID
		seq     int64
		version int
		state   []byte
	}
	var after uuid.UUID
	var seq int64
	for {
		rows, err := tx.Query(ctx, pg.Read(`select session_id, seq, coalesce((body ->> 'core_state_version')::int,0),
			decode(coalesce(body ->> 'core_state',''),'base64') from public.events
			where kind = 'checkpoint' and (session_id, seq) > ($1, $2) order by session_id, seq limit 256`, after, seq))
		if err != nil {
			return err
		}
		var page []checkpoint
		for rows.Next() {
			var cp checkpoint
			if err := rows.Scan(&cp.id, &cp.seq, &cp.version, &cp.state); err != nil {
				rows.Close()
				return err
			}
			page = append(page, cp)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, cp := range page {
			buf, err := transcodeLegacyCore(cp.version, cp.state)
			if err != nil {
				return fmt.Errorf("checkpoint %s/%d: %w", cp.id, cp.seq, err)
			}
			if _, err := tx.Exec(ctx, pg.Write(`update public.events set body = body ||
				jsonb_build_object('core_state', $3::text, 'core_state_version', $4::int) where session_id = $1 and seq = $2`,
				cp.id, cp.seq, base64.StdEncoding.EncodeToString(buf), core.StateVersion)); err != nil {
				return err
			}
			after, seq = cp.id, cp.seq
		}
	}
}
