package main

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestCommandRefusalsDoNotPrintPastedDatabaseURLs(t *testing.T) {
	t.Parallel()
	const marker = "synthetic_command_password_8275"
	dsn := "postgres://operator:" + marker + "@" + "database.invalid/check"
	for _, row := range []struct {
		name string
		args []string
		flag string
	}{
		{"unknown_command", []string{dsn}, ""},
		{"duration_value", []string{"apply", "--index-build-timeout", dsn}, "index-build-timeout"},
		{"duration_consumes_database_flag", []string{"apply", "--index-build-timeout", "--database-url=" + dsn}, "index-build-timeout"},
		{"unknown_apply_flag", []string{"apply", "--database-ur=" + dsn}, "database-ur"},
		{"url_as_check_flag_name", []string{"check", "-" + dsn}, ""},
		{"malformed_check_flag", []string{"check", "---database-url=" + dsn}, "database-url"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), row.args, &stdout, &stderr); code != 2 {
				t.Fatalf("refusal exit = %d, want 2", code)
			}
			text := stdout.String() + stderr.String()
			for _, private := range []string{marker, "database.invalid", dsn} {
				if strings.Contains(text, private) {
					t.Fatal("the refusal printed part of the pasted database URL")
				}
			}
			if stderr.Len() == 0 || !strings.Contains(stderr.String(), "check") || !strings.Contains(stderr.String(), "apply") {
				t.Error("the refusal did not explain the available commands")
			}
			if row.flag != "" && !strings.Contains(stderr.String(), row.flag) {
				t.Errorf("the refusal did not identify the %s flag", row.flag)
			}
		})
	}
}

func TestCommandHelpKeepsFlagUsage(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"check", "apply"} {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{command, "--help"}, &stdout, &stderr); code != 2 {
				t.Fatalf("help exit = %d, want the existing status 2", code)
			}
			if !strings.Contains(stderr.String(), "database-url") || !strings.Contains(stderr.String(), command) {
				t.Error("help omitted the command or its database flag")
			}
			if command == "apply" && !strings.Contains(stderr.String(), "index-build-timeout") {
				t.Error("apply help omitted its index-build-timeout flag")
			}
		})
	}
}

func TestConnectionRefusalsHideCredentialsAndUnwrapDriverErrors(t *testing.T) {
	t.Parallel()
	const marker = "synthetic_connection_password_8275"
	for _, row := range []struct {
		name, dsn string
	}{
		{"password_repeated_as_host", "postgres://operator:" + marker + "@" + marker + "/check?port=invalid"},
		{"credential_in_query_host", "postgres://database.invalid/check?host=operator%3A" + marker + "&port=invalid"},
	} {
		for _, entry := range []struct {
			name string
			open func(context.Context, string) error
		}{
			{"administrative", func(ctx context.Context, rawURL string) error {
				s, err := openServer(ctx, rawURL)
				if s != nil {
					_ = s.close()
				}
				return err
			}},
			{"scenario", func(ctx context.Context, rawURL string) error {
				parsed, err := url.Parse(rawURL)
				if err != nil {
					return err
				}
				s := &server{url: parsed}
				conn, err := s.connect(ctx, "privacy_probe")
				if conn != nil {
					_ = conn.Close(ctx)
				}
				return err
			}},
		} {
			t.Run(row.name+"/"+entry.name, func(t *testing.T) {
				err := entry.open(t.Context(), row.dsn)
				if err == nil {
					t.Fatal("an invalid database port was accepted")
				}
				if strings.Contains(err.Error(), marker) {
					t.Fatal("the connection refusal printed the synthetic credential")
				}
				var parseErr *pgconn.ParseConfigError
				if !errors.As(err, &parseErr) {
					t.Errorf("the refusal does not unwrap to the driver's parse error: %T", err)
				}
			})
		}
	}
}
