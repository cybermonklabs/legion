package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

func TestTheProgramEndsWithACodeAndOneLineThatSaysWhy(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		args []string
		code int
		says string
	}{
		"no settings":           {nil, 1, "ENVOY_LOGIN_MODE"},
		"an unknown command":    {[]string{"judge"}, 2, "the command migrate alone"},
		"an address after it":   {[]string{"migrate", "postgres://login:example-password@db.example/login"}, 2, "takes no argument"},
		"an unknown flag":       {[]string{"--port=1"}, 2, "flag provided but not defined"},
		"no database to change": {[]string{"migrate"}, 1, config.NATSLoginDatabaseVariable},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), row.args, func(string) string { return "" }, &stdout, &stderr)
		require.Equal(t, row.code, code, name)
		require.Contains(t, stderr.String(), row.says, name)
		require.Equal(t, 1, strings.Count(stderr.String(), "\n"), "%s: the lines of the log: %s", name, &stderr)
		require.NotContains(t, stderr.String(), "example-password", name)
		require.Empty(t, stdout.String(), name)
	}
}

func TestHelpNamesTheCommandAndItsSetting(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Zero(t, run(t.Context(), []string{"--help"}, func(string) string { return "" }, &stdout, &stderr))
	require.Contains(t, stdout.String(), "envoy-login migrate")
	require.Contains(t, stdout.String(), config.NATSLoginDatabaseVariable)
	require.Empty(t, stderr.String())
}
