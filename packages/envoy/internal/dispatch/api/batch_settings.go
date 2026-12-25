package api

import "github.com/sjawhar/envoy/internal/dispatch/store"

const localSettingSQL = `select set_config($1, $2, true)`

func queueLocalSetting(batch *store.Batch, name, value string) {
	batch.Queue(localSettingSQL, name, value)
}
