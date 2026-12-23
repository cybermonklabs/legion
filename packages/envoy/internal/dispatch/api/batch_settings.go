package api

import "github.com/jackc/pgx/v5"

const localSettingSQL = `select set_config($1, $2, true)`

func queueLocalSetting(batch *pgx.Batch, name, value string) {
	batch.Queue(localSettingSQL, name, value)
}
