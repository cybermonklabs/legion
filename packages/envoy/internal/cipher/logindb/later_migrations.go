//go:build cipher_test_time_unit

package logindb

import "github.com/sjawhar/envoy/internal/cipher/store"

func init() { migrations.Files = store.LaterMigrations(migrations.Files, "login") }
