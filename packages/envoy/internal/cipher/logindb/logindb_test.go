package logindb_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const setting = "EXAMPLE_LOGIN_DATABASE_URL"

func TestTheTablesStandInTheOneSchemaOfTheAddress(t *testing.T) {
	t.Parallel()
	server, err := url.Parse(storetest.DatabaseURL(t))
	require.NoError(t, err)
	at := func(searchPath string) string {
		address := *server
		query := address.Query()
		query.Del("search_path")
		if searchPath != "" {
			query.Set("search_path", searchPath)
		}
		address.RawQuery = query.Encode()
		return address.String()
	}

	for _, row := range []struct {
		searchPath, schema string
		made               []string
	}{
		{"example_login", "example_login", []string{"example_login"}},
		{"", "public", []string{"example_login", "public"}},
	} {
		st, schema, err := logindb.Open(t.Context(), setting, at(row.searchPath), time.Minute)
		require.NoError(t, err)
		defer st.Close()
		require.Equal(t, row.schema, schema)
		_, err = st.Pool.Exec(t.Context(), `create schema if not exists `+schema)
		require.NoError(t, err)
		require.NoError(t, logindb.Migrate(t.Context(), st))
		var made []string
		require.NoError(t, st.Pool.QueryRow(t.Context(), `select array_agg(schemaname::text order by schemaname) from pg_tables where tablename = 'connection_label_key'`).Scan(&made))
		require.Equal(t, row.made, made, "the schemas with the login's tables after a start with the search_path %q", row.searchPath)
	}
	for _, searchPath := range []string{"one,two", `"$user", public`} {
		_, _, err := logindb.Open(t.Context(), setting, at(searchPath), time.Minute)
		require.ErrorContains(t, err, setting, "the search_path %q", searchPath)
	}
}

func TestOpenAsksNothingOfTheDatabase(t *testing.T) {
	t.Parallel()
	st, schema, err := logindb.Open(t.Context(), setting, "postgres://login:example-password@127.0.0.1:1/login?search_path=login", time.Minute)
	require.NoError(t, err)
	defer st.Close()
	require.Equal(t, "login", schema)

	_, _, err = logindb.Open(t.Context(), setting, "postgres://login:example-password@127.0.0.1:port/login", time.Minute)
	require.ErrorContains(t, err, setting)
	require.NotContains(t, err.Error(), "example-password")
}
