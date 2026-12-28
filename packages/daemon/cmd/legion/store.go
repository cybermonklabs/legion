package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	precheckProxy          = "127.0.0.1:5432"
	precheckConnectBound   = 5 * time.Second
	precheckRunBound       = time.Minute
	precheckLockBound      = 5 * time.Second
	precheckStatementBound = 30 * time.Second
	precheckIdleBound      = time.Minute
	precheckDSNFileLimit   = 16 << 10
)

const storePrecheckUsage = "usage: legion store precheck --postgres-dsn-file <file> --project <KEY> [--through-local-proxy]\n" +
	"Run 'legion store precheck --help' for what each flag means.\n"

type precheckSettings struct {
	proxy   string
	connect time.Duration
	run     time.Duration
}

func newStoreCommand(stdout io.Writer) *cobra.Command {
	return storeCommand(stdout, precheckSettings{proxy: precheckProxy, connect: precheckConnectBound, run: precheckRunBound})
}

func storeCommand(stdout io.Writer, settings precheckSettings) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "store", Short: "read the daemon's store directly, with no daemon, no legion.yaml and no operator token"},
		newStorePrecheckCommand(stdout, settings))
}

func newStorePrecheckCommand(stdout io.Writer, settings precheckSettings) *cobra.Command {
	var dsnFile, project string
	var throughProxy bool
	cmd := &cobra.Command{
		Use:   "precheck --postgres-dsn-file <file> --project <KEY> [--through-local-proxy]",
		Short: "check, reading only, that an upgrade of a project's store loses nothing: one JSON line, exit 0 clean, 2 refused, 3 not checked",
		Long: "Read the store a project's daemon serves, in one REPEATABLE READ READ ONLY transaction, and print whether an upgrade to this release may run on it.\n\n" +
			"The DSN comes only from the file --postgres-dsn-file names, a postgres:// URL or keyword=value pairs that name one host, a user and a database. " +
			"No PG* environment variable, service file or password file changes where or how the command connects, and the session cannot write. " +
			"The command opens no state directory, takes no hold, migrates nothing and reaches no other service.\n\n" +
			"Without --through-local-proxy it connects to the file's host and port with the file's TLS settings; " +
			"with it, to " + precheckProxy + " without TLS (the Cloud SQL Auth Proxy beside it), with the file's database, user, password, require_auth and channel_binding.\n\n" +
			fmt.Sprintf("It connects within %s and ends within %s.\n\n", precheckConnectBound, precheckRunBound) +
			"Standard output is one JSON object and a line feed, and standard error is empty: exit 0 when the status is clean, 2 when it is refused, 3 when it is unknown. " +
			"A malformed invocation exits 1 with a fixed usage text on standard error.",
		DisableFlagsInUseLine: true,
		DisableFlagParsing:    true,
		Args:                  cobra.ArbitraryArgs,
	}
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the store's DSN (required); the command reads the DSN from nowhere else")
	cmd.Flags().StringVar(&project, "project", "", "the project whose daemon serves the store, by its Dispatch key (required)")
	cmd.Flags().BoolVar(&throughProxy, "through-local-proxy", false, "connect to "+precheckProxy+" without TLS, keeping only the file's database, user, password, require_auth and channel_binding")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		flags := cmd.Flags()
		if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
			return refuseStorePrecheck(cmd)
		}
		if help, err := flags.GetBool("help"); err == nil && help {
			return cmd.Help()
		}
		if dsnFile == "" || !legionclaim.IsProjectKey(project) {
			return refuseStorePrecheck(cmd)
		}
		if code := printPrecheck(stdout, precheckStore(cmd.Context(), dsnFile, project, throughProxy, settings)); code != 0 {
			return clicmd.ExitCode(code)
		}
		return nil
	}
	return cmd
}

func refuseStorePrecheck(cmd *cobra.Command) error {
	_, _ = io.WriteString(cmd.ErrOrStderr(), storePrecheckUsage)
	return clicmd.ExitCode(1)
}

func printPrecheck(stdout io.Writer, result store.UpgradePrecheck) int {
	out, err := json.Marshal(result)
	if err != nil {
		return 3
	}
	if _, err := stdout.Write(append(out, '\n')); err != nil {
		return 3
	}
	switch result.Status {
	case store.UpgradeClean:
		return 0
	case store.UpgradeRefused:
		return 2
	}
	return 3
}

func precheckStore(ctx context.Context, dsnFile, project string, throughProxy bool, settings precheckSettings) store.UpgradePrecheck {
	ctx, cancel := context.WithTimeout(ctx, settings.run)
	defer cancel()
	dsn, ok := readDSNFile(dsnFile)
	if !ok {
		return store.UpgradePrecheckFailure(store.PrecheckErrorDSNFile)
	}
	config, ok := precheckConfig(dsn, throughProxy, settings)
	if !ok {
		return store.UpgradePrecheckFailure(store.PrecheckErrorDSNInvalid)
	}
	tx, end, code := openPrecheck(ctx, config)
	if code != "" {
		return store.UpgradePrecheckFailure(code)
	}
	defer end()
	return store.PrecheckUpgrade(ctx, tx, project)
}

func readDSNFile(path string) (string, bool) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	contents, err := io.ReadAll(io.LimitReader(file, precheckDSNFileLimit+1))
	if err != nil || len(contents) > precheckDSNFileLimit {
		return "", false
	}
	dsn := strings.TrimSpace(string(contents))
	return dsn, dsn != ""
}

func precheckConfig(dsn string, throughProxy bool, settings precheckSettings) (*pgx.ConnConfig, bool) {
	file, ok := dsnSettings(dsn)
	if !ok || file["user"] == "" || file["database"] == "" {
		return nil, false
	}
	for _, unread := range []string{"service", "servicefile", "passfile", "hostaddr"} {
		if _, named := file[unread]; named {
			return nil, false
		}
	}
	if strings.Contains(file["host"], ",") || strings.Contains(file["port"], ",") {
		return nil, false
	}
	host, port := file["host"], cmp.Or(file["port"], "5432")
	keys := map[string]string{
		"connect_timeout": "0", "target_session_attrs": "any", "sslmode": "", "sslcertmode": "allow",
		"sslrootcert": "", "sslcert": "", "sslkey": "", "sslpassword": "", "sslsni": "", "sslnegotiation": "",
		"krbsrvname": "", "krbspn": "", "min_protocol_version": "", "max_protocol_version": "", "channel_binding": "", "require_auth": "",
	}
	for key, value := range file {
		if key != "" && strings.Trim(key, "abcdefghijklmnopqrstuvwxyz_") == "" {
			keys[key] = value
		}
	}
	if throughProxy {
		var err error
		if host, port, err = net.SplitHostPort(settings.proxy); err != nil {
			return nil, false
		}
		maps.Copy(keys, map[string]string{"sslmode": "disable", "sslcertmode": "allow",
			"sslrootcert": "", "sslcert": "", "sslkey": "", "sslpassword": "", "sslsni": "", "sslnegotiation": ""})
	} else if host == "" {
		return nil, false
	}
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 {
		return nil, false
	}
	delete(keys, "database")
	maps.Copy(keys, map[string]string{"host": host, "port": port, "dbname": file["database"], "user": file["user"], "password": file["password"], "passfile": ""})
	config, err := pgx.ParseConfig(keywordDSN(keys))
	if err != nil {
		return nil, false
	}
	config.Host, config.Port = host, uint16(portNumber)
	config.Database, config.User, config.Password = file["database"], file["user"], file["password"]
	if throughProxy {
		config.TLSConfig, config.SSLNegotiation, config.SSLCertMode = nil, "", "allow"
	}
	config.Fallbacks = nil
	config.ConnectTimeout = settings.connect
	config.DialFunc = (&net.Dialer{}).DialContext
	config.LookupFunc = net.DefaultResolver.LookupHost
	config.KerberosSrvName, config.KerberosSpn = "", ""
	config.MinProtocolVersion, config.MaxProtocolVersion = "3.0", "3.0"
	config.AfterNetConnect, config.ValidateConnect, config.AfterConnect = nil, nil, nil
	config.OnNotice, config.OnNotification, config.OAuthTokenProvider = nil, nil, nil
	config.Tracer = nil
	config.StatementCacheCapacity, config.DescriptionCacheCapacity = 512, 512
	config.DefaultQueryExecMode = pgx.QueryExecModeCacheStatement
	config.RuntimeParams = map[string]string{
		"default_transaction_read_only":       "on",
		"lock_timeout":                        strconv.FormatInt(precheckLockBound.Milliseconds(), 10),
		"statement_timeout":                   strconv.FormatInt(precheckStatementBound.Milliseconds(), 10),
		"idle_in_transaction_session_timeout": strconv.FormatInt(precheckIdleBound.Milliseconds(), 10),
		"application_name":                    "legion store precheck",
	}
	return config, true
}

func openPrecheck(ctx context.Context, config *pgx.ConnConfig) (pgx.Tx, func(), string) {
	conn, err := pg.Dial(ctx, config, pg.ClassBoot, nil)
	if err != nil {
		return nil, nil, store.UpgradePrecheckErrorCode(err, store.PrecheckErrorConnect)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		_ = conn.Close(ctx)
		return nil, nil, store.UpgradePrecheckErrorCode(err, store.PrecheckErrorQuery)
	}
	return tx, func() {
		_ = tx.Rollback(ctx)
		_ = conn.Close(ctx)
	}, ""
}

var keywordQuote = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

func keywordDSN(keys map[string]string) string {
	var dsn strings.Builder
	for key, value := range keys {
		dsn.WriteString(key)
		dsn.WriteString("='")
		_, _ = keywordQuote.WriteString(&dsn, value)
		dsn.WriteString("' ")
	}
	return dsn.String()
}

func dsnSettings(dsn string) (map[string]string, bool) {
	if strings.IndexByte(dsn, 0) >= 0 {
		return nil, false
	}
	if rest, ok := strings.CutPrefix(dsn, "postgresql://"); ok {
		return urlDSNSettings(rest)
	}
	if rest, ok := strings.CutPrefix(dsn, "postgres://"); ok {
		return urlDSNSettings(rest)
	}
	return keywordDSNSettings(dsn)
}

func urlDSNSettings(p string) (map[string]string, bool) {
	settings := map[string]string{}
	decodeInto := func(key, raw string) bool {
		value, ok := uriDecoded(raw)
		if ok {
			settings[key] = value
		}
		return ok
	}
	if i := strings.IndexAny(p, "@/"); i >= 0 && p[i] == '@' {
		user, password, hasPassword := strings.Cut(p[:i], ":")
		p = p[i+1:]
		if user != "" && !decodeInto("user", user) {
			return nil, false
		}
		if hasPassword && password != "" && !decodeInto("password", password) {
			return nil, false
		}
	}
	var hosts, ports strings.Builder
	for {
		if after, bracketed := strings.CutPrefix(p, "["); bracketed {
			end := strings.IndexByte(after, ']')
			if end < 1 {
				return nil, false
			}
			hosts.WriteString(after[:end])
			p = after[end+1:]
			if p != "" && !strings.ContainsRune(":/?,", rune(p[0])) {
				return nil, false
			}
		} else {
			end := strings.IndexAny(p, ":/?,")
			if end < 0 {
				end = len(p)
			}
			hosts.WriteString(p[:end])
			p = p[end:]
		}
		if after, hasPort := strings.CutPrefix(p, ":"); hasPort {
			end := strings.IndexAny(after, "/?,")
			if end < 0 {
				end = len(after)
			}
			ports.WriteString(after[:end])
			p = after[end:]
		}
		after, more := strings.CutPrefix(p, ",")
		if !more {
			break
		}
		p = after
		hosts.WriteByte(',')
		ports.WriteByte(',')
	}
	if hosts.Len() > 0 && !decodeInto("host", hosts.String()) {
		return nil, false
	}
	if ports.Len() > 0 && !decodeInto("port", ports.String()) {
		return nil, false
	}
	if after, hasPath := strings.CutPrefix(p, "/"); hasPath {
		database, query, hasQuery := strings.Cut(after, "?")
		p = ""
		if hasQuery {
			p = "?" + query
		}
		if database != "" && !decodeInto("database", database) {
			return nil, false
		}
	}
	params, hasQuery := strings.CutPrefix(p, "?")
	if !hasQuery {
		return settings, true
	}
	query := map[string]string{}
	sslLast := false
	for params != "" {
		pair, rest, _ := strings.Cut(params, "&")
		params = rest
		rawKey, rawValue, found := strings.Cut(pair, "=")
		if !found || strings.Contains(rawValue, "=") {
			return nil, false
		}
		key, ok := uriDecoded(rawKey)
		if !ok {
			return nil, false
		}
		value, ok := uriDecoded(rawValue)
		if !ok {
			return nil, false
		}
		key = canonicalDSNKey(key)
		switch key {
		case "ssl":
			sslLast = true
		case "sslmode":
			sslLast = false
		}
		query[key] = value
	}
	if query["ssl"] == "true" {
		delete(query, "ssl")
		if sslLast {
			query["sslmode"] = "require"
		}
	}
	maps.Copy(settings, query)
	return settings, true
}

func uriDecoded(raw string) (string, bool) {
	raw = strings.TrimLeft(raw, " ")
	var decoded strings.Builder
	i := 0
	for ; i < len(raw) && raw[i] != ' '; i++ {
		if raw[i] != '%' {
			decoded.WriteByte(raw[i])
			continue
		}
		if i+2 >= len(raw) {
			return "", false
		}
		b, err := strconv.ParseUint(raw[i+1:i+3], 16, 8)
		if err != nil || b == 0 {
			return "", false
		}
		decoded.WriteByte(byte(b))
		i += 2
	}
	if strings.TrimLeft(raw[i:], " ") != "" {
		return "", false
	}
	return decoded.String(), true
}

func keywordDSNSettings(s string) (map[string]string, bool) {
	const space = " \t\n\r\v\f"
	settings := map[string]string{}
	s = strings.TrimLeft(s, space)
	for s != "" {
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			return nil, false
		}
		key := strings.Trim(s[:eq], space)
		if key == "" || strings.ContainsAny(key, space) {
			return nil, false
		}
		s = strings.TrimLeft(s[eq+1:], space)
		var value strings.Builder
		if after, quoted := strings.CutPrefix(s, "'"); quoted {
			end := 0
			for ; end < len(after) && after[end] != '\''; end++ {
				if after[end] == '\\' {
					end++
					if end == len(after) {
						return nil, false
					}
				}
				value.WriteByte(after[end])
			}
			if end == len(after) {
				return nil, false
			}
			s = after[end+1:]
		} else {
			end := 0
			for ; end < len(s) && !strings.ContainsRune(space, rune(s[end])); end++ {
				if s[end] == '\\' {
					end++
					if end == len(s) {
						break
					}
				}
				value.WriteByte(s[end])
			}
			s = s[end:]
		}
		s = strings.TrimLeft(s, space)
		if key = canonicalDSNKey(key); key == "user" && value.Len() == 0 {
			continue
		}
		settings[key] = value.String()
	}
	return settings, true
}

func canonicalDSNKey(key string) string {
	if key == "dbname" {
		return "database"
	}
	return key
}
