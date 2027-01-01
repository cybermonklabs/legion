package pg

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"
)

const runningMigration = "pg: the running migration"

func logMigrationWarning(log *slog.Logger) pgconn.NoticeHandler {
	return func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		migration, runs := conn.CustomData()[runningMigration].(string)
		if !runs || notice.SeverityUnlocalized != "WARNING" {
			return
		}
		loggerOr(log).Warn("legion: a migration raised a warning", "migration", migration, "warning", notice.Message)
	}
}

func markRunning(conn *pgconn.PgConn, migration string) (ended func()) {
	conn.CustomData()[runningMigration] = migration
	return func() { delete(conn.CustomData(), runningMigration) }
}
