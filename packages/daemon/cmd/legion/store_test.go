package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAStoreCommandRefusesMalformedArgumentsWithoutRepeatingThem(t *testing.T) {
	t.Parallel()
	const value = "postgres://fixture-login:fixture%40password@fixture-host.example/fixture-db"
	for _, command := range []string{"precheck", "retire-writer"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			var usages []string
			for _, tc := range []struct {
				name string
				args []string
			}{
				{"positional", []string{"--project", "PROOF", "--postgres-dsn-file", "unused", value}},
				{"positional after a dash", []string{"--project", "PROOF", "--postgres-dsn-file", "unused", "--", value}},
				{"unknown flag", []string{"--project", "PROOF", "--secret=" + value}},
				{"unknown shorthand", []string{"--project", "PROOF", "--postgres-dsn-file", "unused", "-x" + value}},
				{"invalid bool", []string{"--project", "PROOF", "--through-local-proxy=" + value}},
				{"flag with no value", []string{"--project", "PROOF", "--postgres-dsn-file"}},
				{"invalid project", []string{"--project", value, "--postgres-dsn-file", "unused"}},
				{"missing flag", []string{"--project", "PROOF"}},
				{"empty file flag", []string{"--project", "PROOF", "--postgres-dsn-file="}},
				{"missing project", []string{"--postgres-dsn-file", "unused"}},
				{"bad input with help", []string{value, "--help"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var out, stderr bytes.Buffer
					args := append([]string{"legion", "store", command}, tc.args...)
					if code := run(context.Background(), args, &out, &stderr); code != 1 || out.Len() != 0 {
						t.Fatalf("invocation returned %d with %d stdout bytes; want exit 1 and empty stdout", code, out.Len())
					}
					for _, part := range []string{value, "fixture-login", "fixture@password", "fixture%40password", "fixture-host"} {
						if strings.Contains(stderr.String(), part) {
							t.Fatal("usage echoed part of the connection string")
						}
					}
					if !strings.Contains(stderr.String(), "legion store "+command) {
						t.Fatal("usage did not name the command")
					}
					for _, flag := range []string{"--postgres-dsn-file", "--project", "--through-local-proxy"} {
						if !strings.Contains(stderr.String(), flag) {
							t.Errorf("usage did not name %s", flag)
						}
					}
					usages = append(usages, stderr.String())
				})
			}
			if len(slices.Compact(slices.Clone(usages))) != 1 {
				t.Errorf("the usage differs between malformed invocations, so it is not one fixed text: %q", slices.Compact(usages))
			}
		})
	}
}

func TestStorePrecheckMissingFileReportsAJSONFailure(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	args := []string{"legion", "store", "precheck", "--postgres-dsn-file", filepath.Join(t.TempDir(), "missing"), "--project", "PROOF"}
	if code := run(context.Background(), args, &out, &stderr); code != 3 || stderr.Len() != 0 {
		t.Fatalf("missing file returned %d with %d stderr bytes; want exit 3 and empty stderr", code, stderr.Len())
	}
	var result struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not one JSON object: %v", err)
	}
	if result.Status != "unknown" || result.Error != "dsn_file" || bytes.Count(out.Bytes(), []byte{'\n'}) != 1 || !strings.HasSuffix(out.String(), "\n") {
		t.Fatalf("missing file status=%q error=%q; want unknown with dsn_file and one final LF", result.Status, result.Error)
	}
}

func TestAStoreCommandsHelpNeedsNoConfiguration(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"precheck", "retire-writer"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			var helps []string
			for _, args := range [][]string{
				{"store", command, "--help"}, {"store", command, "-h"},
				{"help", "store", command}, {"store", command, "--project", "PROOF", "--help"},
			} {
				var out, stderr bytes.Buffer
				if code := run(context.Background(), append([]string{"legion"}, args...), &out, &stderr); code != 0 || stderr.Len() != 0 {
					t.Fatalf("legion %s returned %d with %d stderr bytes; want exit 0 and empty stderr", strings.Join(args, " "), code, stderr.Len())
				}
				for _, flag := range []string{"--postgres-dsn-file", "--through-local-proxy", "--project"} {
					if !strings.Contains(out.String(), flag) {
						t.Errorf("legion %s did not describe %s", strings.Join(args, " "), flag)
					}
				}
				helps = append(helps, out.String())
			}
			if len(slices.Compact(helps)) != 1 {
				t.Errorf("the forms of help print different texts: %q", helps)
			}
		})
	}
}

func TestStorePrecheckAFileItCannotUseReportsDSNFile(t *testing.T) {
	t.Parallel()
	refused := testport.Refused(t)
	usable := "postgres://fixture-login@" + refused + "/fixture-db?sslmode=disable"
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
	}{
		{"missing", filepath.Join(t.TempDir(), "missing")},
		{"empty", dsnFile(t, "")},
		{"only whitespace", dsnFile(t, " \n\t\r\n ")},
		{"larger than the bound", dsnFile(t, usable+strings.Repeat(" ", storeDSNFileLimit+1-len(usable)))},
		{"a directory", t.TempDir()},
		{"a fifo no writer opens", fifo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantFailure(t, storePrecheck(t, precheckTestSettings(refused), "--postgres-dsn-file", tc.path, "--project", "PROOF"), store.PrecheckErrorDSNFile)
		})
	}
	t.Run("control: a file at the bound", func(t *testing.T) {
		path := dsnFile(t, usable+strings.Repeat(" ", storeDSNFileLimit-len(usable)))
		if got := precheckCode(t, storePrecheck(t, precheckTestSettings(refused), "--postgres-dsn-file", path, "--project", "PROOF")); got == store.PrecheckErrorDSNFile {
			t.Fatalf("a file of exactly the bound, holding a usable DSN, reported %s", got)
		}
	})
}

func TestStorePrecheckADSNItCannotReadReportsDSNInvalidAndNoPartOfIt(t *testing.T) {
	t.Parallel()
	host := testport.Refused(t)
	address, port, err := net.SplitHostPort(host)
	if err != nil {
		t.Fatal(err)
	}
	const secret, login, database = "fixture-secret-7f3a", "fixture-login", "fixture-db"
	usable := "postgres://" + login + ":" + secret + "@" + host + "/" + database + "?sslmode=disable"
	keywords := " port=" + port + " user=" + login + " password='" + secret + "' dbname=" + database + " sslmode=disable"
	for _, tc := range [][]string{
		{"a percent token that is no byte", "postgres://" + login + ":" + secret + "%zz@" + host + "/" + database},
		{"a query value with a second equals sign", usable + "&application_name=a=b"},
		{"an unterminated quote", "host=" + address + " port=" + port + " user=" + login + " password='" + secret + " dbname=" + database},
		{"a keyword with no value sign", "host=" + address + keywords + " " + database},
		{"two hosts in a URL", "postgres://" + login + ":" + secret + "@" + host + "," + host + "/" + database},
		{"two hosts in keywords", "host=" + address + "," + address + keywords},
		{"two hosts in the query", usable + "&host=" + address + "," + address},
		{"no user", "postgres://:" + secret + "@" + host + "/" + database},
		{"no database", "postgres://" + login + ":" + secret + "@" + host},
		{"an empty database", "postgres://" + login + ":" + secret + "@" + host + "/"},
		{"a service", usable + "&service=fixture-service"},
		{"a service file", usable + "&servicefile=/nonexistent/pg_service.conf"},
		{"a password file", usable + "&passfile=/nonexistent/pgpass"},
		{"a host address the command would not use", usable + "&hostaddr=" + address},
		{"a port that is no number", "postgres://" + login + ":" + secret + "@fixture-host.example:" + secret + "/" + database},
		{"no host without the proxy", strings.TrimPrefix(keywords, " port="+port+" ")},
		{"a NUL byte", usable + "\x00"},
		{"two hosts through the proxy", "postgres://" + login + ":" + secret + "@" + host + "," + host + "/" + database, "--through-local-proxy"},
	} {
		t.Run(tc[0], func(t *testing.T) {
			args := append([]string{"--postgres-dsn-file", dsnFile(t, tc[1]), "--project", "PROOF"}, tc[2:]...)
			r := storePrecheck(t, precheckTestSettings(host), args...)
			wantFailure(t, r, store.PrecheckErrorDSNInvalid)
			for _, part := range []string{secret, login, database, host, "fixture-host"} {
				if strings.Contains(r.stdout+r.stderr, part) {
					t.Fatalf("the command printed part of the DSN (%q)", part)
				}
			}
		})
	}
	for _, tc := range [][]string{
		{"control: the URL", usable},
		{"control: keywords", "host=" + address + keywords},
		{"control: no host through the proxy", strings.TrimPrefix(keywords, " port="+port+" "), "--through-local-proxy"},
		{"control: pool and runtime keys the command does not use", usable + "&pool_max_conns=4&application_name=fixture&options=-c%20search_path%3Dpublic"},
	} {
		t.Run(tc[0], func(t *testing.T) {
			args := append([]string{"--postgres-dsn-file", dsnFile(t, tc[1]), "--project", "PROOF"}, tc[2:]...)
			if got := precheckCode(t, storePrecheck(t, precheckTestSettings(host), args...)); got != store.PrecheckErrorConnect {
				t.Fatalf("a readable DSN naming a refused port reported %s, want %s", got, store.PrecheckErrorConnect)
			}
		})
	}
}

func TestStorePrecheckReadsEachSettingOfTheFileAsPgxReadsIt(t *testing.T) {
	t.Parallel()
	for _, dsn := range []string{
		"postgres://fixture-login:fixture-secret@fixture-host.example:6543/fixture-db?sslmode=disable",
		"postgresql://fixture-login:fixture%2Fse%40cret%3A@fixture-host.example/fixture%20db?sslmode=disable",
		"postgres://fixture%2Dlogin:p@[::1]:6543/fixture-db?sslmode=disable",
		"postgres://fixture-login:p@fixture-host.example:/fixture-db?sslmode=require",
		"postgres://fixture-login:p@fixture-host.example/fixture-db?ssl=true",
		"postgres://fixture-login:p@fixture-host.example/fixture-db?sslmode=disable&ssl=true",
		"postgres://fixture-login:p@fixture-host.example/fixture-db?sslmode=verify-full&sslsni=0",
		"postgres://fixture-login:p@ignored-host.example:1/ignored-db?host=fixture-host.example&port=6543&dbname=fixture-db&user=other-login&password=other&sslmode=disable",
		"postgres://  fixture-login  :p@fixture-host.example/fixture-db?sslmode=disable&application_name=%20spaced%20",
		`host=fixture-host.example port=6543 user=fixture-login password='it\'s' dbname=fixture-db sslmode=disable`,
		`host=fixture-host.example user = fixture-login password='a\'b\\c d' database=fixture-db sslmode=allow`,
		`host=fixture-host.example user=fixture-login password=a\ b\\c dbname=fixture-db sslmode=prefer`,
		"  host=fixture-host.example\tuser=fixture-login\npassword=p dbname=fixture-db user='' sslmode=disable  ",
		"host=fixture-host.example user=fixture-login password=p dbname=fixture-db sslmode=verify-full host=other-host.example",
	} {
		t.Run(dsn, func(t *testing.T) {
			want, err := pgconn.ParseConfig(dsn)
			if err != nil {
				t.Fatalf("pgx refuses the fixture: %v", err)
			}
			got, ok := storeConfig(dsn, false, precheckTestSettings(""))
			if !ok {
				t.Fatal("the command refused a DSN pgx reads")
			}
			for name, pair := range map[string][2]any{
				"host": {got.Host, want.Host}, "port": {got.Port, want.Port}, "user": {got.User, want.User},
				"password": {got.Password, want.Password}, "database": {got.Database, want.Database},
				"TLS": {got.TLSConfig == nil, want.TLSConfig == nil},
			} {
				if pair[0] != pair[1] {
					t.Errorf("the command reads %s %v, pgx %v", name, pair[0], pair[1])
				}
			}
			if got.TLSConfig != nil && want.TLSConfig != nil && (got.TLSConfig.ServerName != want.TLSConfig.ServerName || got.TLSConfig.InsecureSkipVerify != want.TLSConfig.InsecureSkipVerify) {
				t.Errorf("the command's TLS checks server %q unverified %t, pgx's %q %t", got.TLSConfig.ServerName, got.TLSConfig.InsecureSkipVerify, want.TLSConfig.ServerName, want.TLSConfig.InsecureSkipVerify)
			}
		})
	}
}

func TestStorePrecheckAClosedPortReportsConnect(t *testing.T) {
	t.Parallel()
	server := precheckDatabase(t)
	wantFailure(t, storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", dsnFile(t, server.dsn(testport.Refused(t))), "--project", "PROOF"), store.PrecheckErrorConnect)
	if reached(t, storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", dsnFile(t, server.dsn(server.addr)), "--project", "PROOF")) != "" {
		t.Fatal("control: the live server's own address did not reach it")
	}
}

func TestStorePrecheckAServerThatNeverAnswersReportsTimeoutWithinTheConnectBound(t *testing.T) {
	t.Parallel()
	server := precheckDatabase(t)
	settings := precheckTestSettings("")
	settings.connect = 300 * time.Millisecond
	began := time.Now()
	r := storePrecheck(t, settings, "--postgres-dsn-file", dsnFile(t, server.dsn(tlstimeouttest.Silent(t))), "--project", "PROOF")
	took := time.Since(began)
	wantFailure(t, r, store.PrecheckErrorTimeout)
	if took < settings.connect || took >= settings.run {
		t.Fatalf("the command gave up after %s, want at least the connect bound %s and less than the run bound %s", took, settings.connect, settings.run)
	}
	if reached(t, storePrecheck(t, settings, "--postgres-dsn-file", dsnFile(t, server.dsn(server.addr)), "--project", "PROOF")) != "" {
		t.Fatal("control: the live server did not answer within the same connect bound")
	}
}

func TestStorePrecheckARefusedLoginReportsPermission(t *testing.T) {
	t.Parallel()
	server := precheckDatabase(t)
	ctx := testwait.Context(t)
	admin := server.connect(t, server.dsn(server.addr))
	role := "precheck_" + randomHex(t)
	if _, err := admin.Exec(ctx, "create role "+role+" login password 'fixture-right-password'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role "+role); err != nil {
			t.Error(err)
		}
	})
	as := func(password string) string {
		u := url.URL{Scheme: "postgres", User: url.UserPassword(role, password), Host: server.addr, Path: "/" + server.database, RawQuery: "sslmode=disable"}
		return u.String()
	}
	precheckAs := func(password string) precheckRun {
		return storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", dsnFile(t, as(password)), "--project", "PROOF")
	}
	if reached(t, precheckAs("fixture-right-password")) != "" {
		t.Fatal("control: the role with its own password did not reach the server")
	}
	direct, err := pgx.Connect(ctx, as("fixture-wrong-password"))
	enforced := err != nil
	if direct != nil {
		_ = direct.Close(ctx)
	}
	wrong := precheckAs("fixture-wrong-password")
	if enforced {
		wantFailure(t, wrong, store.PrecheckErrorPermission)
	} else if reached(t, wrong) != "" {
		t.Fatal("this server takes a wrong password from a direct client, yet the command did not reach it")
	}
	if _, err := admin.Exec(ctx, "alter role "+role+" nologin"); err != nil {
		t.Fatal(err)
	}
	wantFailure(t, precheckAs("fixture-right-password"), store.PrecheckErrorPermission)
}

func TestStorePrecheckThroughTheLocalProxyConnectsOnlyToTheProxy(t *testing.T) {
	t.Parallel()
	server := precheckDatabase(t)
	decoy, decoyAccepts := precheckDecoy(t)
	proxy, proxyAccepts := precheckForwarder(t, server.addr)
	settings := precheckTestSettings(proxy)
	file := dsnFile(t, server.dsn(decoy))
	if reached(t, storePrecheck(t, settings, "--postgres-dsn-file", file, "--project", "PROOF", "--through-local-proxy")) != "" {
		t.Fatal("the command did not reach the server through the proxy")
	}
	if decoyAccepts.Load() != 0 || proxyAccepts.Load() == 0 {
		t.Fatalf("through the proxy the decoy took %d connections and the proxy %d; want none and some", decoyAccepts.Load(), proxyAccepts.Load())
	}
	tls := dsnFile(t, server.dsn(decoy)+"&sslmode=verify-full&sslrootcert=/nonexistent/root.crt&sslnegotiation=direct")
	if reached(t, storePrecheck(t, settings, "--postgres-dsn-file", tls, "--project", "PROOF", "--through-local-proxy")) != "" {
		t.Fatal("the file's TLS settings changed a connection through the proxy")
	}
	if decoyAccepts.Load() != 0 {
		t.Fatalf("through the proxy the decoy took %d connections, want none", decoyAccepts.Load())
	}
	t.Run("control: without the flag the file's endpoint is reached", func(t *testing.T) {
		before := proxyAccepts.Load()
		precheckCode(t, storePrecheck(t, settings, "--postgres-dsn-file", file, "--project", "PROOF"))
		if decoyAccepts.Load() == 0 || proxyAccepts.Load() != before {
			t.Fatalf("without the flag the decoy took %d connections and the proxy %d more; want some and none", decoyAccepts.Load(), proxyAccepts.Load()-before)
		}
	})
	t.Run("control: without the flag the file's TLS settings are read", func(t *testing.T) {
		if got := precheckCode(t, storePrecheck(t, settings, "--postgres-dsn-file", tls, "--project", "PROOF")); got != store.PrecheckErrorDSNInvalid {
			t.Fatalf("a root certificate file that does not exist reported %s, want %s", got, store.PrecheckErrorDSNInvalid)
		}
	})
}

func TestStorePrecheckTheEnvironmentMovesNoConnection(t *testing.T) {
	server := precheckDatabase(t)
	decoy, decoyAccepts := precheckDecoy(t)
	direct, directAccepts := precheckForwarder(t, server.addr)
	proxy, proxyAccepts := precheckForwarder(t, server.addr)
	decoyHost, decoyPort, err := net.SplitHostPort(decoy)
	if err != nil {
		t.Fatal(err)
	}
	services := filepath.Join(t.TempDir(), "pg_service.conf")
	service := "[decoy]\nhost=" + decoyHost + "\nport=" + decoyPort + "\ndbname=" + server.database + "\nuser=" + server.user +
		"\nsslmode=disable\noptions=-c default_transaction_read_only=off\n"
	if err := os.WriteFile(services, []byte(service), 0o600); err != nil {
		t.Fatal(err)
	}
	passwords := dsnFile(t, "*:*:*:*:fixture-env-password\n")
	if err := os.Chmod(passwords, 0o600); err != nil {
		t.Fatal(err)
	}
	directFile := dsnFile(t, server.dsn(direct))
	hostless := "user=" + server.user + " dbname=" + server.database
	if server.password != "" {
		hostless += " password='" + server.password + "'"
	}
	hostlessFile := dsnFile(t, hostless)
	t.Setenv("PGHOST", decoyHost)
	t.Setenv("PGPORT", decoyPort)
	t.Setenv("PGUSER", "fixture-env-user")
	t.Setenv("PGPASSWORD", "fixture-env-password")
	t.Setenv("PGDATABASE", "fixture_env_database")
	t.Setenv("PGPASSFILE", passwords)
	t.Setenv("PGSERVICEFILE", services)
	t.Setenv("PGSERVICE", "decoy")
	t.Setenv("PGOPTIONS", "-c default_transaction_read_only=off")
	t.Setenv("PGSSLMODE", "verify-full")
	t.Setenv("PGSSLROOTCERT", "/nonexistent/root.crt")
	t.Setenv("PGSSLCERTMODE", "require")
	t.Setenv("PGSSLNEGOTIATION", "direct")
	t.Setenv("PGTARGETSESSIONATTRS", "standby")
	t.Setenv("PGCONNECT_TIMEOUT", "not-a-number")
	t.Setenv("PGCHANNELBINDING", "require")
	t.Setenv("PGREQUIREAUTH", "gss")
	t.Setenv("PGMINPROTOCOLVERSION", "latest")
	t.Setenv("PGAPPNAME", "fixture-env-application")

	if reached(t, storePrecheck(t, precheckTestSettings(proxy), "--postgres-dsn-file", directFile, "--project", "PROOF")) != "" {
		t.Fatal("under a hostile environment the command did not reach the endpoint its file names")
	}
	if directAccepts.Load() == 0 || decoyAccepts.Load() != 0 || proxyAccepts.Load() != 0 {
		t.Fatalf("the file's endpoint took %d connections, the decoy %d and the proxy %d; want some, none and none", directAccepts.Load(), decoyAccepts.Load(), proxyAccepts.Load())
	}
	if reached(t, storePrecheck(t, precheckTestSettings(proxy), "--postgres-dsn-file", hostlessFile, "--project", "PROOF", "--through-local-proxy")) != "" {
		t.Fatal("under a hostile environment the command did not reach the server through the proxy")
	}
	if proxyAccepts.Load() == 0 || decoyAccepts.Load() != 0 {
		t.Fatalf("through the proxy the proxy took %d connections and the decoy %d; want some and none", proxyAccepts.Load(), decoyAccepts.Load())
	}
	tx := openedPrecheck(t, server.dsn(direct))
	if got := show(t, tx, "default_transaction_read_only"); got != "on" {
		t.Fatalf("under PGOPTIONS the precheck's session reads default_transaction_read_only = %q, want on", got)
	}
	t.Run("control: a plain pgx client goes where the environment says", func(t *testing.T) {
		t.Setenv("PGSSLROOTCERT", "")
		t.Setenv("PGCONNECT_TIMEOUT", "")
		ctx := testwait.Context(t)
		conn, err := pgx.Connect(ctx, hostless)
		if err == nil {
			_ = conn.Close(ctx)
		}
		if decoyAccepts.Load() == 0 {
			t.Fatal("a plain client of the host-less file did not reach the decoy the environment names, so the environment tests nothing")
		}
		if conn, err := pgx.Connect(ctx, server.dsn(direct)); err == nil {
			_ = conn.Close(ctx)
			t.Fatal("a plain client of the file connected under the hostile environment, so the environment tests nothing")
		}
	})
	t.Run("a service file the environment names and nobody can read fails closed", func(t *testing.T) {
		before := decoyAccepts.Load()
		directBefore := directAccepts.Load()
		t.Setenv("PGSERVICEFILE", filepath.Join(t.TempDir(), "missing"))
		wantFailure(t, storePrecheck(t, precheckTestSettings(proxy), "--postgres-dsn-file", directFile, "--project", "PROOF"), store.PrecheckErrorDSNInvalid)
		if decoyAccepts.Load() != before || directAccepts.Load() != directBefore {
			t.Fatal("the command connected though it could not read the configuration the environment names")
		}
	})
}

func TestStorePrecheckTheTransactionItOpensIsReadOnlyAndBounded(t *testing.T) {
	t.Parallel()
	server := precheckDatabase(t)
	ctx := testwait.Context(t)
	admin := server.connect(t, server.dsn(server.addr))
	for _, statement := range []string{
		"alter database " + server.database + " set default_transaction_read_only = on",
		"create table precheck_locked (id int)",
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	overriding := server.dsn(server.addr) + "&DefaULT_Transaction_Read_Only=off&options=" +
		strings.NewReplacer(" ", "%20", "=", "%3D").Replace("-c default_transaction_read_only=off -c lock_timeout=0 -c statement_timeout=0 -c idle_in_transaction_session_timeout=0")
	address, port, err := net.SplitHostPort(server.addr)
	if err != nil {
		t.Fatal(err)
	}
	keywords := "host=" + address + " port=" + port + " user=" + server.user +
		" dbname=" + server.database + " sslmode=disable options='-c default_transaction_read_only=off -c lock_timeout=0'"
	if server.password != "" {
		keywords += " password='" + server.password + "'"
	}
	bounds := []string{"lock_timeout", "statement_timeout", "idle_in_transaction_session_timeout"}
	t.Run("control: the file's settings reach a plain client", func(t *testing.T) {
		for dsn, want := range map[string]string{server.dsn(server.addr): "on", overriding: "off", keywords: "off"} {
			conn := server.connect(t, dsn)
			var got string
			if err := conn.QueryRow(ctx, "show default_transaction_read_only").Scan(&got); err != nil || got != want {
				t.Fatalf("a plain client reads default_transaction_read_only = %q (%v), want %q", got, err, want)
			}
		}
		conn := server.connect(t, overriding)
		for _, bound := range bounds {
			var got string
			if err := conn.QueryRow(ctx, "show "+bound).Scan(&got); err != nil || got != "0" {
				t.Fatalf("a plain client of the overriding file reads %s = %q (%v), want 0", bound, got, err)
			}
		}
	})
	for name, dsn := range map[string]string{"the plain URL": server.dsn(server.addr), "the overriding URL": overriding, "keywords": keywords} {
		t.Run(name, func(t *testing.T) {
			tx := openedPrecheck(t, dsn)
			for setting, want := range map[string]string{"default_transaction_read_only": "on", "transaction_read_only": "on", "transaction_isolation": "repeatable read"} {
				if got := show(t, tx, setting); got != want {
					t.Errorf("the precheck's transaction reads %s = %q, want %q", setting, got, want)
				}
			}
			for _, bound := range bounds {
				if got := show(t, tx, bound); got == "0" || got == "" {
					t.Errorf("the precheck's session reads %s = %q, want a bound", bound, got)
				}
			}
			_, err := tx.Exec(ctx, "create table precheck_written (id int)")
			if code := sqlState(err); code != "25006" {
				t.Fatalf("a write in the precheck's transaction answered %v (SQLSTATE %q), want SQLSTATE 25006", err, code)
			}
		})
	}
	t.Run("a lock a migration holds ends a read at the lock bound", func(t *testing.T) {
		holder := server.connect(t, server.dsn(server.addr))
		held, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = held.Rollback(context.Background()) })
		if _, err := held.Exec(ctx, "set local default_transaction_read_only = off"); err != nil {
			t.Fatal(err)
		}
		if _, err := held.Exec(ctx, "lock table precheck_locked in access exclusive mode"); err != nil {
			t.Fatal(err)
		}
		tx := openedPrecheck(t, server.dsn(server.addr))
		var rows int
		err = tx.QueryRow(ctx, "select count(*) from precheck_locked").Scan(&rows)
		if code := sqlState(err); code != "55P03" {
			t.Fatalf("a read of a table another session holds answered %v (SQLSTATE %q), want SQLSTATE 55P03", err, code)
		}
	})
}

func TestStorePrecheckAMigratedStoreOfTheProjectIsCleanAndAnotherProjectsHoldRefuses(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testpg.Clone(t, "legion_cmd_precheck")
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.RecordWorkflowBoot(ctx, "PROOF", time.Now(), func(context.Context, pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	file := dsnFile(t, dsn)
	r := storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", file, "--project", "PROOF")
	if want := precheckOf(t, st, "PROOF"); r.code != 0 || r.stderr != "" || r.stdout != want {
		t.Fatalf("a migrated store with a boot of its project = exit %d, stdout %q, stderr %q; want exit 0 and %q", r.code, r.stdout, r.stderr, want)
	}
	if status := decodePrecheck(t, r.stdout).Status; status != store.UpgradeClean {
		t.Fatalf("a migrated store with a boot of its project reads %s, want %s", status, store.UpgradeClean)
	}
	hold, err := st.TakeProject(ctx, "OTHER", store.ProjectLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	r = storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", file, "--project", "PROOF")
	if want := precheckOf(t, st, "PROOF"); r.code != 2 || r.stderr != "" || r.stdout != want {
		t.Fatalf("a store another project's daemon holds = exit %d, stdout %q, stderr %q; want exit 2 and %q", r.code, r.stdout, r.stderr, want)
	}
	if status := decodePrecheck(t, r.stdout).Status; status != store.UpgradeRefused {
		t.Fatalf("a store another project's daemon holds reads %s, want %s", status, store.UpgradeRefused)
	}
}

const writerRetirementsSchema = `create table if not exists writer_retirements (
	project text not null,
	fenced_epoch bigint not null,
	retired_at timestamptz not null,
	primary key (project, fenced_epoch))`

func TestStoreRetireWriterPrintsNoPartOfItsDSNOnAnyPath(t *testing.T) {
	t.Parallel()
	host := testport.Refused(t)
	const secret, login, database = "fixture-secret-9c2b", "fixture-login", "fixture-db"
	usable := "postgres://" + login + ":" + secret + "@" + host + "/" + database + "?sslmode=disable"
	for name, tc := range map[string]struct {
		file string
		want string
	}{
		"a file that is not there": {file: filepath.Join(t.TempDir(), "missing"), want: store.PrecheckErrorDSNFile},
		"a DSN that names no database": {file: dsnFile(t, "postgres://"+login+":"+secret+"@"+host),
			want: store.PrecheckErrorDSNInvalid},
		"a DSN that names a password file": {file: dsnFile(t, usable+"&passfile=/nonexistent/pgpass"),
			want: store.PrecheckErrorDSNInvalid},
		"a port nothing answers": {file: dsnFile(t, usable), want: store.PrecheckErrorConnect},
	} {
		t.Run(name, func(t *testing.T) {
			r := storeRetireWriter(t, precheckTestSettings(host), "--postgres-dsn-file", tc.file, "--project", "OTHER")
			retirement := retirementOf(t, r)
			if retirement.Status != store.UpgradeUnknown || retirement.Error == nil || *retirement.Error != tc.want ||
				retirement.Project != "OTHER" || retirement.FencedEpoch != 0 {
				t.Fatalf("%s = %+v; want unknown for %s with no epoch", name, retirement, tc.want)
			}
			for _, part := range []string{secret, login, database, host} {
				if strings.Contains(r.stdout+r.stderr, part) {
					t.Fatalf("the command printed part of the DSN (%q)", part)
				}
			}
		})
	}
}

func TestStoreRetireWriterFencesAStoppedProjectAndRefusesALiveOne(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testpg.Clone(t, "legion_cmd_retire")
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.RecordWorkflowBoot(ctx, "PROOF", time.Now(), func(context.Context, pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		writerRetirementsSchema,
		`insert into daemon_boot (project, started_at, stopped_at) values ('OTHER', now(), now())`,
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	file := dsnFile(t, dsn)
	settings := precheckTestSettings("")
	precheck := func(where string, want string) {
		t.Helper()
		r := storePrecheck(t, settings, "--postgres-dsn-file", file, "--project", "PROOF")
		if status := decodePrecheck(t, r.stdout).Status; status != want {
			t.Fatalf("%s the precheck of PROOF reads %s; want %s", where, status, want)
		}
	}
	retire := func() store.UpgradeRetirement {
		t.Helper()
		return retirementOf(t, storeRetireWriter(t, settings, "--postgres-dsn-file", file, "--project", "OTHER"))
	}
	precheck("while another project's stopped boot stands", store.UpgradeUnknown)

	hold, err := st.TakeProject(ctx, "OTHER", store.ProjectLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refused := retire()
	if refused.Status != store.UpgradeRefused || refused.Condition == "" || refused.FencedEpoch != 0 {
		t.Fatalf("while OTHER holds its key the retirement is %+v; want refused with no epoch", refused)
	}
	var rows int64
	if err := st.Pool().QueryRow(ctx, "select count(*) from writer_retirements").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the refused retirement left %d rows (%v); want none", rows, err)
	}
	if err := hold.Release(ctx); err != nil {
		t.Fatal(err)
	}

	retired := retire()
	if retired.Status != store.WriterRetired || retired.FencedEpoch != 1 || retired.Condition != "" || retired.Error != nil {
		t.Fatalf("control: once OTHER holds nothing the retirement is %+v; want retired at epoch 1", retired)
	}
	precheck("once that project's writer is retired", store.UpgradeClean)
}

func precheckTestSettings(proxy string) storeSettings {
	return storeSettings{proxy: proxy, connect: 10 * time.Second, run: 45 * time.Second}
}

type precheckRun struct {
	code           int
	stdout, stderr string
}

func storeRun(t *testing.T, settings storeSettings, command string, args ...string) precheckRun {
	t.Helper()
	var out, errb bytes.Buffer
	root := &cobra.Command{Use: "legion", SilenceUsage: true, SilenceErrors: true}
	root.SetOut(&out)
	root.SetErr(&errb)
	root.AddCommand(storeCommand(&out, settings))
	code := clicmd.Execute(testwait.Context(t), root, append([]string{"store", command}, args...))
	return precheckRun{code: code, stdout: out.String(), stderr: errb.String()}
}

func storePrecheck(t *testing.T, settings storeSettings, args ...string) precheckRun {
	t.Helper()
	return storeRun(t, settings, "precheck", args...)
}

func storeRetireWriter(t *testing.T, settings storeSettings, args ...string) precheckRun {
	t.Helper()
	return storeRun(t, settings, "retire-writer", args...)
}

func retirementOf(t *testing.T, r precheckRun) store.UpgradeRetirement {
	t.Helper()
	if r.stderr != "" {
		t.Fatalf("a valid invocation wrote %q on stderr, want nothing", r.stderr)
	}
	var result store.UpgradeRetirement
	if err := json.Unmarshal([]byte(r.stdout), &result); err != nil || strings.Count(r.stdout, "\n") != 1 || !strings.HasSuffix(r.stdout, "\n") {
		t.Fatalf("stdout is not one JSON object and one LF (%v): %q", err, r.stdout)
	}
	want := map[string]int{store.WriterRetired: 0, store.UpgradeRefused: 2, store.UpgradeUnknown: 3}
	if exit, known := want[result.Status]; !known || exit != r.code {
		t.Fatalf("status %q exited %d", result.Status, r.code)
	}
	return result
}

func dsnFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "postgres-dsn")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func decodePrecheck(t *testing.T, stdout string) store.UpgradePrecheck {
	t.Helper()
	var result store.UpgradePrecheck
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || strings.Count(stdout, "\n") != 1 || !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("stdout is not one JSON object and one LF (%v): %q", err, stdout)
	}
	return result
}

func precheckCode(t *testing.T, r precheckRun) string {
	t.Helper()
	if r.stderr != "" {
		t.Fatalf("a valid invocation wrote %q on stderr, want nothing", r.stderr)
	}
	result := decodePrecheck(t, r.stdout)
	want := map[string]int{store.UpgradeClean: 0, store.UpgradeRefused: 2, store.UpgradeUnknown: 3}
	if exit, known := want[result.Status]; !known || exit != r.code {
		t.Fatalf("status %q exited %d", result.Status, r.code)
	}
	if result.Error == nil {
		return ""
	}
	return *result.Error
}

func wantFailure(t *testing.T, r precheckRun, failure string) {
	t.Helper()
	if got := precheckCode(t, r); got != failure {
		t.Fatalf("the command reported %q, want %q", got, failure)
	}
	want, err := json.Marshal(store.UpgradePrecheckFailure(failure))
	if err != nil {
		t.Fatal(err)
	}
	if r.stdout != string(want)+"\n" {
		t.Fatalf("stdout %q, want the failure before any check %q", r.stdout, want)
	}
}

func reached(t *testing.T, r precheckRun) string {
	t.Helper()
	got := precheckCode(t, r)
	switch got {
	case store.PrecheckErrorDSNFile, store.PrecheckErrorDSNInvalid, store.PrecheckErrorConnect, store.PrecheckErrorPermission, store.PrecheckErrorTimeout:
		return got
	}
	return ""
}

type precheckServer struct {
	addr, user, password, database string
}

func precheckDatabase(t *testing.T) precheckServer {
	t.Helper()
	parsed, err := url.Parse(testdb.PlainDatabase(t, "legion_cmd_precheck"))
	if err != nil {
		t.Fatal(err)
	}
	password, _ := parsed.User.Password()
	return precheckServer{addr: parsed.Host, user: parsed.User.Username(), password: password, database: strings.TrimPrefix(parsed.Path, "/")}
}

func (s precheckServer) dsn(addr string) string {
	user := url.User(s.user)
	if s.password != "" {
		user = url.UserPassword(s.user, s.password)
	}
	u := url.URL{Scheme: "postgres", User: user, Host: addr, Path: "/" + s.database, RawQuery: "sslmode=disable"}
	return u.String()
}

func (s precheckServer) connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func openedPrecheck(t *testing.T, dsn string) pgx.Tx {
	t.Helper()
	config, ok := storeConfig(dsn, false, precheckTestSettings(""))
	if !ok {
		t.Fatal("the command refused a usable DSN")
	}
	tx, end, code := openPrecheck(testwait.Context(t), config)
	if code != "" {
		t.Fatalf("open the precheck's transaction: %s", code)
	}
	t.Cleanup(end)
	return tx
}

func show(t *testing.T, tx pgx.Tx, setting string) string {
	t.Helper()
	var value string
	if err := tx.QueryRow(testwait.Context(t), "show "+setting).Scan(&value); err != nil {
		t.Fatalf("show %s: %v", setting, err)
	}
	return value
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func precheckOf(t *testing.T, st *store.Store, project string) string {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	out, err := json.Marshal(store.PrecheckUpgrade(ctx, tx, project))
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + "\n"
}

func randomHex(t *testing.T) string {
	t.Helper()
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

func precheckDecoy(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	accepts := new(atomic.Int64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return listener.Addr().String(), accepts
}

func precheckForwarder(t *testing.T, target string) (string, *atomic.Int64) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	accepts := new(atomic.Int64)
	var (
		mu    sync.Mutex
		conns []net.Conn
		relay sync.WaitGroup
	)
	keep := func(c net.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if conns == nil {
			_ = c.Close()
			return false
		}
		conns = append(conns, c)
		return true
	}
	conns = []net.Conn{}
	relay.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			if !keep(client) {
				return
			}
			relay.Go(func() {
				upstream, err := net.Dial("tcp", target)
				if err != nil || !keep(upstream) {
					_ = client.Close()
					return
				}
				go func() {
					_, _ = io.Copy(upstream, client)
					_ = upstream.Close()
				}()
				_, _ = io.Copy(client, upstream)
				_ = client.Close()
			})
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		conns = nil
		mu.Unlock()
		relay.Wait()
	})
	return listener.Addr().String(), accepts
}
