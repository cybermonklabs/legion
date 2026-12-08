package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

// buildingSuffix ends the name of a shape template while its template step builds it: the build is
// renamed to the template's name only once whole, so a database of that name is always whole.
const buildingSuffix = "_building"

// shapeHoldClass and shapeBuildClass are the classes of the two advisory locks on a shape
// template, each taken in the server's postgres database with the hashtext of the template's name
// as its second key. The hold is shared: a clone takes it while it copies the template, and a
// template step while it runs, so a sweep, which takes it exclusively without waiting, drops none
// of theirs. The build lock is exclusive: a template step holds it while it builds the template,
// so two steps of one key build it once, and a build no step holds the lock of is unfinished.
const (
	shapeHoldClass  = "dispatch-seed shape template hold"
	shapeBuildClass = "dispatch-seed shape template build"
)

// The statements that take and release the two locks, whose class is their first parameter and
// whose template is their second.
const (
	lockShared       = "select pg_advisory_lock_shared(hashtext($1), hashtext($2))"
	unlockShared     = "select pg_advisory_unlock_shared(hashtext($1), hashtext($2))"
	lockExclusive    = "select pg_advisory_lock(hashtext($1), hashtext($2))"
	tryLockExclusive = "select pg_try_advisory_lock(hashtext($1), hashtext($2))"
	unlockExclusive  = "select pg_advisory_unlock(hashtext($1), hashtext($2))"
)

// inUseWindow and inUsePause bound the retry of a create, drop or rename that Postgres refuses
// because another session is on the database (SQLSTATE 55006, object_in_use): Postgres ends a
// backend a moment after its client closes the connection, and a create database waits only five
// seconds for the sessions on its template, so the statement is tried again for up to inUseWindow,
// inUsePause apart, as storetest's teardown tries a drop again (dropWindow, dropPause).
const (
	inUseWindow = 15 * time.Second
	inUsePause  = 200 * time.Millisecond
)

// sessionPoll is how often endSessions reads whether a session is still on a build.
const sessionPoll = 50 * time.Millisecond

// templateStep is one run of the template step, `dispatch-seed --counts <file> --template-on
// <server url> --shape <name> [--subjects <file>] [--template-out <file> [--hold]]`: the shape's template,
// a database of the server that every stack of the shape on that server is cloned from
// (cloneStep), found or made from the server's one migrated template (storetest.ServerTemplate).
// executable is the file whose digest enters the template's key: the seed's own
// executable (os.Executable) for the command, a file of a test's own for a test.
type templateStep struct {
	countsPath   string
	server       string
	shape        string
	subjectsPath string
	outPath      string
	executable   string
	sharedBudget bool
	hold         bool
	input        io.Reader
}

// handOff is the file --template-out names, which the step writes whether it found or made the
// shape's template: only the seed knows the template's name, since its key holds the executable's
// digest and the migrated template's name, so the browser harness reads Template from it and
// passes it to --clone-from. Server is the server's host and port alone.
type handOff struct {
	Template         string `json:"template"`
	MigratedTemplate string `json:"migrated_template"`
	Server           string `json:"server"`
	Found            bool   `json:"found"`
	HolderPID        int    `json:"holder_pid,omitempty"`
	SlotHolderPID    int    `json:"slot_holder_pid,omitempty"`
}

// shapeTemplate is what a template step did: the shape template's name, the migrated template it
// comes from and the server's host and port; whether it found the template; whether it took the
// seed (seeded), which a step that found the template did not; and whether it made the template,
// renamed whole.
type shapeTemplate struct {
	name, migrated, server string
	found, seeded, made    bool
}

// run runs the step and answers its exit status: 0 where it found or made the template, 1 where it
// failed or passed a bound, and 2 where it was given a shape or a DISPATCH_SEED_BOUND_SCALE it
// cannot take. Its lines go to stdout and its refusals to stderr.
//
// It runs under the seed step's bound (shapeBounds, times DISPATCH_SEED_BOUND_SCALE), from its
// start: a context that ends there bounds every wait of the step, storetest.ServerTemplate's among
// them. A step that seeds prints its shape-seed line once the template is made, or once it passed
// its bound; a step past a bound then names it on stderr and exits 1. Where it made the template
// it then writes the hand-off file and sweeps the shape's other templates (sweepShapeTemplates);
// where it found it, the hand-off file alone.
// With --hold, the caller's lifecycle context bounds the lease after the seed step finishes.
func (s templateStep) run(ctx context.Context, stdout, stderr io.Writer) int {
	bound, ok := shapeBounds[s.shape]
	if !ok {
		fmt.Fprintf(stderr, "dispatch-seed: --shape %q names no shape; the shapes are %s\n", s.shape, strings.Join(shapeNames(), ", "))
		return 2
	}
	scale, err := boundScale()
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 2
	}
	server, err := url.Parse(s.server)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-seed: --template-on does not parse")
		return 2
	}
	raw, err := os.ReadFile(s.countsPath)
	var counts ShapeCounts
	if err == nil {
		counts, err = decodeShapeCounts(raw)
	}
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: read --counts %s: %v\n", s.countsPath, err)
		return 1
	}
	digest, err := fileDigest(s.executable)
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: digest the seed's executable %s: %v\n", s.executable, err)
		return 1
	}

	step := startStep(s.shape, stepSeed, bound, scale)
	bounded, cancel := context.WithDeadline(ctx, step.deadline())
	defer cancel()
	var template shapeTemplate
	slots, err := takeStepSlot(bounded, *server, s.shape, stepSeed)
	s.sharedBudget = slots.Of > 0
	var conn *pgx.Conn
	if err == nil {
		conn, err = connectServer(bounded, *server, "--template-on")
	}
	if err == nil {
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		step.readDisk(bounded, conn)
		template, err = s.findOrMake(bounded, conn, server, step, raw, counts, digest, stdout)
	}
	took := time.Since(step.began)
	var over bool
	if template.seeded && (err == nil || took > step.bound) {
		var bytes *int64
		if template.made {
			bytes = databaseBytes(ctx, conn, template.name)
		}
		over = step.report(stdout, stderr, template.name, took, bytes)
	} else {
		over = step.overTime(stderr, took)
	}
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
	}
	if over || err != nil {
		return 1
	}
	handoff := handOff{Template: template.name, MigratedTemplate: template.migrated, Server: template.server, Found: template.found}
	if s.hold {
		handoff.HolderPID = os.Getpid()
		handoff.SlotHolderPID = slots.HolderPID
		if handoff.SlotHolderPID == 0 {
			// A private server needs no shared budget; clones can still name this live seed.
			handoff.SlotHolderPID = handoff.HolderPID
		}
	}
	if err := writeJSONFile(s.outPath, "the hand-off file", handoff); err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 1
	}
	if template.made {
		sweepShapeTemplates(ctx, conn, s.shape, template.name, stdout, stderr)
	}
	if s.hold {
		// The seed deadline measures the finished step, not the caller's lease. Keep both the
		// connection and this process's slot alive until EOF or the caller's cancellation.
		cancel()
		fmt.Fprintf(stdout, "dispatch-seed: holding shape template %s until stdin closes\n", template.name)
		ended := make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, s.input)
			ended <- err
		}()
		select {
		case err = <-ended:
		case <-ctx.Done():
			err = context.Cause(ctx)
		}
		var unlocked bool
		unlockErr := conn.QueryRow(context.WithoutCancel(ctx), unlockShared, shapeHoldClass, template.name).Scan(&unlocked)
		if unlockErr != nil || !unlocked {
			fmt.Fprintf(stderr, "dispatch-seed: release the shared hold on shape template %s: unlock=%t: %v\n", template.name, unlocked, unlockErr)
			return 1
		}
		if err != nil {
			fmt.Fprintf(stderr, "dispatch-seed: hold shape template %s until stdin closes: %v\n", template.name, err)
			return 1
		}
	}
	return 0
}

// findOrMake is the step's work on conn, its connection to the server's postgres database, under
// ctx, which ends at the step's bound.
//
// Step one: it finds or makes the server's migrated template (storetest.ServerTemplate) and prints
// `dispatch-seed: migrated template <name> on <host:port> found in <d>`, or `made in <d>`. Step two:
// it names the shape's template from the counts file's bytes, the executable's digest and the
// migrated template's name (shapeTemplateKey), and takes its hold, which it keeps until the step
// ends. Step three: where the template is on the server it prints `dispatch-seed: shape template
// <db> found from migrated template <name>` and writes the subjects file from the counts alone
// (shapeSubjects). Step four: otherwise it takes the template's build lock, looks again, since
// another step may have made it meanwhile, and builds it (build), then prints `dispatch-seed: shape
// template <db> made in <d> from migrated template <name>`, d being the time since the step began.
func (s templateStep) findOrMake(ctx context.Context, conn *pgx.Conn, server *url.URL, step *boundedStep, raw []byte, counts ShapeCounts, digest [sha256.Size]byte, stdout io.Writer) (shapeTemplate, error) {
	use, err := storetest.ServerTemplate(ctx, s.server)
	if err != nil {
		return shapeTemplate{}, fmt.Errorf("the migrated template on %s could not be found or made after %s: %w", use.Server, use.Took.Round(time.Millisecond), err)
	}
	how := "made"
	if use.Found {
		how = "found"
	}
	fmt.Fprintf(stdout, "dispatch-seed: migrated template %s on %s %s in %s\n", use.Name, use.Server, how, use.Took.Round(time.Millisecond))
	template := shapeTemplate{name: shapeTemplateName(s.shape, shapeTemplateKey(raw, digest, use.Name)), migrated: use.Name, server: use.Server}
	if _, err := conn.Exec(ctx, lockShared, shapeHoldClass, template.name); err != nil {
		return template, fmt.Errorf("take the hold on %s: %w", template.name, err)
	}
	found := func() (shapeTemplate, error) {
		template.found = true
		fmt.Fprintf(stdout, "dispatch-seed: shape template %s found from migrated template %s\n", template.name, template.migrated)
		subjects, err := shapeSubjects(counts)
		if err != nil {
			return template, err
		}
		return template, writeJSONFile(s.subjectsPath, "the subjects file", subjects)
	}
	if exists, err := databaseExists(ctx, conn, template.name); err != nil || exists {
		if err != nil {
			return template, err
		}
		return found()
	}
	if _, err := conn.Exec(ctx, lockExclusive, shapeBuildClass, template.name); err != nil {
		return template, fmt.Errorf("wait for the build lock of %s: %w", template.name, err)
	}
	// A connection the bound closed took the lock with it, and the release fails on it.
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), unlockExclusive, shapeBuildClass, template.name) }()
	if exists, err := databaseExists(ctx, conn, template.name); err != nil || exists {
		if err != nil {
			return template, err
		}
		return found()
	}
	template.seeded = true
	if err := s.build(ctx, conn, server, template, counts, stdout); err != nil {
		return template, err
	}
	template.made = true
	fmt.Fprintf(stdout, "dispatch-seed: shape template %s made in %s from migrated template %s\n", template.name, time.Since(step.began).Round(time.Millisecond), template.migrated)
	return template, nil
}

// build makes template under its build lock: it drops what a step that no longer holds the lock
// left (a database of the template's name that a drop stopped before its end left invalid, which
// databaseExists counts as none, and an unfinished build), clones the migrated template into
// <template>_building with a file copy, turns JIT off on it, puts embeddings' autovacuum settings
// back (resetEmbeddingsAutovacuum), seeds it with the counts and no migration (seedShape, which
// says so), closes it to connections, ends the sessions still on it and renames it to the
// template's name, last, so a database of that name is always whole.
func (s templateStep) build(ctx context.Context, conn *pgx.Conn, server *url.URL, template shapeTemplate, counts ShapeCounts, stdout io.Writer) error {
	building := template.name + buildingSuffix
	for _, leftover := range []string{template.name, building} {
		if err := execWhileInUse(ctx, conn, "drop database if exists "+identifier(leftover)); err != nil {
			return fmt.Errorf("drop the unfinished %s: %w", leftover, err)
		}
	}
	if err := execWhileInUse(ctx, conn, cloneStatement(building, template.migrated)); err != nil {
		return fmt.Errorf("clone the migrated template %s into %s: %w", template.migrated, building, err)
	}
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(building)); err != nil {
		return fmt.Errorf("turn JIT off on %s: %w", building, err)
	}
	buildURL := testdb.DatabaseURL(*server, building)
	if err := resetEmbeddingsAutovacuum(ctx, buildURL); err != nil {
		return err
	}
	if err := seedShape(ctx, buildURL, s.shape, counts, s.subjectsPath, stdout, s.sharedBudget); err != nil {
		return fmt.Errorf("seed %s: %w", building, err)
	}
	if _, err := conn.Exec(ctx, "alter database "+identifier(building)+" with allow_connections false"); err != nil {
		return fmt.Errorf("close %s to connections: %w", building, err)
	}
	if err := endSessions(ctx, conn, building); err != nil {
		return err
	}
	if err := execWhileInUse(ctx, conn, "alter database "+identifier(building)+" rename to "+identifier(template.name)); err != nil {
		return fmt.Errorf("rename %s to %s: %w", building, template.name, err)
	}
	return nil
}

// resetEmbeddingsAutovacuum puts embeddings' autovacuum settings on the database databaseURL names
// back to the server's: storetest's migrated template turns them off for its tests (its
// embeddingsStatistics), and the shape's template, and each clone of it, carries production's table
// settings.
func resetEmbeddingsAutovacuum(ctx context.Context, databaseURL string) error {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return pgdsn.ConnectError("--template-on", databaseURL, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, `alter table embeddings reset (autovacuum_enabled, toast.autovacuum_enabled)`); err != nil {
		return fmt.Errorf("reset embeddings' autovacuum settings: %w", err)
	}
	return nil
}

// endSessions ends each client session of the login still on database and waits until Postgres
// lists none, under ctx: the seed closes its pool before it returns, but Postgres ends a backend a
// moment after its client closes the connection, and a rename waits for none.
func endSessions(ctx context.Context, conn *pgx.Conn, database string) error {
	for {
		if _, err := conn.Exec(ctx, `select pg_terminate_backend(pid) from pg_stat_activity
			where datname = $1 and backend_type = 'client backend' and usename = current_user`, database); err != nil {
			return fmt.Errorf("end the sessions on %s: %w", database, err)
		}
		var listed int
		if err := conn.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = $1 and backend_type = 'client backend'`, database).Scan(&listed); err != nil {
			return fmt.Errorf("read the sessions on %s: %w", database, err)
		}
		if listed == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d client sessions are still on %s: %w", listed, database, context.Cause(ctx))
		case <-time.After(sessionPoll):
		}
	}
}

// sweepShapeTemplates is step five: it drops each other template of shape on conn's server, and
// each build of one, that the login owns and whose hold no process holds. It takes the hold
// exclusively without waiting (pg_try_advisory_lock), so no clone copies the template and no step
// builds or uses it while it drops it, and drops it with no FORCE (docs/testing.md): a template
// takes no connection, and Postgres ends an autovacuum worker on it itself. So a server that
// outlives the run keeps one template of each shape beside those in use. It writes a line for each
// it drops, and one for each drop that fails, which leaves that database to a later sweep; a
// template another sweep dropped after this one listed it fails its drop as gone (SQLSTATE 3D000)
// and is passed over.
func sweepShapeTemplates(ctx context.Context, conn *pgx.Conn, shape, keep string, stdout, stderr io.Writer) {
	rows, err := conn.Query(ctx, `select datname from pg_database
		where datdba = (select oid from pg_roles where rolname = current_user) and starts_with(datname, $1)
		order by datname`, shapeTemplatePrefix(shape))
	var names []string
	if err == nil {
		names, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: could not list the templates of %s to sweep: %v\n", shape, err)
		return
	}
	for _, name := range names {
		template := strings.TrimSuffix(name, buildingSuffix)
		if of, ok := shapeOfTemplate(template); !ok || of != shape || template == keep {
			continue
		}
		var free bool
		if err := conn.QueryRow(ctx, tryLockExclusive, shapeHoldClass, template).Scan(&free); err != nil {
			fmt.Fprintf(stderr, "dispatch-seed: could not sweep %s: take its hold: %v\n", name, err)
			return
		}
		if !free {
			continue
		}
		_, dropErr := conn.Exec(ctx, "drop database "+identifier(name))
		_, unlockErr := conn.Exec(ctx, unlockExclusive, shapeHoldClass, template)
		var pgError *pgconn.PgError
		switch {
		case errors.As(dropErr, &pgError) && pgError.Code == "3D000":
		case dropErr != nil:
			fmt.Fprintf(stderr, "dispatch-seed: could not sweep %s: %v\n", name, dropErr)
		default:
			fmt.Fprintf(stdout, "dispatch-seed: swept %s, which no running process holds\n", name)
		}
		if unlockErr != nil {
			fmt.Fprintf(stderr, "dispatch-seed: could not release the hold of %s after its sweep: %v\n", name, unlockErr)
			return
		}
	}
}

// shapeTemplateKey is the key of a shape's template: the first 16 hex of the SHA-256 of the counts
// file's bytes (after their length), the digest of the seed's executable and the migrated
// template's name. So a changed counts file, a changed build, an uncommitted change among them, or
// a new set of migrations makes a new key, and the same three find the template again.
func shapeTemplateKey(counts []byte, executable [sha256.Size]byte, migrated string) string {
	hash := sha256.New()
	fmt.Fprintf(hash, "%d\x00", len(counts))
	hash.Write(counts)
	hash.Write(executable[:])
	hash.Write([]byte(migrated))
	return hex.EncodeToString(hash.Sum(nil))[:16]
}

// shapeTemplatePrefix begins the name of each template of shape: dispatch_shape_, the shape's name
// with "-" as "_", and "_".
func shapeTemplatePrefix(shape string) string {
	return "dispatch_shape_" + strings.ReplaceAll(shape, "-", "_") + "_"
}

// shapeTemplateName is the name of shape's template of key.
func shapeTemplateName(shape, key string) string {
	return shapeTemplatePrefix(shape) + key
}

// shapeOfTemplate is the shape whose template name is, and false where name is no shape template's:
// a shape's prefix (shapeTemplatePrefix) and a key of 16 hex, nothing after.
func shapeOfTemplate(name string) (string, bool) {
	for shape := range shapeBounds {
		key, ok := strings.CutPrefix(name, shapeTemplatePrefix(shape))
		if ok && len(key) == 16 && strings.Trim(key, "0123456789abcdef") == "" {
			return shape, true
		}
	}
	return "", false
}

// shapeSubjects are the subjects of the shape counts names, from the counts alone, as a seed of
// them writes the subjects file (seedCounts): no value of it is read from a database.
func shapeSubjects(counts ShapeCounts) (ShapeSubjects, error) {
	if counts.isEmpty() {
		return emptySubjects(), nil
	}
	shape, err := newShapePlan(counts)
	if err != nil {
		return ShapeSubjects{}, err
	}
	return shape.subjects, nil
}

// fileDigest is the SHA-256 of the file at path.
func fileDigest(path string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return digest, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return digest, err
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

// connectServer opens the connection to server's postgres database on which a template or clone
// step takes its locks and runs its create, alter and drop statements, whatever database the URL
// names; setting is the flag that names the server, for an error to name. takeStepSlot reserves
// the entire step first: ServerTemplate holds another connection, and the seed opens pools too.
func connectServer(ctx context.Context, server url.URL, setting string) (*pgx.Conn, error) {
	admin := testdb.DatabaseURL(server, "postgres")
	config, err := pgx.ParseConfig(admin)
	if err != nil {
		return nil, pgdsn.ConnectError(setting, admin, err)
	}
	config.RuntimeParams["application_name"] = "dispatch-seed " + strconv.Itoa(os.Getpid())
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(setting, admin, err)
	}
	return conn, nil
}

// databaseExists reports whether a valid database named name is on conn's server: a drop stopped
// before its end leaves the database listed in pg_database, marked invalid (datconnlimit -2), and
// Postgres neither clones nor connects to it, so it counts as none.
func databaseExists(ctx context.Context, conn *pgx.Conn, name string) (bool, error) {
	var exists bool
	if err := conn.QueryRow(ctx, "select exists (select from pg_database where datname = $1 and datconnlimit <> -2)", name).Scan(&exists); err != nil {
		return false, fmt.Errorf("look for the database %s: %w", name, err)
	}
	return exists, nil
}

// databaseBytes is the bytes name holds on disk (pg_database_size), and nil where they could not
// be read, under ctx, the command's own, since a step past its bound still reports its template.
func databaseBytes(ctx context.Context, conn *pgx.Conn, name string) *int64 {
	var bytes int64
	if err := conn.QueryRow(ctx, "select pg_database_size($1)", name).Scan(&bytes); err != nil {
		return nil
	}
	return &bytes
}

// execWhileInUse runs statement on conn, and again, inUsePause apart and for up to inUseWindow,
// while Postgres refuses it because another session is on the database (SQLSTATE 55006).
func execWhileInUse(ctx context.Context, conn *pgx.Conn, statement string) error {
	deadline := time.Now().Add(inUseWindow)
	for {
		_, err := conn.Exec(ctx, statement)
		var pgError *pgconn.PgError
		if err == nil || !errors.As(err, &pgError) || pgError.Code != "55006" || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(inUsePause):
		}
	}
}

// cloneStatement is the create database that makes name a copy of template's files, not a copy
// through the write-ahead log (docs/testing.md, "A database a Go test creates").
func cloneStatement(name, template string) string {
	return "create database " + identifier(name) + " template " + identifier(template) + " strategy file_copy"
}

// identifier is name quoted as a Postgres identifier.
func identifier(name string) string {
	return pgx.Identifier{name}.Sanitize()
}
