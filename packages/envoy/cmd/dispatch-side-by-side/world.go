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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

type worldOptions struct {
	options
	name, dir   string
	selection   sidebyside.Selection
	binaries    [2]string
	env         []string
	holdsTables func(tables []string) error
	accepted    []acceptance
}

type worldRun struct {
	name    string
	log     *runLog
	tables  []string
	windows map[string]any
}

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

func runWorld(ctx context.Context, opts worldOptions, progress io.Writer) (ran worldRun, failed error) {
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
	recorder, err := startTest("the recorder", opts.binaries[comparison.Base], filepath.Join(envoyDir(opts.base), opts.recorders[comparison.Base]), sidebyside.RecordTest, sidebyside.RecordFlag, opts.dir,
		filepath.Join(opts.dir, "record.log"), opts.env)
	if err != nil {
		return worldRun{}, err
	}
	defer func() {
		switch err := recorder.stop(time.Minute); {
		case err == nil:
		case log.failedDrives() != "":
			say(progress, "%s: %v: the report names the drives that failed there", opts.name, err)
		default:
			failed = errors.Join(failed, fmt.Errorf("the recorder failed, so what it recorded may lack a part: %w", err))
		}
	}()
	if err := b.record(ctx, recorder, opts.dir, recordBounds{silence: opts.recordBound, beat: beat}, progress); err != nil {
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
		evidence: evidenceWriter(differing), private: private, world: opts.name}
	if err := r.sendAll(ctx, log.Requests); err != nil {
		return worldRun{}, err
	}
	ran = worldRun{log: log, tables: b.tables, windows: b.cmp.Spans()}
	log.Passed, log.TimeForms = b.cmp.Passed(), b.cmp.TimeForms()
	if log.Stopped != nil {
		say(progress, "%s: stopped at request %d, after which the %s never settled", opts.name, log.Stopped.Request, strings.Join(log.Stopped.Never, " and the "))
		return ran, nil
	}
	if err := b.compareLater(ctx, len(log.Requests), log); err != nil {
		return worldRun{}, err
	}
	log.Passed, log.TimeForms = b.cmp.Passed(), b.cmp.TimeForms()
	if err := b.stopSides(); err != nil {
		return worldRun{}, fmt.Errorf("a side failed as it stopped, after the last request: %w", err)
	}
	say(progress, "%s: ended; %d differences%s", opts.name, len(log.Differences), log.failedDrives())
	return ran, nil
}

type joined struct {
	log       *runLog
	tables    []string
	windows   map[string]any
	timeForms []comparison.Difference
}

type numbers struct{ first, count, end, world int }

func numbering(runs []worldRun) []numbers {
	end := 0
	for _, run := range runs {
		end += len(run.log.Requests)
	}
	of, first := make([]numbers, len(runs)), 0
	for k, run := range runs {
		of[k] = numbers{first: first, count: len(run.log.Requests), end: end, world: k}
		first += of[k].count
	}
	return of
}

func (n numbers) ofReport(at int) int { return min(n.ofWorld(at), n.end) }

func (n numbers) ofWorld(at int) int {
	switch {
	case at < 0:
		return at
	case at >= n.count:
		return n.end + n.world
	}
	return n.first + at
}

func joinRuns(runs []worldRun) joined {
	whole := joined{log: newRunLog(append(slices.Clone(notCoveredByDesign), unsetParts(runs)...)), windows: map[string]any{}}
	tables, numbered := map[string]bool{}, numbering(runs)
	passed := map[comparison.Passed]int{}
	var forms []comparison.TimeForm
	for k, run := range runs {
		number := numbered[k].ofReport
		for _, form := range run.log.TimeForms {
			form.Request = numbered[k].ofWorld(form.Request)
			forms = append(forms, form)
		}
		for _, at := range run.log.Passed {
			count := at.Count
			at.Count = 0
			if at.ByRequest {
				at.Request = number(at.Request)
			}
			passed[at] += count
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
		for entry, count := range run.log.Accepted {
			for len(whole.log.Accepted) <= entry {
				whole.log.Accepted = append(whole.log.Accepted, 0)
			}
			whole.log.Accepted[entry] += count
		}
		count := worldCount{World: run.name, Recorded: len(run.log.Requests), Base: run.log.Sent[comparison.Base], Head: run.log.Sent[comparison.Head]}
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
			if held := whole.log.Private[table]; held == [2]bool{} || private == [2]bool{true, true} {
				whole.log.Private[table] = private
			}
		}
		for _, table := range run.tables {
			tables[table] = true
		}
		if run.windows != nil {
			whole.windows[run.name] = run.windows
		}
	}
	timeForms, alone := comparison.TimeFormDifferences(forms)
	whole.timeForms = timeForms
	for _, found := range timeForms {
		found.Request = min(found.Request, len(whole.log.Requests))
		whole.log.Differences = append(whole.log.Differences, found)
	}
	for _, at := range alone {
		at.Count = 0
		passed[at]++
	}
	for at, count := range passed {
		at.Count = count
		whole.log.Passed = append(whole.log.Passed, at)
	}
	slices.SortFunc(whole.log.Passed, comparison.Passed.Order)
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

type both struct {
	admin     *pgx.Conn
	clones    [2]string
	addresses [2]string
	processes []*process
	sides     [2]*sideServers
	cmp       *comparer
	shapes    map[string]comparison.Table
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
		b.clones[which] = fmt.Sprintf("side_by_side_%s_%s", hex.EncodeToString(suffix), comparison.Side(which))
		b.sides[which] = newSide(comparison.Side(which))
	}
	return b, nil
}

type recordBounds struct{ silence, beat time.Duration }

func (b *both) record(ctx context.Context, recorder *process, dir string, bounds recordBounds, progress io.Writer) error {
	heard, cloned := time.Now(), false
	beaten, written := heard, int64(0)
	for {
		if requests, err := os.Stat(filepath.Join(dir, sidebyside.RequestsFile)); err == nil && requests.Size() != written {
			heard, written = time.Now(), requests.Size()
		}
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
			heard, cloned = time.Now(), true
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, sidebyside.RecordFile)); err == nil {
			return nil
		}
		if !recorder.running() {
			return fmt.Errorf("the recorder ended (%v) before it wrote its record, at %s; its log is %s", recorder.err, recordingPlace(dir), recorder.log)
		}
		switch now := time.Now(); {
		case now.Sub(heard) > bounds.silence:
			return fmt.Errorf("the recorder recorded no request for %s, at %s; its log is %s", bounds.silence, recordingPlace(dir), recorder.log)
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
	if err := cloneSeed(ctx, b.admin, b.server, world.Database, b.clones[comparison.Base], b.clones[comparison.Head]); err != nil {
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

func (b *both) serve(ctx context.Context, opts worldOptions, world sidebyside.World, log *runLog) error {
	b.cmp.SetGitHubTokenKey(world.GitHubTokenKey)
	var started [2]time.Time
	for which, root := range [2]string{opts.base, opts.head} {
		name := comparison.Side(which).String()
		serve := sidebyside.Serve{Form: sidebyside.Form, World: world, DatabaseURL: b.addresses[which],
			Ready: filepath.Join(opts.dir, "ready-"+name+".json"), ServerLog: filepath.Join(opts.dir, "server-"+name+".log")}
		path := filepath.Join(opts.dir, "serve-"+name+".json")
		if err := writePrivate(path, serve); err != nil {
			return err
		}
		defer os.Remove(path)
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
		path := filepath.Join(opts.dir, "ready-"+comparison.Side(which).String()+".json")
		if err := b.processes[which].waitFile(ctx, path, opts.bootBound); err != nil {
			return err
		}
		var ready sidebyside.Ready
		if err := readJSON(path, &ready); err != nil {
			return err
		}
		if ready.Form != sidebyside.Form {
			return fmt.Errorf("the %s's ready file is of form %d, and this run reads form %d", comparison.Side(which), ready.Form, sidebyside.Form)
		}
		s.servers, s.control, s.tagKey = ready.Servers, ready.Control, ready.TagKey
		if err := s.settle(ctx, client); err != nil {
			return fmt.Errorf("the %s's boot: %w", comparison.Side(which), err)
		}
		if _, err := s.published(ctx, client); err != nil {
			return fmt.Errorf("the %s's boot: %w", comparison.Side(which), err)
		}
		b.cmp.SetBootWindow(comparison.Side(which), comparison.Window{Started: started[which], Finished: time.Now()})
	}
	tables := map[string]bool{}
	var rows [2][]comparison.Change
	for which, s := range b.sides {
		var err error
		if b.watched[which], err = sidebyside.InstallChangeLog(ctx, s.pool); err != nil {
			return fmt.Errorf("the %s: %w", comparison.Side(which), err)
		}
		for _, table := range b.watched[which] {
			tables[table] = true
		}
		if rows[which], err = snapshot(ctx, s.pool, b.watched[which]); err != nil {
			return fmt.Errorf("the %s: %w", comparison.Side(which), err)
		}
	}
	b.tables = slices.Sorted(maps.Keys(tables))
	var err error
	if b.shapes, err = tableShapes(ctx, b.sides[comparison.Base].pool); err != nil {
		return err
	}
	b.charge(log, atBoot, comparison.AtBoot, rows)
	return nil
}

const atBoot = "(the servers' boot)"

func (b *both) charge(log *runLog, place string, at int, rows [2][]comparison.Change) {
	b.cmp.SetRequest(place, at)
	for _, found := range b.cmp.Rows(b.shapes, rows[comparison.Base], rows[comparison.Head]) {
		found.World = b.name
		log.Differences = append(log.Differences, found)
	}
}

func (b *both) compareLater(ctx context.Context, end int, log *runLog) error {
	var rows [2][]comparison.Change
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
	b.charge(log, afterLast, end, rows)
	return nil
}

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
