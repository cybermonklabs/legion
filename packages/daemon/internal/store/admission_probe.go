package store

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/jackc/pgx/v5"
)

type ProbeFact struct{}

func probeLateAdmission(ctx context.Context, tx pgx.Tx) {
	var held bool
	var wrote string
	if err := tx.QueryRow(ctx, `select exists (select 1 from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted
			and classid = 1208006 and objid::bigint = (hashtext('admission')::bigint & 4294967295)),
		coalesce((select string_agg(relname, ',' order by relname) from pg_stat_xact_user_tables where n_tup_ins + n_tup_upd + n_tup_del > 0), '')`).Scan(&held, &wrote); err != nil || held || wrote == "" {
		return
	}
	pcs := make([]uintptr, 40)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var via []string
	for {
		frame, more := frames.Next()
		if i := strings.Index(frame.Function, "daemon/internal/"); i >= 0 && !strings.Contains(frame.Function, "platform/pg") {
			via = append(via, frame.Function[i+len("daemon/internal/"):])
		}
		if !more {
			break
		}
	}
	fmt.Fprintf(os.Stderr, "\nLATE-ADMISSION fact=%v tables=%s via=%s\n", ctx.Value(ProbeFact{}), wrote, strings.Join(via, "<"))
}
