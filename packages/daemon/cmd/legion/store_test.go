package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/url"
	"os"
	"os/user"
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
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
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
			wantFailure(t, storePrecheck(t, precheckTestSettings(refused), "--postgres-dsn-file", tc.path, "--project", "PROOF"), "dsn_file")
		})
	}
	t.Run("control: a file at the bound", func(t *testing.T) {
		path := dsnFile(t, usable+strings.Repeat(" ", storeDSNFileLimit-len(usable)))
		if got := precheckCode(t, storePrecheck(t, precheckTestSettings(refused), "--postgres-dsn-file", path, "--project", "PROOF")); got == "dsn_file" {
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
			wantFailure(t, r, "dsn_invalid")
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
			if got := precheckCode(t, storePrecheck(t, precheckTestSettings(host), args...)); got != "connect" {
				t.Fatalf("a readable DSN naming a refused port reported %s, want connect", got)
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

func TestStorePrecheckReadsGeneratedDSNsAsPgxReadsThem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var set []string
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "PG") {
			set = append(set, name)
		}
	}
	fixtureenv.Unset(t, set...)
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := pgconn.ParseConfig("user=fixture-login dbname=fixture-db")
	if err != nil {
		t.Fatal(err)
	}
	tally := map[string]int{}
	var disagreements []string
	dsns := generatedDSNs()
	for _, dsn := range dsns {
		verdict, disagreement := precheckDSNVerdict(dsn, account.Username, defaults.Host)
		tally[verdict]++
		if disagreement != "" {
			disagreements = append(disagreements, fmt.Sprintf("%q: %s", dsn, disagreement))
		}
	}
	t.Logf("verdicts: %v", tally)
	for _, verdict := range []string{"both read", "both refuse", "refused: several hosts", "refused: no user", "refused: no database",
		"refused: no host", "refused: hostaddr", "refused: passfile", "both read: socket directory", "both read: percent-encoded", "both read: escaped keyword value"} {
		if tally[verdict] == 0 {
			t.Errorf("UNKNOWN: no generated DSN reached the verdict %q, so the comparison never looked at that kind", verdict)
		}
	}
	if len(disagreements) > 0 {
		t.Errorf("%d of %d generated DSNs are read otherwise than pgx reads them; the first:\n%s",
			len(disagreements), len(dsns), strings.Join(disagreements[:min(40, len(disagreements))], "\n"))
	}
}

func precheckDSNVerdict(dsn, account, defaultHost string) (verdict, disagreement string) {
	parsed, wantErr := pgx.ParseConfig(dsn)
	var want *pgconn.Config
	if wantErr == nil {
		want = &parsed.Config
	}
	got, read := storeConfig(dsn, false, precheckTestSettings(""))
	switch {
	case wantErr != nil && !read:
		return "both refuse", ""
	case wantErr != nil:
		return "pgx refuses", "pgx refuses it (" + wantErr.Error() + ") and the command reads it"
	case !read:
		_, hostaddr := want.RuntimeParams["hostaddr"]
		switch {
		case pgxHostEntries(want) > 1:
			return "refused: several hosts", ""
		case want.User == "" || want.User == account:
			return "refused: no user", ""
		case want.Database == "":
			return "refused: no database", ""
		case want.Host == defaultHost:
			return "refused: no host", ""
		case hostaddr:
			return "refused: hostaddr", ""
		case strings.Contains(dsn, "passfile"):
			return "refused: passfile", ""
		}
		return "refused", fmt.Sprintf("the command refuses it, and pgx reads one host %q, port %d, user %q and database %q", want.Host, want.Port, want.User, want.Database)
	}
	if entries := pgxHostEntries(want); entries != 1 {
		return "read", fmt.Sprintf("the command reads one host, and pgx %d", entries)
	}
	var differ []string
	for name, pair := range map[string][2]any{
		"host": {got.Host, want.Host}, "port": {got.Port, want.Port}, "user": {got.User, want.User},
		"password": {got.Password, want.Password}, "database": {got.Database, want.Database},
		"TLS": {got.TLSConfig == nil, want.TLSConfig == nil},
	} {
		if pair[0] != pair[1] {
			differ = append(differ, fmt.Sprintf("%s %v, pgx %v", name, pair[0], pair[1]))
		}
	}
	if got.TLSConfig != nil && want.TLSConfig != nil && (got.TLSConfig.ServerName != want.TLSConfig.ServerName || got.TLSConfig.InsecureSkipVerify != want.TLSConfig.InsecureSkipVerify) {
		differ = append(differ, "TLS verification")
	}
	if len(differ) > 0 {
		slices.Sort(differ)
		return "read", "the command reads " + strings.Join(differ, "; ")
	}
	switch {
	case strings.HasPrefix(want.Host, "/"):
		return "both read: socket directory", ""
	case strings.Contains(dsn, "%"):
		return "both read: percent-encoded", ""
	case strings.Contains(dsn, `\'`) || strings.Contains(dsn, `\\`):
		return "both read: escaped keyword value", ""
	}
	return "both read", ""
}

func pgxHostEntries(config *pgconn.Config) int {
	type attempt struct {
		host string
		port uint16
		tls  bool
	}
	attempts := []attempt{{config.Host, config.Port, config.TLSConfig != nil}}
	for _, fallback := range config.Fallbacks {
		attempts = append(attempts, attempt{fallback.Host, fallback.Port, fallback.TLSConfig != nil})
	}
	entries := 0
	for i := 0; i < len(attempts); i++ {
		if next := i + 1; next < len(attempts) && attempts[next].host == attempts[i].host && attempts[next].port == attempts[i].port && attempts[next].tls != attempts[i].tls {
			i = next
		}
		entries++
	}
	return entries
}

func generatedDSNs() []string {
	dsns := []string{
		"host=/fixture/run/postgresql port=5433 user=fixture-login dbname=fixture-db",
		"postgres://fixture-login@/fixture-db?host=/fixture/run/postgresql",
		"postgres://fixture-login@%2Ffixture%2Frun%2Fpostgresql/fixture-db",
		"postgres://fixture-login@fixture-a.example:5433,fixture-b.example:5434/fixture-db",
		"postgres://fixture-login@fixture-a.example%2Cfixture-b.example/fixture-db",
		"host=fixture-a.example,fixture-b.example port=5433,5434 user=fixture-login dbname=fixture-db",
		"host=fixture-a.example,fixture-b.example port=5433 user=fixture-login dbname=fixture-db",
		"host=fixture-a.example port=5433,5434 user=fixture-login dbname=fixture-db",
		"host=fixture-a.example, user=fixture-login dbname=fixture-db",
		"host=fixture-a.example,fixture-a.example user=fixture-login dbname=fixture-db sslmode=prefer",
		`user='it\'s' password='a\\b c' host=fixture-host.example dbname=fixture-db`,
		`user=it\'s password=a\\b\ c host=fixture-host.example dbname=fixture-db`,
		"user = fixture-login host\t=\tfixture-host.example dbname= fixture-db",
		"user=fixture-login user=other-login host=fixture-host.example dbname=fixture-db",
		"user=fixture-login password= host=fixture-host.example dbname=fixture-db",
		"user=fixture-login password='' host=fixture-host.example dbname=fixture-db",
		"user=fixture-login user='' host=fixture-host.example dbname=fixture-db",
		"postgres://fixture-login:@fixture-host.example/fixture-db",
		"postgres://:fixture-secret@fixture-host.example/fixture-db",
		"postgres://fixture-login@fixture-host.example/fixture-db?user=&dbname=other-db",
		"postgres://fixture-login@fixture-host.example/fixture-db?fixture_unknown=1&FIXTURE_UNKNOWN=2",
		"postgres://fixture-login@fixture-host.example/fixture-db?dbname=first-db&dbname=second-db",
		"postgres://fixture%40login:fixture%3Asecret@fixture%2Dhost.example/fixture%20db?application_name=a%20b",
		"postgres://fixture-login@fixture-host.example/fixture-db?host=%2Ffixture%2Frun&port=5433",
		"postgres://fixture-login@[::1]:5433/fixture-db",
		"postgres://fixture-login@%3A%3A1/fixture-db",
		"postgres://fixture-login@fixture-host.example/fixture-db?connect_timeout=abc",
		"host=fixture-host.example user=fixture-login dbname=fixture-db target_session_attrs=bogus",
		"host=fixture-host.example user=fixture-login dbname=fixture-db statement_cache_capacity=many",
		"postgres://fixture-login@fixture-host.example/fixture-db?sslmode=bogus",
		"host=fixture-host.example user=fixture-login dbname=fixture-db hostaddr=127.0.0.3",
		"host=fixture-host.example user=fixture-login dbname=fixture-db passfile=/nonexistent/pgpass",
		"host=fixture-host.example user=fixture-login",
		"user=fixture-login dbname=fixture-db",
	}
	rng := mathrand.New(mathrand.NewPCG(14547, 3570))
	pick := func(list []string) string { return list[rng.IntN(len(list))] }
	values := []string{"fixture-login", "a@b", "p:q", "x/y", "s p", "é", "it's", `back\slash`, " lead", "trail ", "", "%41", "100%",
		"q?r", "h#i", "a&b", "pa=ss", "+plus", "fixture-db", "u,v", "[w]", "tab\there", `'quoted'`, `end\`, "=lead", "multi=e=q", `\'mixed\\`}
	hosts := []string{"fixture-host.example", "127.0.0.2", "::1", "/fixture/run/postgresql", "", "fixture-a.example,fixture-b.example", "fixture-host.example,"}
	ports := []string{"", "5433", "05433", "0", "65536", "abc", " 5433", "5433,5434", "-1", "+5433"}
	extras := []string{"sslmode=disable", "sslmode=require", "sslmode=verify-full", "sslmode=allow", "sslmode=prefer", "ssl=true", "ssl=false",
		"fixture_unknown=v", "Fixture.Mixed=v", "connect_timeout=7", "target_session_attrs=read-write", "channel_binding=require",
		"max_protocol_version=3.2", "require_auth=password", "description_cache_capacity=12", "default_query_exec_mode=exec",
		"passfile=/nonexistent/pgpass", "hostaddr=127.0.0.3", "options=-c x=1", "application_name=", "sslcertmode=disable",
		"sslnegotiation=direct", "sslsni=0", "krbsrvname=fixture", "pool_max_conns=4"}
	bogus := []string{"sslmode=bogus", "connect_timeout=abc", "connect_timeout=-1", "target_session_attrs=bogus", "channel_binding=bogus",
		"min_protocol_version=bogus", "require_auth=bogus", "statement_cache_capacity=abc", "default_query_exec_mode=bogus",
		"sslcertmode=bogus", "sslnegotiation=bogus"}
	extra := func() string {
		if rng.IntN(6) == 0 {
			return pick(bogus)
		}
		return pick(extras)
	}
	encoded := func(s string) string {
		mode := rng.IntN(4)
		if mode == 0 {
			return s
		}
		var b strings.Builder
		for i := range len(s) {
			c := s[i]
			if mode >= 2 || c <= ' ' || c >= 0x7f || strings.IndexByte("%@:/?#&=[],+'\\\"", c) >= 0 {
				format := "%%%02X"
				if mode == 3 {
					format = "%%%02x"
				}
				fmt.Fprintf(&b, format, c)
				continue
			}
			b.WriteByte(c)
		}
		return b.String()
	}
	urlHost := func() string {
		host := pick(hosts)
		switch {
		case host == "::1" && rng.IntN(3) > 0:
			host = "[::1]"
		case strings.Contains(host, ",") && rng.IntN(2) == 0:
			first, second, _ := strings.Cut(host, ",")
			return encoded(first) + ":" + pick(ports) + "," + encoded(second) + ":" + pick(ports)
		default:
			host = encoded(host)
		}
		if rng.IntN(2) == 0 {
			host += ":" + pick(ports)
		}
		return host
	}
	keywordValue := func(s string) string {
		switch rng.IntN(3) {
		case 0:
			return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
		case 1:
			var b strings.Builder
			for i := range len(s) {
				if c := s[i]; c == '\\' || c == ' ' || c == '\t' || c == '\n' || (i == 0 && c == '\'') {
					b.WriteByte('\\')
				}
				b.WriteByte(s[i])
			}
			return b.String()
		}
		return s
	}
	for range 10000 {
		var dsn strings.Builder
		dsn.WriteString(pick([]string{"postgres://", "postgresql://"}))
		if rng.IntN(5) > 0 {
			dsn.WriteString(encoded(pick(values)))
			if rng.IntN(3) > 0 {
				dsn.WriteString(":" + encoded(pick(values)))
			}
			dsn.WriteString("@")
		}
		dsn.WriteString(urlHost())
		if rng.IntN(5) > 0 {
			dsn.WriteString("/" + encoded(pick(values)))
		}
		var query []string
		for range rng.IntN(4) {
			key, value, _ := strings.Cut(extra(), "=")
			query = append(query, key+"="+encoded(value))
		}
		for _, key := range []string{"user", "password", "dbname", "host", "port"} {
			if rng.IntN(8) == 0 {
				value := pick(values)
				switch key {
				case "host":
					value = pick(hosts)
				case "port":
					value = pick(ports)
				}
				query = append(query, key+"="+encoded(value))
			}
		}
		if rng.IntN(10) == 0 {
			query = append(query, pick([]string{"novalue", "a=b=c", "", "%zz=1", "k=%00"}))
		}
		if len(query) > 0 {
			dsn.WriteString("?" + strings.Join(query, "&"))
		}
		dsns = append(dsns, dsn.String())
	}
	for range 10000 {
		var pairs []string
		add := func(key, value string) {
			pairs = append(pairs, key+pick([]string{"=", " =", "= ", " = ", "\t=\t"})+keywordValue(value))
		}
		if rng.IntN(6) > 0 {
			add("host", pick(hosts))
		}
		if rng.IntN(3) == 0 {
			add("port", pick(ports))
		}
		if rng.IntN(6) > 0 {
			add("user", pick(values))
		}
		if rng.IntN(2) == 0 {
			add("password", pick(values))
		}
		if rng.IntN(6) > 0 {
			add(pick([]string{"dbname", "database"}), pick(values))
		}
		for range rng.IntN(3) {
			key, value, _ := strings.Cut(extra(), "=")
			add(key, value)
		}
		if rng.IntN(3) == 0 {
			add(pick([]string{"host", "user", "password", "dbname", "port"}), pick(values))
		}
		rng.Shuffle(len(pairs), func(i, j int) { pairs[i], pairs[j] = pairs[j], pairs[i] })
		separator := pick([]string{" ", "  ", "\t", "\n", " \r\n"})
		dsns = append(dsns, pick([]string{"", " ", "\n"})+strings.Join(pairs, separator)+pick([]string{"", " ", "\t"}))
	}
	return dsns
}

func TestStorePrecheckAClosedPortReportsConnect(t *testing.T) {
	t.Parallel()
	server := precheckDatabase(t)
	wantFailure(t, storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", dsnFile(t, server.dsn(testport.Refused(t))), "--project", "PROOF"), "connect")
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
	wantFailure(t, r, "timeout")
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
		wantFailure(t, wrong, "permission")
	} else if reached(t, wrong) != "" {
		t.Fatal("this server takes a wrong password from a direct client, yet the command did not reach it")
	}
	if _, err := admin.Exec(ctx, "alter role "+role+" nologin"); err != nil {
		t.Fatal(err)
	}
	wantFailure(t, precheckAs("fixture-right-password"), "permission")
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
		if got := precheckCode(t, storePrecheck(t, settings, "--postgres-dsn-file", tls, "--project", "PROOF")); got != "dsn_invalid" {
			t.Fatalf("a root certificate file that does not exist reported %s, want dsn_invalid", got)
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
		wantFailure(t, storePrecheck(t, precheckTestSettings(proxy), "--postgres-dsn-file", directFile, "--project", "PROOF"), "dsn_invalid")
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
	clean := wantPrecheck(t, "a migrated store with a boot of its project", storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", file, "--project", "PROOF"),
		0, "clean", "writer_census clean", "legacy_agent_waits already_applied", "obsolete_holds already_applied", "suspension_preservation already_applied")
	if clean.Findings == nil || len(clean.Findings) != 0 {
		t.Fatalf("a clean store printed findings %v, want []", clean.Findings)
	}
	if len(clean.SuspensionVersions) == 0 {
		t.Fatal("a store that records every migration listed no suspension version")
	}
	for _, version := range clean.SuspensionVersions {
		if !version.Applied || version.History != "unavailable_history" {
			t.Fatalf("a store that records every migration lists version %d applied %t with history %q, want applied with unavailable_history", version.Migration, version.Applied, version.History)
		}
	}
	hold, err := st.TakeProject(ctx, "OTHER", store.ProjectLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	held := wantPrecheck(t, "a store another project's daemon holds", storePrecheck(t, precheckTestSettings(""), "--postgres-dsn-file", file, "--project", "PROOF"),
		2, "refused", "writer_census refused", "legacy_agent_waits already_applied", "obsolete_holds already_applied", "suspension_preservation already_applied")
	if len(held.Findings) != 1 || held.Findings[0].Migration != 0 || !slices.Equal(held.Findings[0].Projects, []string{"OTHER"}) {
		t.Fatalf("a store OTHER's daemon holds printed findings %+v, want one writer census finding of migration 0 whose projects are [OTHER]", held.Findings)
	}
}

func TestStoreRetireWriterPrintsNoPartOfItsDSNOnAnyPath(t *testing.T) {
	t.Parallel()
	host := testport.Refused(t)
	const secret, login, database = "fixture-secret-9c2b", "fixture-login", "fixture-db"
	usable := "postgres://" + login + ":" + secret + "@" + host + "/" + database + "?sslmode=disable"
	for name, tc := range map[string]struct {
		file string
		want string
	}{
		"a file that is not there": {file: filepath.Join(t.TempDir(), "missing"), want: "dsn_file"},
		"a DSN that names no database": {file: dsnFile(t, "postgres://"+login+":"+secret+"@"+host),
			want: "dsn_invalid"},
		"a DSN that names a password file": {file: dsnFile(t, usable+"&passfile=/nonexistent/pgpass"),
			want: "dsn_invalid"},
		"a port nothing answers": {file: dsnFile(t, usable), want: "connect"},
	} {
		t.Run(name, func(t *testing.T) {
			r := storeRetireWriter(t, precheckTestSettings(host), "--postgres-dsn-file", tc.file, "--project", "OTHER")
			retirement := retirementOf(t, r)
			if retirement.Status != "unknown" || retirement.Error == nil || *retirement.Error != tc.want ||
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
	if _, err := st.Pool().Exec(ctx,
		`insert into daemon_boot (project, started_at, stopped_at) values ('OTHER', now(), now())`); err != nil {
		t.Fatal(err)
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
	retire := func() printedRetirement {
		t.Helper()
		return retirementOf(t, storeRetireWriter(t, settings, "--postgres-dsn-file", file, "--project", "OTHER"))
	}
	precheck("while another project's stopped boot stands", "unknown")

	hold, err := st.TakeProject(ctx, "OTHER", store.ProjectLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refused := retire()
	if refused.Status != "refused" || refused.Project != "OTHER" || refused.Condition == "" || refused.FencedEpoch != 0 || refused.Error != nil {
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
	if retired.Status != "retired" || retired.Project != "OTHER" || retired.FencedEpoch != 1 || retired.Condition != "" || retired.Error != nil {
		t.Fatalf("control: once OTHER holds nothing the retirement is %+v; want retired at epoch 1", retired)
	}
	precheck("once that project's writer is retired", "clean")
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

type printedRetirement struct {
	Status      string  `json:"status"`
	Project     string  `json:"project"`
	FencedEpoch int64   `json:"fenced_epoch"`
	Condition   string  `json:"condition"`
	Error       *string `json:"error"`
}

func (r printedRetirement) String() string {
	code := "null"
	if r.Error != nil {
		code = fmt.Sprintf("%q", *r.Error)
	}
	return fmt.Sprintf("{status %q, project %q, fenced_epoch %d, condition %q, error %s}", r.Status, r.Project, r.FencedEpoch, r.Condition, code)
}

func printedKeys(t *testing.T, stdout string) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(stdout))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("stdout opens with %v (%v), want a JSON object: %q", open, err, stdout)
	}
	var keys []string
	for decoder.More() {
		key, err := decoder.Token()
		name, isKey := key.(string)
		if err != nil || !isKey {
			t.Fatalf("stdout holds %v (%v) where a key belongs: %q", key, err, stdout)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("stdout holds no value for the key %q (%v): %q", name, err, stdout)
		}
		keys = append(keys, name)
	}
	return keys
}

func retirementOf(t *testing.T, r precheckRun) printedRetirement {
	t.Helper()
	if r.stderr != "" {
		t.Fatalf("a valid invocation wrote %q on stderr, want nothing", r.stderr)
	}
	var result printedRetirement
	if err := json.Unmarshal([]byte(r.stdout), &result); err != nil || strings.Count(r.stdout, "\n") != 1 || !strings.HasSuffix(r.stdout, "\n") {
		t.Fatalf("stdout is not one JSON object and one LF (%v): %q", err, r.stdout)
	}
	if keys := printedKeys(t, r.stdout); !slices.Equal(keys, []string{"status", "project", "fenced_epoch", "condition", "error"}) {
		t.Fatalf("the retirement printed the keys %q; want status, project, fenced_epoch, condition and error, in that order", keys)
	}
	want := map[string]int{"retired": 0, "refused": 2, "unknown": 3}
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

type printedPrecheck struct {
	Status string `json:"status"`
	Checks []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"checks"`
	Findings []struct {
		Migration int64    `json:"migration"`
		Projects  []string `json:"projects"`
	} `json:"findings"`
	Error              *string `json:"error"`
	SuspensionVersions []struct {
		Migration int64  `json:"migration"`
		Applied   bool   `json:"applied"`
		History   string `json:"history"`
	} `json:"suspension_versions"`
}

func decodePrecheck(t *testing.T, stdout string) printedPrecheck {
	t.Helper()
	var result printedPrecheck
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
	want := map[string]int{"clean": 0, "refused": 2, "unknown": 3}
	if exit, known := want[result.Status]; !known || exit != r.code {
		t.Fatalf("status %q exited %d", result.Status, r.code)
	}
	if result.Error == nil {
		return ""
	}
	return *result.Error
}

func wantPrecheck(t *testing.T, what string, r precheckRun, exit int, status string, checks ...string) printedPrecheck {
	t.Helper()
	if r.code != exit || r.stderr != "" {
		t.Fatalf("%s = exit %d, stdout %q, stderr %q; want exit %d and nothing on stderr", what, r.code, r.stdout, r.stderr, exit)
	}
	result := decodePrecheck(t, r.stdout)
	printed := make([]string, 0, len(result.Checks))
	for _, check := range result.Checks {
		printed = append(printed, check.Name+" "+check.Status)
	}
	if result.Status != status || result.Error != nil || !slices.Equal(printed, checks) {
		t.Fatalf("%s printed status %q, error %v and checks %q; want %q, null and %q", what, result.Status, result.Error, printed, status, checks)
	}
	return result
}

func wantFailure(t *testing.T, r precheckRun, failure string) {
	t.Helper()
	want := `{"status":"unknown","checks":[{"name":"writer_census","status":"unknown"},{"name":"legacy_agent_waits","status":"unknown"},` +
		`{"name":"obsolete_holds","status":"unknown"},{"name":"suspension_preservation","status":"unknown"}],"findings":[],"error":"` + failure +
		`","suspension_versions":[],"reported":[]}` + "\n"
	if r.code != 3 || r.stderr != "" || r.stdout != want {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 3, the failure before any check %q and nothing on stderr", r.code, r.stdout, r.stderr, want)
	}
}

func reached(t *testing.T, r precheckRun) string {
	t.Helper()
	got := precheckCode(t, r)
	switch got {
	case "dsn_file", "dsn_invalid", "connect", "permission", "timeout":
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
