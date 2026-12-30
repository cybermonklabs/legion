//go:build testhooks

package apitest

import (
	"context"
)

func (r *CrossRankRig) Written() string {
	r.T.Helper()
	var state string
	if err := r.Db.Pool.QueryRow(context.Background(), `select jsonb_build_object(
		'issues', (select jsonb_agg(jsonb_build_array(key, rank, last_seq) order by key) from issues),
		'events', (select count(*) from events))::text`).Scan(&state); err != nil {
		r.T.Fatal(err)
	}
	return state
}
