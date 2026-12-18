//go:build multiprocess && databaseroles

package main

//ci:reads packages/envoy/scripts/database-roles-check.sh the four-mode proof builds all supplied executables before running this driver
//ci:reads packages/envoy/cmd/cipherd/testdata/database-roles/* role proof rows and capture mode share one catalog exporter and row inventory

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roleVariant struct {
	Source          string `json:"source"`
	Broker          string `json:"broker"`
	Inventory       string `json:"inventory"`
	MigrationDigest string `json:"migration_set_digest"`
}

type roleTarget struct {
	roleVariant
	Bootstrap string                 `json:"bootstrap"`
	First     roleVariant            `json:"first"`
	Next      roleVariant            `json:"next"`
	CBefore   roleVariant            `json:"c_before"`
	CAfter    roleVariant            `json:"c_after"`
	Census    map[string]roleVariant `json:"census"`
}

type roleBuildManifest struct {
	Format  string `json:"format"`
	Mode    string `json:"mode"`
	History struct {
		Source   string `json:"source"`
		Broker   string `json:"broker"`
		Manifest string `json:"manifest"`
	} `json:"history"`
	Head       string                `json:"head"`
	Targets    map[string]roleTarget `json:"targets"`
	Compatible struct {
		Broker string `json:"broker"`
		Image  string `json:"image"`
		Source string `json:"source_commit"`
		SHA256 string `json:"binary_sha256"`
	} `json:"compatible"`
	Driver struct {
		Path string `json:"path"`
		Head string `json:"head"`
	} `json:"driver"`
	Companions map[string]string `json:"companions"`
	Files      map[string]struct {
		SHA256     string `json:"sha256"`
		Symlink    string `json:"symlink"`
		Executable bool   `json:"executable"`
	} `json:"files"`
}

type roleInputs struct {
	root, out, label, fixture string
	manifest                  roleBuildManifest
	target, head              roleTarget
	e                         *auditEvidence
	// verified names each staged artifact path already checked against its manifest hash. Every
	// copy of these inputs shares the one map, so a 60-200 MB binary is hashed once a run.
	verified map[string]bool
}

func roleReadJSON(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read role proof input %s: %v", filepath.Base(path), err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("decode role proof input %s: %v", filepath.Base(path), err)
	}
}

func roleInputsFor(t *testing.T) roleInputs {
	t.Helper()
	if !auditChild() {
		t.Fatal("run the staged database-roles-check.sh mode; this driver never builds inputs during a scenario")
	}
	in := roleInputs{root: os.Getenv("CIPHER_ROLE_BUILD"), out: os.Getenv("CIPHER_ROLE_OUT"), label: os.Getenv("CIPHER_ROLE_TARGET"), verified: map[string]bool{}}
	if !filepath.IsAbs(in.root) || !filepath.IsAbs(in.out) || in.label == "" {
		t.Fatal("role process proof requires absolute build/output paths and its target label")
	}
	roleReadJSON(t, filepath.Join(in.root, "manifest.json"), &in.manifest)
	if in.manifest.Format != "cipher-role-process-build/1" || in.manifest.Head != buildCommit || in.manifest.Driver.Head != buildCommit {
		t.Fatal("stamped driver does not match the supplied source head")
	}
	var ok bool
	in.target, ok = in.manifest.Targets[in.label]
	if !ok {
		t.Fatal("role process target is absent from the build manifest")
	}
	in.head, ok = in.manifest.Targets["head"]
	if !ok {
		t.Fatal("role process manifest has no independent head setup executable")
	}
	in.fixture = filepath.Join(in.path(t, in.head.Source), "packages/envoy/cmd/cipherd/testdata/database-roles")
	in.e = openAuditEvidence(t, childInputs(t))
	// Rehash the driver in the consuming process too. A manifest field alone is
	// not identity evidence, even after the shell checked all retained sources.
	// The proof runs only on Linux, so /proc/self/exe names the running driver's
	// bytes; this hashes the binary and never starts it.
	driver := runtimeBinaryDigest(t, "/proc/self/exe")
	if driver != in.digest(t, in.manifest.Driver.Path) {
		t.Fatal("running role driver differs from staged driver bytes")
	}
	identity := map[string]any{"head": in.manifest.Head, "target": in.label, "mode": in.manifest.Mode, "driver_sha256": driver, "broker_sha256": in.digest(t, in.target.Broker), "inventory_sha256": in.digest(t, in.target.Inventory), "migration_set_digest": in.target.MigrationDigest}
	if in.manifest.Mode == "all" {
		identity["compatible_image"] = in.manifest.Compatible.Image
		identity["compatible_source"] = in.manifest.Compatible.Source
		identity["compatible_sha256"] = in.digest(t, in.manifest.Compatible.Broker)
	} else if in.manifest.Mode != "bootstrap" {
		t.Fatal("unsupported role build mode")
	}
	in.e.record("", "build-identity", auditPass, "verified source/binary/driver identities and mode-specific released-image provenance", identity)
	return in
}

func (in roleInputs) path(t *testing.T, name string) string {
	t.Helper()
	if name == "" || filepath.IsAbs(name) || strings.HasPrefix(filepath.Clean(name), "..") {
		t.Fatal("role build path escapes its artifact root")
	}
	path := filepath.Join(in.root, name)
	if record, ok := in.manifest.Files[name]; ok && record.SHA256 != "" && !in.verified[name] {
		if runtimeBinaryDigest(t, path) != record.SHA256 {
			t.Fatalf("staged artifact hash differs: %s", name)
		}
		in.verified[name] = true
	}
	return path
}

// digest is the SHA-256 of the staged artifact name: its manifest hash, which path has checked
// the file against, or the file's own hash where the manifest records none.
func (in roleInputs) digest(t *testing.T, name string) string {
	t.Helper()
	path := in.path(t, name)
	if record, ok := in.manifest.Files[name]; ok && record.SHA256 != "" {
		return record.SHA256
	}
	return runtimeBinaryDigest(t, path)
}

func (in roleInputs) save(t *testing.T, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	in.saveBytes(t, name, append(data, '\n'))
}

func (in roleInputs) saveBytes(t *testing.T, name string, data []byte) {
	t.Helper()
	if filepath.IsAbs(name) || strings.HasPrefix(filepath.Clean(name), "..") {
		t.Fatal("role evidence path escapes its output root")
	}
	path := filepath.Join(in.out, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
}

// Declare the serving contract only for commands which load serving settings.
// Database-only and offline commands deliberately receive no declaration.
func roleEnvironment(extra ...string) []string {
	return append(roleDatabaseEnvironment("BROKER_DATABASE_SERVING_ROLE=cipher_serving"), extra...)
}

func roleDatabaseEnvironment(extra ...string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.Getenv("TMPDIR"), "GOTMPDIR=" + os.Getenv("GOTMPDIR"), "GOWORK=off", "GOMAXPROCS=2", "PYTHONDONTWRITEBYTECODE=1"}
	return append(env, extra...)
}

type roleCommandResult struct {
	Exit            int            `json:"exit"`
	SQLSTATE        string         `json:"sqlstate,omitempty"`
	BootstrapPrefix bool           `json:"bootstrap_prefix"`
	AuthorityPrefix bool           `json:"authority_prefix"`
	NamedDiagnostic bool           `json:"named_diagnostic"`
	Applied         bool           `json:"all_migrations_applied"`
	Listeners       *roleListening `json:"listeners,omitempty"`
	OutputSHA256    string         `json:"output_sha256"`
	text            string
}

var roleStatePattern = regexp.MustCompile(`(?:SQLSTATE |\(SQLSTATE )([0-9A-Z]{5})`)

func roleRun(t *testing.T, cmd *exec.Cmd, diagnostic string) roleCommandResult {
	t.Helper()
	data, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal("role proof command could not start")
	}
	return roleCommandObservation(t, cmd.ProcessState.ExitCode(), string(data), diagnostic)
}

func roleCommandObservation(t *testing.T, exit int, text, diagnostic string) roleCommandResult {
	t.Helper()
	if strings.Contains(text, "panic:") || strings.Contains(text, "fatal error:") {
		t.Fatal("role proof target crashed; this is not a caught causal control")
	}
	result := roleCommandResult{Exit: exit, text: text, OutputSHA256: exportDigest([]byte(text)), BootstrapPrefix: strings.Contains(text, "cipher migration bootstrap required:"), AuthorityPrefix: strings.Contains(text, "cipher serving authority refused:"), NamedDiagnostic: diagnostic == "" || strings.Contains(text, diagnostic), Applied: strings.Contains(text, "migrate: all migrations applied")}
	if match := roleStatePattern.FindStringSubmatch(text); match != nil {
		result.SQLSTATE = match[1]
	}
	return result
}

func roleMigrate(t *testing.T, binary, raw, diagnostic string) roleCommandResult {
	t.Helper()
	cmd := migrationCommand(t, binary, raw, migrateCommand)
	cmd = exec.CommandContext(t.Context(), cmd.Path, cmd.Args[1:]...)
	cmd.Env = roleDatabaseEnvironment("BROKER_DATABASE_URL="+raw, "PGOPTIONS=-c role=absent_incoming_role", "BROKER_LISTEN_ADDR=not-an-address", "BROKER_SIGNIN=invalid", "BROKER_SECRETS_STORE=not-a-store")
	return roleRun(t, cmd, diagnostic)
}

type roleFixture struct {
	admin                                              *pgx.Conn
	server, adminURL, migrationURL, servingURL, oldURL string
	database, migration, serving, old                  string
	creation                                           []string
}

func (f *roleFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.admin.Exec(t.Context(), sql, args...); err != nil {
		var pg *pgconn.PgError
		state := ""
		if errors.As(err, &pg) {
			state = pg.Code
		}
		t.Fatalf("fixture SQL failed (SQLSTATE %s); raw SQL/errors are not retained", state)
	}
	f.creation = append(f.creation, sql)
}

func roleURLUser(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User == nil {
		t.Fatal("fixture capability URL did not parse")
	}
	return parsed.User.Username()
}

func newRoleFixture(t *testing.T, in roleInputs, prepared bool) *roleFixture {
	t.Helper()
	server := pgcluster.Start(t, true)
	f := &roleFixture{server: server.String(), old: "old_login"}
	f.adminURL = testdb.DatabaseOn(t, server.String(), "", "cipher_roles_fixture")
	var err error
	f.admin, err = pgx.Connect(t.Context(), f.adminURL)
	if err != nil {
		t.Fatal("isolated fixture administrator did not connect")
	}
	t.Cleanup(func() { _ = f.admin.Close(context.Background()) })
	var version int
	if err := f.admin.QueryRow(t.Context(), `select current_database(),current_setting('server_version_num')::integer`).Scan(&f.database, &version); err != nil || version/10000 != 18 {
		t.Fatal("role process proof requires native PostgreSQL 18")
	}
	f.creation = append(f.creation, "-- testdb.DatabaseOn created "+pgx.Identifier{f.database}.Sanitize()+" using file_copy and database-level jit=off; the PostgreSQL schema export records the exact database definition.")
	if prepared {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(in.path(t, in.head.Source), "packages/envoy/scripts/bootstrap-cipher-roles-fixture.sh")
		cmd := exec.CommandContext(t.Context(), "bash", script, "--admin-dsn-env", "CIPHER_ROLE_FIXTURE_ADMIN", "--inventory", in.path(t, in.head.Inventory), "--out", dir)
		cmd.Env = roleDatabaseEnvironment("CIPHER_ROLE_FIXTURE_ADMIN=" + f.adminURL)
		result := roleRun(t, cmd, "")
		if result.Exit != 0 {
			t.Fatal("the integrated fresh-role bootstrap helper failed; required input/launcher conversion cannot skip")
		}
		read := func(name string) string {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(string(data))
		}
		f.migrationURL, f.servingURL = read("migration-url"), read("serving-url")
		f.migration, f.serving = roleURLUser(t, f.migrationURL), roleURLUser(t, f.servingURL)
		f.creation = append(f.creation, "-- Fresh bootstrap used canonical inventory SHA256 "+in.digest(t, in.head.Inventory)+"; exact credential-free role/schema/database reconstruction SQL is retained with each catalog. Password provisioning and private URL files are intentionally excluded.")
		var authentication []map[string]any
		for _, raw := range []string{f.migrationURL, f.servingURL} {
			conn, err := pgx.Connect(t.Context(), raw)
			if err != nil {
				t.Fatal("fresh helper LOGIN did not really authenticate with SCRAM")
			}
			var identity, current string
			if err := conn.QueryRow(t.Context(), `select session_user::text,current_user::text`).Scan(&identity, &current); err != nil || identity != roleURLUser(t, raw) || current != identity {
				t.Fatal("authenticated fixture identity disagrees with URL login")
			}
			_ = conn.Close(t.Context())
			wrong, err := url.Parse(raw)
			if err != nil {
				t.Fatal("fixture LOGIN capability did not parse")
			}
			options := wrong.Query()
			options.Set("password", rand.Text())
			wrong.RawQuery = options.Encode()
			unexpected, refusal := pgx.Connect(t.Context(), wrong.String())
			if unexpected != nil {
				_ = unexpected.Close(t.Context())
			}
			var pg *pgconn.PgError
			if !errors.As(refusal, &pg) || pg.Code != "28P01" {
				t.Fatal("wrong-password control did not prove SCRAM authentication with SQLSTATE 28P01")
			}
			authentication = append(authentication, map[string]any{"session_user": identity, "current_user": current, "authenticated": true, "wrong_password_sqlstate": pg.Code})
		}
		in.save(t, "authentication/"+f.database+".json", authentication)
	}
	return f
}

func (f *roleFixture) substitute(sql string) string {
	return strings.NewReplacer("$database", pgx.Identifier{f.database}.Sanitize(), "$migration", pgx.Identifier{f.migration}.Sanitize(), "$serving", pgx.Identifier{f.serving}.Sanitize(), "$old", pgx.Identifier{f.old}.Sanitize()).Replace(sql)
}

func (f *roleFixture) oldLogin(t *testing.T) {
	t.Helper()
	password := rand.Text()
	// Password setup is deliberately outside creation SQL and evidence. PostgreSQL
	// never logs successful statements on pgcluster's default configuration.
	if _, err := f.admin.Exec(t.Context(), "CREATE ROLE "+pgx.Identifier{f.old}.Sanitize()+" LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Fatal("create isolated old-image LOGIN")
	}
	parsed, err := url.Parse(f.adminURL)
	if err != nil {
		t.Fatal("fixture URL does not parse")
	}
	parsed.User = url.UserPassword(f.old, password)
	f.oldURL = parsed.String()
	f.creation = append(f.creation, "CREATE ROLE "+pgx.Identifier{f.old}.Sanitize()+" LOGIN; -- ephemeral SCRAM password supplied privately, not part of public SQL")
}

type roleRow struct {
	Name       string `json:"name"`
	SQL        string `json:"sql"`
	Diagnostic string `json:"diagnostic"`
	Property   string `json:"property"`
	Unsafe     bool   `json:"unsafe"`
}

type roleRows struct {
	Bootstrap []roleRow `json:"bootstrap"`
	Authority []roleRow `json:"authority"`
	Catalog   []roleRow `json:"catalog"`
}

func (in roleInputs) rows(t *testing.T) roleRows {
	t.Helper()
	var rows roleRows
	roleReadJSON(t, filepath.Join(in.fixture, "rows.json"), &rows)
	if len(rows.Bootstrap) < 29 || len(rows.Authority) < 25 || len(rows.Catalog) < 23 {
		t.Fatal("role proof row inventory is incomplete")
	}
	return rows
}

func (f *roleFixture) capture(t *testing.T, in roleInputs, name string) roleCatalog {
	t.Helper()
	identities := []string{f.migration, f.serving, f.old, "cipher_migrate", "cipher_serving"}
	identities = slices.DeleteFunc(identities, func(s string) bool { return s == "" })
	parsed, err := url.Parse(f.adminURL)
	if err != nil {
		t.Fatal("catalog observer URL does not parse")
	}
	config, err := pgx.ParseConfig(parsed.String())
	if err != nil {
		t.Fatal("catalog observer capability did not parse")
	}
	cmd := exec.CommandContext(t.Context(), "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-At", "-v", "identities="+strings.Join(identities, ","), "-f", filepath.Join(in.fixture, "capture.sql"))
	cmd.Env = roleDatabaseEnvironment("PGHOST="+config.Host, "PGPORT="+fmt.Sprint(config.Port), "PGUSER="+config.User, "PGDATABASE="+config.Database, "PGSSLMODE=disable")
	data, err := cmd.Output()
	if err != nil {
		t.Fatal("the shared catalog exporter failed; no catalog may be judged from a partial export")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var catalog roleCatalog
	if err := decoder.Decode(&catalog); err != nil {
		t.Fatal("catalog exporter did not return its complete JSON object")
	}
	if err := decoder.Decode(&catalog.Versions); err != nil {
		t.Fatal("catalog exporter omitted its complete version rows")
	}
	var more any
	if err := decoder.Decode(&more); err != io.EOF {
		t.Fatal("unexpected trailing catalog exporter output")
	}
	if catalog.Format != "cipher-role-catalog/1" || catalog.ServerVersion/10000 != 18 {
		t.Fatal("catalog format or PostgreSQL major version mismatch")
	}
	// Preserve PostgreSQL's actual reconstruction SQL as well as expanded
	// catalogs. The role dump explicitly excludes password verifiers. This
	// also holds definitions (including sequences/types/dependencies) which
	// are not reduced to an ACL comparison.
	reconstruction := sha256.New()
	for _, dump := range []struct {
		program, suffix string
		args            []string
	}{
		{"pg_dump", "schema.sql", []string{"--schema-only", "--create"}},
		{"pg_dumpall", "roles.sql", []string{"--roles-only", "--no-role-passwords"}},
	} {
		dumpCommand := exec.CommandContext(t.Context(), dump.program, dump.args...)
		dumpCommand.Env = cmd.Env
		raw, err := dumpCommand.Output()
		if err != nil {
			t.Fatal("credential-free PostgreSQL creation SQL export failed")
		}
		var normalized bytes.Buffer
		for line := range strings.SplitSeq(string(raw), "\n") {
			if strings.HasPrefix(line, "\\restrict ") || strings.HasPrefix(line, "\\unrestrict ") {
				continue
			}
			normalized.WriteString(line)
			normalized.WriteByte('\n')
		}
		in.saveBytes(t, name+"-"+dump.suffix, normalized.Bytes())
		_, _ = reconstruction.Write(normalized.Bytes())
	}
	catalog.CreationSQLSHA256 = hex.EncodeToString(reconstruction.Sum(nil))
	var exists bool
	if err := f.admin.QueryRow(t.Context(), `select pg_catalog.to_regclass('public.broker_schema_migrations') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		var raw []byte
		if err := f.admin.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(v) order by version),'[]'::jsonb) from public.broker_schema_migrations v`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(raw)
		catalog.VersionHistorySHA256 = hex.EncodeToString(hash[:])
	}
	in.save(t, name+".json", catalog)
	in.save(t, name+"-creation.json", f.creation)
	return catalog
}

func roleSameCatalog(a, b roleCatalog) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return bytes.Equal(left, right)
}

func roleComplete(in roleInputs) {
	in.e.record("", "scenario-complete", auditPass, "every requested role scenario finished", "complete")
}

func TestCipherMigrationBootstrapProcesses(t *testing.T) {
	// Not parallel: an external mode owns the target's isolated native clusters.
	in := roleInputsFor(t)
	selected := runtimeProperties(t, "bootstrap-refusals", "fixed-role-validation", "prepared-migrate", "storetest-bootstrap", "fresh-bootstrap-smoke", "dev-launcher", "history-repair", "mark-composition", "census-placement")
	baseline := in
	// New causal controls exercise only their assigned production property.
	// Other stories retain their independent H prerequisite and executable.
	if in.label == "remove-production-census" || in.label == "remove-old-identity-decl" || in.label == "remove-forward-repair" || in.label == "stale-premark-snapshot" || in.label == "broad-type-sweep" {
		baseline.target = in.head
	}
	for _, row := range in.rows(t).Bootstrap {
		if !selected[row.Property] {
			continue
		}
		t.Run(row.Name, func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			if strings.HasPrefix(row.Name, "wrong-") {
				f.oldLogin(t)
			}
			f.exec(t, f.substitute(row.SQL))
			before := f.capture(t, in, "bootstrap/"+row.Name+"/before")
			result := roleMigrate(t, baseline.path(t, baseline.target.Broker), f.migrationURL, row.Diagnostic)
			after := f.capture(t, in, "bootstrap/"+row.Name+"/after")
			in.save(t, "bootstrap/"+row.Name+"/command.json", result)
			if in.label == "absent-role-skip" && row.Name == "absent-serving" && !(result.Exit == 0 && result.Applied && len(after.Versions) > 0 && !roleSameCatalog(before, after)) {
				in.e.unknown("bootstrap-refusals", "skip-and-record-control-witness", "missing serving role is actually skipped and the version recorded", "the retained control did not reach its declared skip-and-record defect")
			}
			if in.label == "accept-unsafe-role" && row.Name == "unsafe-fixed-login" && !(result.Exit == 0 && result.Applied && len(after.Versions) > 0) {
				in.e.unknown("fixed-role-validation", "unsafe-role-control-witness", "real migrate accepts the unsafe same-name LOGIN role", "the retained control did not reach unsafe-role acceptance")
			}
			in.e.judge(auditProperty(row.Property), row.Name, result.Exit != 0 && result.BootstrapPrefix && result.NamedDiagnostic && roleSameCatalog(before, after), "named bootstrap refusal, nonzero exit, unchanged complete catalog/versions", map[string]any{"command": result, "catalog_unchanged": roleSameCatalog(before, after)})
		})
	}
	if selected["prepared-migrate"] {
		t.Run("prepared-first-and-noop", func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			f.capture(t, in, "bootstrap/prepared/before")
			first := roleMigrate(t, baseline.path(t, baseline.target.Broker), f.migrationURL, "")
			after := f.capture(t, in, "bootstrap/prepared/after")
			problems := roleCatalogProblems(t, baseline.path(t, baseline.target.Inventory), after, []string{f.serving}, true)
			second := roleMigrate(t, baseline.path(t, baseline.target.Broker), f.migrationURL, "")
			repeated := f.capture(t, in, "bootstrap/prepared/repeated")
			in.e.judge("prepared-migrate", "first-and-repeat", first.Exit == 0 && first.Applied && second.Exit == 0 && second.Applied && len(problems) == 0 && len(after.Versions) > 0 && roleSameCatalog(after, repeated), "all rights applied through authenticated migration LOGIN; repeated migrate is a catalog/version no-op", map[string]any{"first": first, "second": second, "catalog_problems": problems, "repeat_unchanged": roleSameCatalog(after, repeated), "versions": len(after.Versions)})
		})
	}
	if selected["storetest-bootstrap"] {
		roleStoretestProcesses(t, baseline)
	}
	if selected["fresh-bootstrap-smoke"] {
		roleFreshBootstrapSmoke(t, baseline)
	}
	if selected["dev-launcher"] {
		roleDevLauncher(t, baseline)
	}
	if selected["history-repair"] {
		roleHistoryRepair(t, in)
	}
	if selected["mark-composition"] {
		roleMarkComposition(t, in)
	}
	if selected["census-placement"] {
		roleCensusPlacement(t, in)
	}
	roleComplete(in)
}

func roleStoretestProcesses(t *testing.T, in roleInputs) {
	t.Helper()
	for _, shape := range []string{"fresh-parallel", "safe-parallel", "unsafe-login", "unsafe-membership"} {
		t.Run("storetest-"+shape, func(t *testing.T) {
			server := pgcluster.Start(t, true)
			admin, err := pgx.Connect(t.Context(), server.String())
			if err != nil {
				t.Fatal("storetest process observer did not connect")
			}
			defer admin.Close(context.Background())
			var version int
			if err := admin.QueryRow(t.Context(), `select current_setting('server_version_num')::integer`).Scan(&version); err != nil || version/10000 != 18 {
				t.Fatal("storetest bootstrap proof requires PostgreSQL 18")
			}
			sql := ""
			switch shape {
			case "safe-parallel":
				sql = "CREATE ROLE cipher_migrate NOLOGIN; CREATE ROLE cipher_serving NOLOGIN"
			case "unsafe-login":
				sql = "CREATE ROLE cipher_migrate LOGIN; CREATE ROLE cipher_serving NOLOGIN"
			case "unsafe-membership":
				sql = "CREATE ROLE cipher_migrate NOLOGIN; CREATE ROLE cipher_serving NOLOGIN; CREATE ROLE inert_parent NOLOGIN; GRANT inert_parent TO cipher_serving WITH INHERIT FALSE,SET FALSE,ADMIN FALSE"
			}
			if sql != "" {
				if _, err := admin.Exec(t.Context(), sql); err != nil {
					t.Fatal("storetest process role setup failed")
				}
			}
			unsafe := strings.HasPrefix(shape, "unsafe-")
			before := roleFixedState(t, admin)
			var children []*cmdtest.Process
			for range 2 {
				cmd := exec.CommandContext(t.Context(), in.path(t, in.target.Bootstrap), "-test.v", "-test.run=^TestRoleStoretestBootstrap$", "-test.timeout=5m")
				cmd.Env = roleDatabaseEnvironment(storetest.DatabaseURLEnv + "=" + server.String())
				children = append(children, cmdtest.Start(t, "actual-storetest-bootstrap", cmd))
			}
			ok := true
			observed := []map[string]any{}
			for _, child := range children {
				testwait.Receive(t, "the separate actual storetest bootstrap executable", child.Exited)
				text := child.Output.String()
				if strings.Contains(text, "panic:") || strings.Contains(text, "test timed out") {
					t.Fatal("storetest process crashed or timed out; not a caught control")
				}
				code := child.Cmd.ProcessState.ExitCode()
				accepted := strings.Contains(text, "role-storetest-returned:")
				duplicate := strings.Contains(text, "already exists") || strings.Contains(text, "23505")
				if unsafe && code != 0 && !accepted && !strings.Contains(text, "unsafe") {
					in.e.unknown("storetest-bootstrap", shape+"-cause", "named unsafe-role refusal or actual capability return", "the bootstrap process failed for an unrelated reason")
				}
				if !unsafe && (code != 0 || !strings.Contains(text, "role-storetest-observation:") || duplicate) {
					in.e.unknown("storetest-bootstrap", shape+"-positive", "parallel safe bootstrap completes without duplicate roles", "the positive bootstrap prerequisite did not complete")
				}
				if unsafe {
					ok = ok && code != 0 && !accepted && strings.Contains(text, "unsafe")
				} else {
					ok = ok && code == 0 && strings.Contains(text, "role-storetest-observation:") && !duplicate
				}
				observed = append(observed, map[string]any{"exit": code, "returned_capability": accepted, "duplicate_role_error": duplicate, "named_unsafe": strings.Contains(text, "unsafe")})
			}
			after := roleFixedState(t, admin)
			if unsafe {
				ok = ok && bytes.Equal(before, after)
			}
			in.save(t, "storetest/"+shape+".json", map[string]any{"creation_sql": sql, "before": json.RawMessage(before), "after": json.RawMessage(after), "commands": observed})
			in.e.judge("storetest-bootstrap", shape, ok, "two actual storetest processes agree on safe NOLOGIN roles, reject rather than repair unsafe roles, and never race duplicate CREATE ROLE", observed)
		})
	}
}

func roleFixedState(t *testing.T, admin *pgx.Conn) []byte {
	t.Helper()
	var state []byte
	if err := admin.QueryRow(t.Context(), `select jsonb_build_object('roles',coalesce((select jsonb_agg(jsonb_build_object('name',rolname,'login',rolcanlogin,'superuser',rolsuper,'createdb',rolcreatedb,'createrole',rolcreaterole,'replication',rolreplication,'bypassrls',rolbypassrls) order by rolname) from pg_catalog.pg_roles where rolname in('cipher_migrate','cipher_serving')),'[]'::jsonb),'memberships',coalesce((select jsonb_agg(jsonb_build_object('role',pg_get_userbyid(roleid),'member',pg_get_userbyid(member),'admin',admin_option,'inherit',inherit_option,'set',set_option) order by roleid,member) from pg_catalog.pg_auth_members where member in(select oid from pg_catalog.pg_roles where rolname in('cipher_migrate','cipher_serving'))),'[]'::jsonb))`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func roleBytesEqualFile(t *testing.T, data []byte, path string) bool {
	t.Helper()
	expected, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(data, expected)
}

func roleEnvironmentValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}

func roleOperatorSucceeded(result roleCommandResult) bool {
	return result.Exit == 0 && result.Listeners != nil && result.Listeners.SuccessfulBinds == 0 && result.Listeners.ListenCalls == 0
}
