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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	storeProxy          = "127.0.0.1:5432"
	storeConnectBound   = 5 * time.Second
	storeRunBound       = time.Minute
	storeDowngradeBound = 15 * time.Minute
	storeLockBound      = 5 * time.Second
	storeStatementBound = 30 * time.Second
	storeIdleBound      = time.Minute
	storeDSNFileLimit   = 16 << 10
)

const storePrecheckUsage = "usage: legion store precheck --postgres-dsn-file <file> --project <KEY> [--through-local-proxy]\n" +
	"Run 'legion store precheck --help' for what each flag means.\n"

const storeRetireUsage = "usage: legion store retire-writer --postgres-dsn-file <file> --project <KEY> [--through-local-proxy]\n" +
	"Run 'legion store retire-writer --help' for what each flag means.\n"

const storeDowngradeUsage = "usage: legion store downgrade --postgres-dsn-file <file> --project <KEY> --to compat|6ca8f1c4 [--through-local-proxy]\n" +
	"Run 'legion store downgrade --help' for what each flag means.\n"

type storeSettings struct {
	proxy   string
	connect time.Duration
	run     time.Duration
	write   bool
}

func newStoreCommand(stdout io.Writer) *cobra.Command {
	return storeCommand(stdout, storeSettings{proxy: storeProxy, connect: storeConnectBound, run: storeRunBound})
}

func storeCommand(stdout io.Writer, settings storeSettings) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "store", Short: "work on the daemon's store directly, with no daemon, no legion.yaml and no operator token"},
		newStorePrecheckCommand(stdout, settings), newStoreRetireWriterCommand(stdout, settings), newStoreDowngradeCommand(stdout, settings))
}

func newStorePrecheckCommand(stdout io.Writer, settings storeSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "precheck --postgres-dsn-file <file> --project <KEY> [--through-local-proxy]",
		Short: "check, reading only, that an upgrade of a project's store loses nothing: one JSON line, exit 0 clean, 2 refused, 3 not checked",
		Long: "Read the store a project's daemon serves, in one REPEATABLE READ READ ONLY transaction, and print whether an upgrade to this release may run on it.\n\n" +
			"The DSN comes only from the file --postgres-dsn-file names, a postgres:// URL or keyword=value pairs that name one host, a user and a database. " +
			"No PG* environment variable, service file or password file changes where or how the command connects, and the session cannot write. " +
			"The command opens no state directory, takes no hold, migrates nothing and reaches no other service.\n\n" +
			"Without --through-local-proxy it connects to the file's host and port with the file's TLS settings; " +
			"with it, to " + storeProxy + " without TLS (the Cloud SQL Auth Proxy beside it), with the file's database, user, password, require_auth and channel_binding.\n\n" +
			fmt.Sprintf("It connects within %s and ends within %s.\n\n", storeConnectBound, storeRunBound) +
			"Standard output is one JSON object and a line feed, and standard error is empty: exit 0 when the status is clean, 2 when it is refused, 3 when it is unknown. " +
			"A malformed invocation exits 1 with a fixed usage text on standard error.",
	}
	return storeDSNCommand(stdout, cmd, storePrecheckUsage,
		func(ctx context.Context, dsnFile, project string, throughProxy bool) (any, string) {
			result := precheckStore(ctx, dsnFile, project, throughProxy, settings)
			return result, result.Status
		})
}

func newStoreRetireWriterCommand(stdout io.Writer, settings storeSettings) *cobra.Command {
	settings.write = true
	cmd := &cobra.Command{
		Use:   "retire-writer --postgres-dsn-file <file> --project <KEY> [--through-local-proxy]",
		Short: "retire the stopped writer of a project on this store, so the upgrade's census can tell it from a live one: one JSON line, exit 0 retired, 2 the project is live, 3 not written",
		Long: "Fence the writer of a project whose daemon has stopped on the store it shares, and record the retirement.\n\n" +
			"In one transaction the command takes the project's hold key and its writer gate, each without waiting. " +
			"Either one held is the evidence that the project still serves: the command refuses and writes nothing. " +
			"Otherwise it takes the project's next leader epoch, so a pool of that project that outlived its daemon fails its next write, " +
			"and records the retirement at that epoch. A project with no leader row is retired at its first epoch.\n\n" +
			"The writer census of 'legion store precheck' and of a daemon's boot trusts no other evidence that a writer is gone, " +
			"so a store a stopped daemon of another project leaves unknown reads clean once this command has run for that project.\n\n" +
			"The DSN comes only from the file --postgres-dsn-file names, a postgres:// URL or keyword=value pairs that name one host, a user and a database. " +
			"No PG* environment variable, service file or password file changes where or how the command connects. " +
			"The command opens no state directory, migrates nothing and reaches no other service.\n\n" +
			"Without --through-local-proxy it connects to the file's host and port with the file's TLS settings; " +
			"with it, to " + storeProxy + " without TLS (the Cloud SQL Auth Proxy beside it), with the file's database, user, password, require_auth and channel_binding.\n\n" +
			fmt.Sprintf("It connects within %s and ends within %s.\n\n", storeConnectBound, storeRunBound) +
			"Standard output is one JSON object and a line feed, and standard error is empty: exit 0 when the writer is retired, 2 when the project is live, 3 when the store was not written. " +
			"A malformed invocation exits 1 with a fixed usage text on standard error.",
	}
	return storeDSNCommand(stdout, cmd, storeRetireUsage,
		func(ctx context.Context, dsnFile, project string, throughProxy bool) (any, string) {
			result := retireStoreWriter(ctx, dsnFile, project, throughProxy, settings)
			return result, result.Status
		})
}

func newStoreDowngradeCommand(stdout io.Writer, settings storeSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "downgrade --postgres-dsn-file <file> --project <KEY> --to compat|6ca8f1c4 [--through-local-proxy]",
		Short: "check that a release before this one serves a project's store, and take it back to 6ca8f1c4: one JSON line, exit 0 done, 2 refused, 3 unknown",
		Long: "Run it while no daemon of the project, and no daemon of another project on the same database, runs, before the target image starts.\n\n" +
			"--to compat reads the store, in one REPEATABLE READ READ ONLY transaction, and writes nothing: it is clean when the compatibility image " +
			"embeds every version the store records, a converted or native cutover row stands with the admission contract that image sets, " +
			"and no fenced start of the project (a queued supervise start whose payload holds roundFence) is owed, " +
			"and refused, naming each version the image does not embed, otherwise. " +
			"The compatibility image embeds the versions of 6ca8f1c4 and the 45 versions an upgrade from it applies, through the repair migration.\n\n" +
			"--to 6ca8f1c4 takes a store a conversion converted from 6ca8f1c4 back to what 6ca8f1c4 reads. " +
			"A REPEATABLE READ READ ONLY transaction first refuses, writing nothing, where the conversion's capture is gone, " +
			"or where the store holds what 6ca8f1c4 cannot keep: an open pause that holds the controller, owed work that needs a newer plugin, " +
			"a verifying or carried plan that release reads otherwise, task work the task engine wrote, a standing claim hold that names a start it owes, " +
			"a standing claim or person hold the downgrade cannot put back, " +
			"a fenced start anywhere in the database, or an effect not reconciled. " +
			"It is unknown, writing nothing, where a recorded version has no way back or this build does not embed it, " +
			"and where the writer census cannot tell that another project's writer is gone, naming each project or the lock it cannot name. " +
			"One transaction then takes the conversion's locks, checks again, runs each recorded version's way back newest first, " +
			"puts back each held or stopped claim, held task, encoding, write mark and pause record the conversion captured and the store still owes, " +
			"moves every project's leader epoch on, retires the repair and commits: all of it or none of it. " +
			"Where a version's way back refuses inside that transaction, its guard raising, the downgrade is refused, naming the version and the guard's message, and writes nothing. " +
			"It leaves recorded each version whose schema 6ca8f1c4 reads as it is, and keeps the capture and every consumed hold as an archive 6ca8f1c4 does not read.\n\n" +
			"The DSN comes only from the file --postgres-dsn-file names, a postgres:// URL or keyword=value pairs that name one host, a user and a database. " +
			"No PG* environment variable, service file or password file changes where or how the command connects. " +
			"The command opens no state directory and reaches no other service.\n\n" +
			"Without --through-local-proxy it connects to the file's host and port with the file's TLS settings; " +
			"with it, to " + storeProxy + " without TLS (the Cloud SQL Auth Proxy beside it), with the file's database, user, password, require_auth and channel_binding.\n\n" +
			fmt.Sprintf("It connects within %s and ends within %s.\n\n", storeConnectBound, storeDowngradeBound) +
			"Standard output is one JSON object and a line feed, and standard error is empty: exit 0 when the status is clean or downgraded, 2 when it is refused, 3 when it is unknown. " +
			"A malformed invocation exits 1 with a fixed usage text on standard error.",
	}
	var target string
	cmd.Flags().StringVar(&target, "to", "", "the release the store goes back to (required): compat, the compatibility image, or 6ca8f1c4")
	return storeDSNCommandChecked(stdout, cmd, storeDowngradeUsage,
		func() bool { return target == store.DowngradeToCompat || target == store.DowngradeToOld },
		func(ctx context.Context, dsnFile, project string, throughProxy bool) (any, string) {
			result := downgradeStore(ctx, dsnFile, project, throughProxy, target, settings)
			return result, result.Status
		})
}

func storeDSNCommand(stdout io.Writer, cmd *cobra.Command, usage string,
	run func(ctx context.Context, dsnFile, project string, throughProxy bool) (any, string)) *cobra.Command {
	return storeDSNCommandChecked(stdout, cmd, usage, func() bool { return true }, run)
}

func storeDSNCommandChecked(stdout io.Writer, cmd *cobra.Command, usage string, valid func() bool,
	run func(ctx context.Context, dsnFile, project string, throughProxy bool) (any, string)) *cobra.Command {
	var dsnFile, project string
	var throughProxy bool
	cmd.DisableFlagsInUseLine = true
	cmd.DisableFlagParsing = true
	cmd.Args = cobra.ArbitraryArgs
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the store's DSN (required); the command reads the DSN from nowhere else")
	cmd.Flags().StringVar(&project, "project", "", "the project whose daemon serves the store, by its Dispatch key (required)")
	cmd.Flags().BoolVar(&throughProxy, "through-local-proxy", false, "connect to "+storeProxy+" without TLS, keeping only the file's database, user, password, require_auth and channel_binding")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		flags := cmd.Flags()
		if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
			return refuseStoreCommand(cmd, usage)
		}
		if help, err := flags.GetBool("help"); err == nil && help {
			return cmd.Help()
		}
		if dsnFile == "" || !legionclaim.IsProjectKey(project) || !valid() {
			return refuseStoreCommand(cmd, usage)
		}
		result, status := run(cmd.Context(), dsnFile, project, throughProxy)
		if code := printStoreResult(stdout, result, status); code != 0 {
			return clicmd.ExitCode(code)
		}
		return nil
	}
	return cmd
}

func refuseStoreCommand(cmd *cobra.Command, usage string) error {
	_, _ = io.WriteString(cmd.ErrOrStderr(), usage)
	return clicmd.ExitCode(1)
}

func printStoreResult(stdout io.Writer, result any, status string) int {
	out, err := json.Marshal(result)
	if err != nil {
		return 3
	}
	if _, err := stdout.Write(append(out, '\n')); err != nil {
		return 3
	}
	switch status {
	case store.UpgradeClean, store.WriterRetired, store.Downgraded:
		return 0
	case store.UpgradeRefused:
		return 2
	}
	return 3
}

func precheckStore(ctx context.Context, dsnFile, project string, throughProxy bool, settings storeSettings) store.UpgradePrecheck {
	ctx, cancel := context.WithTimeout(ctx, settings.run)
	defer cancel()
	dsn, ok := readDSNFile(dsnFile)
	if !ok {
		return store.UpgradePrecheckFailure(store.PrecheckErrorDSNFile)
	}
	config, ok := storeConfig(dsn, throughProxy, settings)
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

func retireStoreWriter(ctx context.Context, dsnFile, project string, throughProxy bool, settings storeSettings) store.UpgradeRetirement {
	ctx, cancel := context.WithTimeout(ctx, settings.run)
	defer cancel()
	dsn, ok := readDSNFile(dsnFile)
	if !ok {
		return store.UpgradeRetirementFailure(project, store.PrecheckErrorDSNFile)
	}
	config, ok := storeConfig(dsn, throughProxy, settings)
	if !ok {
		return store.UpgradeRetirementFailure(project, store.PrecheckErrorDSNInvalid)
	}
	tx, end, code := openRetirement(ctx, config)
	if code != "" {
		return store.UpgradeRetirementFailure(project, code)
	}
	defer end()
	return store.RetireWriter(ctx, tx, project)
}

func downgradeStore(ctx context.Context, dsnFile, project string, throughProxy bool, target string, settings storeSettings) store.StoreDowngrade {
	ctx, cancel := context.WithTimeout(ctx, max(settings.run, storeDowngradeBound))
	defer cancel()
	dsn, ok := readDSNFile(dsnFile)
	if !ok {
		return store.StoreDowngradeFailure(project, target, store.PrecheckErrorDSNFile)
	}
	settings.write = target == store.DowngradeToOld
	config, ok := storeConfig(dsn, throughProxy, settings)
	if !ok {
		return store.StoreDowngradeFailure(project, target, store.PrecheckErrorDSNInvalid)
	}
	config.RuntimeParams["application_name"] = "legion store downgrade"
	if target == store.DowngradeToCompat {
		tx, end, code := openPrecheck(ctx, config)
		if code != "" {
			return store.StoreDowngradeFailure(project, target, code)
		}
		defer end()
		return store.CheckDowngradeToCompat(ctx, tx, project)
	}
	config.RuntimeParams["statement_timeout"] = strconv.FormatInt(storeDowngradeBound.Milliseconds(), 10)
	pool, err := openDowngrade(ctx, config)
	if err != nil {
		return store.StoreDowngradeFailure(project, target, store.UpgradePrecheckErrorCode(err, store.PrecheckErrorConnect))
	}
	defer pool.Close()
	return store.DowngradeTo6ca8f1c4(ctx, pool, project)
}

func openDowngrade(ctx context.Context, config *pgx.ConnConfig) (*pg.Pool, error) {
	poolConfig, err := pgxpool.ParseConfig(config.ConnString())
	if err != nil {
		return nil, err
	}
	poolConfig.ConnConfig = config
	poolConfig.MinConns, poolConfig.MaxConns = 0, 2
	raw, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, err
	}
	return pg.Wrap(raw), nil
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
	contents, err := io.ReadAll(io.LimitReader(file, storeDSNFileLimit+1))
	if err != nil || len(contents) > storeDSNFileLimit {
		return "", false
	}
	dsn := strings.TrimSpace(string(contents))
	return dsn, dsn != ""
}

func storeConfig(dsn string, throughProxy bool, settings storeSettings) (*pgx.ConnConfig, bool) {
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
	readOnly, name := "on", "legion store precheck"
	if settings.write {
		readOnly, name = "off", "legion store retire-writer"
	}
	config.RuntimeParams = map[string]string{
		"default_transaction_read_only":       readOnly,
		"lock_timeout":                        strconv.FormatInt(storeLockBound.Milliseconds(), 10),
		"statement_timeout":                   strconv.FormatInt(storeStatementBound.Milliseconds(), 10),
		"idle_in_transaction_session_timeout": strconv.FormatInt(storeIdleBound.Milliseconds(), 10),
		"application_name":                    name,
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

func openRetirement(ctx context.Context, config *pgx.ConnConfig) (pgx.Tx, func(), string) {
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, nil, store.UpgradePrecheckErrorCode(err, store.PrecheckErrorConnect)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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
