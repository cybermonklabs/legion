package main

import (
	"context"
	"fmt"
	"net/url"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

// takeStepSlot reserves the whole step, including ServerTemplate's held connection and the
// seed's pools, before its database work. Only discovery connects before the reservation.
// Two differently spelled endpoints can reach the same server; compare its system identifier.
func takeStepSlot(ctx context.Context, server url.URL, shape, step string) (bool, error) {
	tests := os.Getenv(storetest.DatabaseURLEnv)
	if tests == "" {
		return false, nil
	}
	identity := func(raw, setting string) (string, error) {
		if err := pgdsn.Refusal(setting, raw); err != nil {
			return "", err
		}
		parsed, err := url.Parse(raw)
		if err != nil {
			return "", fmt.Errorf("%s does not parse", setting)
		}
		config, err := pgxpool.ParseConfig(testdb.DatabaseURL(*parsed, "postgres"))
		if err != nil {
			return "", pgdsn.ConnectError(setting, raw, err)
		}
		conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
		if err != nil {
			return "", pgdsn.ConnectError(setting, raw, err)
		}
		defer conn.Close(context.Background())
		var id string
		if err := conn.QueryRow(ctx, "select system_identifier::text from pg_control_system()").Scan(&id); err != nil {
			return "", pgdsn.ConnectError(setting, raw, err)
		}
		return id, nil
	}
	targetID, err := identity(server.String(), "the step's server URL")
	if err == nil {
		var testsID string
		testsID, err = identity(tests, storetest.DatabaseURLEnv)
		if err == nil && testsID != targetID {
			return false, nil
		}
	}
	if err == nil {
		_, err = testdb.TakeProcessSlot(ctx, server.String())
	}
	if err != nil {
		return false, fmt.Errorf("%s %s connection budget wait: %w", shape, step, err)
	}
	return true, nil
}
