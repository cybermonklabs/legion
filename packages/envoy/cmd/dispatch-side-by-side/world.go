package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// worldOptions are what the run of one world needs: the run's own options, the world's name, the
// directory it writes to, the routes it sends, each side's binary, and the check that the servers'
// tables hold what the subject names.
type worldOptions struct {
	options
	name, dir   string
	selection   sidebyside.Selection
	binaries    [2]string
	env         []string
	holdsTables func(tables []string) error
	accepted    []acceptance
}

// worldRun is what the run of one world found: its requests are numbered from 0.
type worldRun struct {
	name    string
	log     *runLog
	tables  []string
	windows map[string]any
}

// runWorlds runs each world of names at once and answers what each found, in the order of names. A
// world that fails ends the others.
func runWorlds(ctx context.Context, names []string, run func(ctx context.Context, k int, name string) (worldRun, error)) ([]worldRun, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	runs := make([]worldRun, len(names))
	var running sync.WaitGroup
	for k, name := range names {
		running.Go(func() {
			found, err := run(ctx, k, name)
			if err != nil {
				cancel(fmt.Errorf("the world %q: %w", name, err))
			}
			found.name = name
			runs[k] = found
		})
	}
	running.Wait()
	return runs, context.Cause(ctx)
}

// runWorld records the world's requests on the base's binary, serves the world on both sides, each
// on its own clone of the seed, sends both the same requests and compares them.
func runWorld(ctx context.Context, opts worldOptions, progress io.Writer) (worldRun, error) {
	log := newRunLog(nil)
	if err := os.MkdirAll(opts.dir, 0o755); err != nil {
		return worldRun{}, err
	}
	if err := writeJSON(filepath.Join(opts.dir, sidebyside.SelectionFile), opts.selection); err != nil {
		return worldRun{}, err
	}
	b, err := newBoth(ctx, opts)
	if err != nil {
		return worldRun{}, err
	}
	defer b.close(progress)
	log.Accepted = b.cmp.counted
	recorder, err := startTest("the recorder", opts.binaries[sidebyside.ComparisonBase], filepath.Join(envoyDir(opts.base), opts.recorders[sidebyside.ComparisonBase]), sidebyside.RecordTest, sidebyside.RecordFlag, opts.dir,
		filepath.Join(opts.dir, "record.log"), opts.env)
	if err != nil {
		return worldRun{}, err
	}
	defer recorder.stop(time.Minute)
	if err := b.record(ctx, recorder, opts.dir, recordBounds{world: opts.recordBound, beat: beat}, progress); err != nil {
		return worldRun{}, err
	}
	var record sidebyside.Record
	if err := readJSON(filepath.Join(opts.dir, sidebyside.RecordFile), &record); err != nil {
		return worldRun{}, err
	}
	if record.Form != sidebyside.Form {
		return worldRun{}, fmt.Errorf("the recording is of form %d, and this run reads form %d", record.Form, sidebyside.Form)
	}
	log.Unbuilt, log.Unmade = record.Unbuilt, record.Unmade
	if record.World == nil {
		return worldRun{log: log}, nil
	}
	log.Unset = record.World.Unset
	if log.Requests, err = readRequests(filepath.Join(opts.dir, sidebyside.RequestsFile)); err != nil {
		return worldRun{}, err
	}
	say(progress, "%s: recorded %d requests%s: %s", opts.name, len(log.Requests), log.failedDrives(), kindsSaid(log.Requests))
	if err := b.serve(ctx, opts, *record.World, log); err != nil {
		return worldRun{}, err
	}
	if err := opts.holdsTables(b.tables); err != nil {
		return worldRun{}, err
	}
	private, err := b.privateSeeds(ctx, log)
	if err != nil {
		return worldRun{}, err
	}
	keys := map[string]*ecdsa.PrivateKey{}
	for name, text := range record.Keys {
		if keys[name], err = parseKey(text); err != nil {
			return worldRun{}, fmt.Errorf("the recording's key %q: %w", name, err)
		}
	}
	say(progress, "%s: both sides serve it; sending", opts.name)
	differing, err := os.Create(filepath.Join(opts.dir, differingFile))
	if err != nil {
		return worldRun{}, err
	}
	defer differing.Close()
	r := &runner{cmp: b.cmp, client: newClient(), sides: b.sides, shapes: b.shapes, keys: keys, origin: record.World.Origin, log: log, progress: progress,
		evidence: evidenceWriter(differing), private: private}
	if err := r.sendAll(ctx, log.Requests); err != nil {
		return worldRun{}, err
	}
	ran := worldRun{log: log, tables: b.tables, windows: b.cmp.Spans()}
	if log.Stopped != nil {
		say(progress, "%s: stopped at request %d, after which the %s never settled", opts.name, log.Stopped.Request, strings.Join(log.Stopped.Never, " and the "))
		return ran, nil
	}
	if err := b.compareLater(ctx, len(log.Requests), log); err != nil {
		return worldRun{}, err
	}
	if err := b.stopSides(); err != nil {
		return worldRun{}, fmt.Errorf("a side failed as it stopped, after the last request: %w", err)
	}
	say(progress, "%s: ended; %d differences%s", opts.name, len(log.Differences), log.failedDrives())
	return ran, nil
}

// joined is the worlds' runs as one: its requests are the worlds' in turn, numbered through.
type joined struct {
	log     *runLog
	tables  []string
	windows map[string]any
}

func joinRuns(runs []worldRun) joined {
	whole := joined{log: newRunLog(append(slices.Clone(notCoveredByDesign), unsetParts(runs)...)), windows: map[string]any{}}
	tables, end := map[string]bool{}, 0
	for _, run := range runs {
		end += len(run.log.Requests)
	}
	for _, run := range runs {
		first := len(whole.log.Requests)
		number := func(at int) int {
			switch {
			case at < 0:
				return at
			case at >= len(run.log.Requests):
				return end
			}
			return first + at
		}
		for _, found := range run.log.Differences {
			found.Request = number(found.Request)
			whole.log.Differences = append(whole.log.Differences, found)
		}
		for _, served := range run.log.ServedOtherwise {
			served.Request = number(served.Request)
			whole.log.ServedOtherwise = append(whole.log.ServedOtherwise, served)
		}
		for _, unheld := range run.log.Unheld {
			unheld.Request = number(unheld.Request)
			whole.log.Unheld = append(whole.log.Unheld, unheld)
		}
		for _, list := range run.log.Emptied {
			list.Request = number(list.Request)
			whole.log.Emptied = append(whole.log.Emptied, list)
		}
		for _, row := range run.log.Rewritten {
			row.Request = number(row.Request)
			whole.log.Rewritten = append(whole.log.Rewritten, row)
		}
		whole.log.Moved += run.log.Moved
		for k, count := range run.log.Accepted {
			for len(whole.log.Accepted) <= k {
				whole.log.Accepted = append(whole.log.Accepted, 0)
			}
			whole.log.Accepted[k] += count
		}
		count := worldCount{World: run.name, Recorded: len(run.log.Requests), Base: run.log.Sent[sidebyside.ComparisonBase], Head: run.log.Sent[sidebyside.ComparisonHead]}
		if run.log.Stopped != nil {
			stopped := *run.log.Stopped
			count.Recorded += stopped.Unsent
			stopped.Request = number(stopped.Request)
			count.Stopped = &stopped
		}
		whole.log.Worlds = append(whole.log.Worlds, count)
		whole.log.Requests = append(whole.log.Requests, run.log.Requests...)
		maps.Copy(whole.log.Changed, run.log.Changed)
		whole.log.Unbuilt = append(whole.log.Unbuilt, run.log.Unbuilt...)
		whole.log.Unmade = append(whole.log.Unmade, run.log.Unmade...)
		whole.log.Answered = append(whole.log.Answered, run.log.Answered...)
		maps.Copy(whole.log.NoPath, run.log.NoPath)
		for route, owed := range run.log.Owed {
			if whole.log.Owed[route] == nil {
				whole.log.Owed[route] = map[string]bool{}
			}
			maps.Copy(whole.log.Owed[route], owed)
		}
		for table, private := range run.log.Private {
			held := whole.log.Private[table]
			whole.log.Private[table] = [2]bool{held[sidebyside.ComparisonBase] || private[sidebyside.ComparisonBase], held[sidebyside.ComparisonHead] || private[sidebyside.ComparisonHead]}
		}
		for _, table := range run.tables {
			tables[table] = true
		}
		if run.windows != nil {
			whole.windows[run.log.Requests[0].World] = run.windows
		}
	}
	whole.tables = slices.Sorted(maps.Keys(tables))
	return whole
}

func readRequests(path string) ([]sidebyside.Request, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var requests []sidebyside.Request
	decoder := json.NewDecoder(bufio.NewReader(file))
	for {
		var request sidebyside.Request
		if err := decoder.Decode(&request); errors.Is(err, io.EOF) {
			return requests, nil
		} else if err != nil {
			return nil, fmt.Errorf("read the requests: %w", err)
		}
		requests = append(requests, request)
	}
}

// both is the two served sides of one world: the clones they serve, their processes, and what the
// run read of the clones once both had booted.
type both struct {
	admin     *pgx.Conn
	clones    [2]string
	addresses [2]string
	processes []*process
	sides     [2]*sideServers
	cmp       *comparer
	shapes    map[string]sidebyside.ComparisonTable
	watched   [2][]string
	tables    []string
	name      string
	server    string
}

func newBoth(ctx context.Context, opts worldOptions) (*both, error) {
	admin, err := pgx.Connect(ctx, opts.databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to the database server: %w", err)
	}
	if err := checkDumpClient(ctx, admin); err != nil {
		_ = admin.Close(ctx)
		return nil, err
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return nil, err
	}
	b := &both{admin: admin, name: opts.name, server: opts.databaseURL, cmp: newComparer()}
	b.cmp.accepted, b.cmp.counted = opts.accepted, make([]int, len(opts.accepted))
	for which := range b.sides {
		b.clones[which] = fmt.Sprintf("side_by_side_%s_%s", hex.EncodeToString(suffix), sidebyside.ComparisonSide(which))
		b.sides[which] = newSide(sidebyside.ComparisonSide(which))
	}
	return b, nil
}

// recordBounds are how long the recorder may take to build the world and, from the copy of its
// seed, to record it (world), and how often the run says where the recorder is (beat).
type recordBounds struct{ world, beat time.Duration }

// record copies the world's database, the seed, as the recorder writes that it has built the world
// and before it runs any drive there, and waits until the recorder has written its record. Each beat
// it says where the recorder is: its last drive, from its progress file, and how many requests it has
// written. A recorder that runs past its bound ends the run, naming that place.
func (b *both) record(ctx context.Context, recorder *process, dir string, bounds recordBounds, progress io.Writer) error {
	started, cloned := time.Now(), false
	beaten := started
	for {
		if _, err := os.Stat(filepath.Join(dir, sidebyside.WorldFile)); err == nil && !cloned {
			var world sidebyside.World
			if err := readJSON(filepath.Join(dir, sidebyside.WorldFile), &world); err != nil {
				return err
			}
			if err := b.cloneWorld(ctx, world); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, sidebyside.ClonedFile), nil, 0o644); err != nil {
				return err
			}
			say(progress, "%s: copied the seed", b.name)
			started, cloned = time.Now(), true
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, sidebyside.RecordFile)); err == nil {
			return nil
		}
		if !recorder.running() {
			return fmt.Errorf("the recorder ended (%v) before it wrote its record, at %s; its log is %s", recorder.err, recordingPlace(dir), recorder.log)
		}
		switch now := time.Now(); {
		case now.Sub(started) > bounds.world:
			return fmt.Errorf("the recorder spent more than %s on the world, at %s; its log is %s", bounds.world, recordingPlace(dir), recorder.log)
		case now.Sub(beaten) >= bounds.beat:
			say(progress, "%s: recording: %s", b.name, recordingPlace(dir))
			beaten = now
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-recorder.ended:
		case <-time.After(min(time.Second, bounds.beat)):
		}
	}
}

// recordingPlace answers where the recorder is: the last line of its progress file and the count
// of the requests it has written.
func recordingPlace(dir string) string {
	place := "no drive started"
	if logged, err := os.ReadFile(filepath.Join(dir, sidebyside.ProgressFile)); err == nil {
		if lines := strings.Split(strings.TrimSpace(string(logged)), "\n"); lines[len(lines)-1] != "" {
			place = lines[len(lines)-1]
		}
	}
	written := 0
	if requests, err := os.ReadFile(filepath.Join(dir, sidebyside.RequestsFile)); err == nil {
		written = bytes.Count(requests, []byte("\n"))
	}
	return fmt.Sprintf("%s; %d requests written", place, written)
}

func (b *both) cloneWorld(ctx context.Context, world sidebyside.World) error {
	if err := cloneSeed(ctx, b.admin, b.server, world.Database, b.clones[sidebyside.ComparisonBase], b.clones[sidebyside.ComparisonHead]); err != nil {
		return err
	}
	for which, name := range b.clones {
		address, err := databaseURL(b.server, name)
		if err != nil {
			return err
		}
		if b.sides[which].pool, err = pgxpool.New(ctx, address); err != nil {
			return fmt.Errorf("connect to %s: %w", name, err)
		}
		if err := prepareClone(ctx, b.sides[which].pool); err != nil {
			return fmt.Errorf("prepare %s: %w", name, err)
		}
		b.addresses[which] = address
	}
	return nil
}

// serve starts each side's server on its clone, waits for both to boot and settle, adds the change
// log to each clone and compares the two clones whole, as their boots left them.
func (b *both) serve(ctx context.Context, opts worldOptions, world sidebyside.World, log *runLog) error {
	b.cmp.SetGitHubTokenKey(world.GitHubTokenKey)
	var started [2]time.Time
	for which, root := range [2]string{opts.base, opts.head} {
		name := sidebyside.ComparisonSide(which).String()
		serve := sidebyside.Serve{Form: sidebyside.Form, World: world, DatabaseURL: b.addresses[which],
			Ready: filepath.Join(opts.dir, "ready-"+name+".json"), ServerLog: filepath.Join(opts.dir, "server-"+name+".log")}
		path := filepath.Join(opts.dir, "serve-"+name+".json")
		if err := writeJSON(path, serve); err != nil {
			return err
		}
		started[which] = time.Now()
		served, err := startTest("the "+name, opts.binaries[which], filepath.Join(envoyDir(root), opts.recorders[which]), sidebyside.ServeTest, sidebyside.ServeFlag, path,
			filepath.Join(opts.dir, "serve-"+name+".log"), opts.env)
		if err != nil {
			return err
		}
		b.processes = append(b.processes, served)
	}
	client := newClient()
	for which, s := range b.sides {
		path := filepath.Join(opts.dir, "ready-"+sidebyside.ComparisonSide(which).String()+".json")
		if err := b.processes[which].waitFile(ctx, path, opts.bootBound); err != nil {
			return err
		}
		var ready sidebyside.Ready
		if err := readJSON(path, &ready); err != nil {
			return err
		}
		if ready.Form != sidebyside.Form {
			return fmt.Errorf("the %s's ready file is of form %d, and this run reads form %d", sidebyside.ComparisonSide(which), ready.Form, sidebyside.Form)
		}
		s.servers, s.control, s.tagKey = ready.Servers, ready.Control, ready.TagKey
		if err := s.settle(ctx, client); err != nil {
			return fmt.Errorf("the %s's boot: %w", sidebyside.ComparisonSide(which), err)
		}
		if _, err := s.published(ctx, client); err != nil {
			return fmt.Errorf("the %s's boot: %w", sidebyside.ComparisonSide(which), err)
		}
		b.cmp.SetBootWindow(sidebyside.ComparisonSide(which), sidebyside.ComparisonWindow{Started: started[which], Finished: time.Now()})
	}
	tables := map[string]bool{}
	var rows [2][]sidebyside.ComparisonChange
	for which, s := range b.sides {
		var err error
		if b.watched[which], err = sidebyside.InstallChangeLog(ctx, s.pool); err != nil {
			return fmt.Errorf("the %s: %w", sidebyside.ComparisonSide(which), err)
		}
		for _, table := range b.watched[which] {
			tables[table] = true
		}
		if rows[which], err = snapshot(ctx, s.pool, b.watched[which]); err != nil {
			return fmt.Errorf("the %s: %w", sidebyside.ComparisonSide(which), err)
		}
	}
	b.tables = slices.Sorted(maps.Keys(tables))
	var err error
	if b.shapes, err = tableShapes(ctx, b.sides[sidebyside.ComparisonBase].pool); err != nil {
		return err
	}
	b.charge(log, sidebyside.ComparisonAtBoot, rows)
	return nil
}

// charge compares rows of whole tables, and charges what differs to at.
func (b *both) charge(log *runLog, at int, rows [2][]sidebyside.ComparisonChange) {
	for _, found := range b.cmp.Rows(at, b.shapes, rows[sidebyside.ComparisonBase], rows[sidebyside.ComparisonHead]) {
		found.World = b.name
		log.Differences = append(log.Differences, found)
	}
}

// compareLater compares the tables a server made during the run, which no trigger watched, whole.
func (b *both) compareLater(ctx context.Context, end int, log *runLog) error {
	var rows [2][]sidebyside.ComparisonChange
	for which, s := range b.sides {
		tables, err := sidebyside.PublicTables(ctx, s.pool)
		if err != nil {
			return err
		}
		later := slices.DeleteFunc(tables, func(table string) bool { return slices.Contains(b.watched[which], table) })
		if rows[which], err = snapshot(ctx, s.pool, later); err != nil {
			return err
		}
	}
	b.charge(log, end, rows)
	return nil
}

// stopSides stops each side's binary and fails if one ended otherwise than with its test passed, so
// a crash past the last request fails the run.
func (b *both) stopSides() error {
	var failed []error
	for _, served := range b.processes {
		if err := served.stop(time.Minute); err != nil {
			failed = append(failed, err)
		}
	}
	b.processes = nil
	return errors.Join(failed...)
}

func (b *both) close(progress io.Writer) {
	if err := b.stopSides(); err != nil {
		say(progress, "%s: %v", b.name, err)
	}
	ctx := context.Background()
	for which, s := range b.sides {
		if s.pool != nil {
			s.pool.Close()
		}
		if err := dropDatabase(ctx, b.admin, b.clones[which]); err != nil {
			say(progress, "%s: drop %s: %v", b.name, b.clones[which], err)
		}
	}
	_ = b.admin.Close(ctx)
}

// unsetParts names the parts of the server that no world which sent a request has: such a part answers
// alike on both sides whatever the head did to it.
func unsetParts(runs []worldRun) []notCovered {
	var unset []string
	first := true
	for _, run := range runs {
		if len(run.log.Requests) == 0 {
			continue
		}
		if first {
			unset, first = slices.Clone(run.log.Unset), false
		}
		unset = slices.DeleteFunc(unset, func(part string) bool { return !slices.Contains(run.log.Unset, part) })
	}
	if len(unset) == 0 {
		return nil
	}
	slices.Sort(unset)
	return []notCovered{{What: "what a part of the server does that no world turns on",
		Why: "each world's server is built with these fields of the server's Deps unset, on both sides: " + strings.Join(unset, ", ")}}
}

// failedDrives says, for a line of the run's progress, how many drives of a world failed as they were
// recorded, and nothing where none did: a world with none of their requests ends with no difference too.
func (log *runLog) failedDrives() string {
	failed := 0
	for _, drive := range log.Unbuilt {
		if drive.Failed {
			failed++
		}
	}
	if failed == 0 {
		return ""
	}
	return fmt.Sprintf("; %d DRIVES FAILED as they were recorded, so neither side was sent them and the run fails", failed)
}
