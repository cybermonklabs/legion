package core

import "github.com/jackc/pgx/v5"

const localSettingSQL = `select set_config($1, $2, true)`

func QueueLocalSetting(batch *pgx.Batch, name, value string) {
	batch.Queue(localSettingSQL, name, value)
}
