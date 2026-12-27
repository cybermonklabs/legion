package main

import (
	"fmt"
	mathrand "math/rand/v2"
	"os"
	"os/user"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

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
			got, ok := precheckConfig(dsn, false, precheckTestSettings(""))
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
	got, read := precheckConfig(dsn, false, precheckTestSettings(""))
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
