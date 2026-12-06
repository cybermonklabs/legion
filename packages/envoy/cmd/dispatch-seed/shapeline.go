package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// shapeLinePrefix begins the one line each template step that seeds, and each clone, prints:
// `shape-seed {json}` (shapeLine).
const shapeLinePrefix = "shape-seed "

// The steps a shape-seed line reports: the template step's seed of the shape's template, and a
// clone of that template into a stack's database.
const (
	stepSeed  = "seed"
	stepClone = "clone"
)

// boundScaleEnv names a number that multiplies every bound of shapeBounds. Only a test sets it, to
// prove that a step past its bound fails; the shape-seed line prints it where it is not 1.
const boundScaleEnv = "DISPATCH_SEED_BOUND_SCALE"

// shapeDiskEnv names the directory whose file system's free bytes a shape-seed line reports where
// the seed cannot read the server's data directory (shapeDiskOf). The browser harness runs a shape
// only on the binaries provider, whose data directory the seed reads, so it sets none; a caller whose
// server keeps its data where the seed cannot read it, such as a container, sets it.
const shapeDiskEnv = "DISPATCH_E2E_SHAPE_DISK"

// shapeBound is R5's bound of one shape: the most time its seed and a clone of its template take,
// and the most bytes its template holds on disk (pg_database_size).
type shapeBound struct {
	seed, clone   time.Duration
	templateBytes int64
}

// shapeBounds is R5's table of bounds, by shape and step, on the reference machine (the runner of
// CI's browser `alone` job). A gigabyte is 10^9 bytes, as the runner's 14 GB of disk is. `empty`,
// which R5 names no bound for, holds two rows and takes ci's, the smallest R5 names. The shapes it
// names are the ones the template step makes (--shape) and a clone copies.
var shapeBounds = map[string]shapeBound{
	"empty":          {seed: 2 * time.Minute, clone: 30 * time.Second, templateBytes: 1_000_000_000},
	"ci":             {seed: 2 * time.Minute, clone: 30 * time.Second, templateBytes: 1_000_000_000},
	"production":     {seed: 15 * time.Minute, clone: 2 * time.Minute, templateBytes: 2_000_000_000},
	"production-10x": {seed: 60 * time.Minute, clone: 5 * time.Minute, templateBytes: 5_000_000_000},
}

// shapeNames is the shapes of shapeBounds, in order, for a refusal to name.
func shapeNames() []string {
	names := make([]string, 0, len(shapeBounds))
	for name := range shapeBounds {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// boundScale is DISPATCH_SEED_BOUND_SCALE, 1 where it is unset, and an error where it is not a
// number above 0.
func boundScale() (float64, error) {
	raw := os.Getenv(boundScaleEnv)
	if raw == "" {
		return 1, nil
	}
	scale, err := strconv.ParseFloat(raw, 64)
	if err != nil || !(scale > 0) || math.IsInf(scale, 0) {
		return 0, fmt.Errorf("%s must be a number above 0, not %q", boundScaleEnv, raw)
	}
	return scale, nil
}

// shapeLine is one shape-seed line: the shape, the step, the database the step made (the shape's
// template, or the clone), the seconds the step took, the bytes the shape's template holds on disk,
// the step's bounds as it was held to them, and the free bytes of the disk that holds the server's
// data before and after the step. TemplateBytes is null where the step ended before its template
// was made; FreeBefore and FreeAfter are null where neither the server's data directory nor
// DISPATCH_E2E_SHAPE_DISK could be read, and FreeUnread then says why. BoundScale is
// DISPATCH_SEED_BOUND_SCALE, printed where it is not 1.
type shapeLine struct {
	Shape         string   `json:"shape"`
	Step          string   `json:"step"`
	Database      string   `json:"database"`
	Seconds       float64  `json:"seconds"`
	TemplateBytes *int64   `json:"template_bytes"`
	BoundSeconds  float64  `json:"bound_seconds"`
	BoundBytes    int64    `json:"bound_bytes"`
	FreeBefore    *int64   `json:"free_before"`
	FreeAfter     *int64   `json:"free_after"`
	FreeUnread    string   `json:"free_unread,omitempty"`
	BoundScale    *float64 `json:"bound_scale,omitempty"`
}

// boundedStep is one step a shape-seed line reports, from its start: its shape and step, its
// bounds times the scale, the disk it reads the free bytes of, and those bytes at its start. A
// step runs under a context that ends at its time's bound (deadline), so a wait of the step, the
// server's migrated template's among them, ends there too: outside a test binary no -timeout
// bounds storetest's waits.
type boundedStep struct {
	shape, step string
	scale       float64
	bound       time.Duration
	bytes       int64
	began       time.Time
	disk        shapeDisk
	freeBefore  *int64
	unread      string
}

// startStep starts step of shape, whose bounds are bound's, each times DISPATCH_SEED_BOUND_SCALE.
func startStep(shape, step string, bound shapeBound, scale float64) *boundedStep {
	limit := bound.seed
	if step == stepClone {
		limit = bound.clone
	}
	return &boundedStep{
		shape: shape, step: step, scale: scale,
		bound: time.Duration(float64(limit) * scale), bytes: int64(float64(bound.templateBytes) * scale),
		began: time.Now(),
	}
}

// deadline is the moment the step passes its time's bound.
func (s *boundedStep) deadline() time.Time {
	return s.began.Add(s.bound)
}

// readDisk finds the disk the step reports (shapeDiskOf, on conn) and reads its free bytes before
// the step's work.
func (s *boundedStep) readDisk(ctx context.Context, conn *pgx.Conn) {
	s.disk = shapeDiskOf(ctx, conn)
	s.freeBefore, s.unread = s.disk.free()
}

// report prints the step's shape-seed line, of database and the shape template's bytes
// (templateBytes, nil where it was not made), the step having taken took, and then a line for each
// bound it passed, `shape-seed: <shape> <step> over its bound: <what> <value> > <bound>`, to
// stderr. It answers whether the step passed a bound.
func (s *boundedStep) report(stdout, stderr io.Writer, database string, took time.Duration, templateBytes *int64) bool {
	freeAfter, unread := s.disk.free()
	if s.unread != "" {
		unread = s.unread
	}
	line := shapeLine{
		Shape: s.shape, Step: s.step, Database: database,
		Seconds:       math.Round(took.Seconds()*1000) / 1000,
		TemplateBytes: templateBytes,
		BoundSeconds:  s.bound.Seconds(), BoundBytes: s.bytes,
		FreeBefore: s.freeBefore, FreeAfter: freeAfter,
	}
	if s.freeBefore == nil || freeAfter == nil {
		line.FreeUnread = unread
	}
	if s.scale != 1 {
		line.BoundScale = &s.scale
	}
	encoded, err := json.Marshal(line)
	if err != nil {
		// A shapeLine holds numbers and strings alone, which always encode.
		panic("dispatch-seed: encode a shape-seed line: " + err.Error())
	}
	fmt.Fprintf(stdout, "%s%s\n", shapeLinePrefix, encoded)
	over := s.overTime(stderr, took)
	if templateBytes != nil && *templateBytes > s.bytes {
		fmt.Fprintf(stderr, "shape-seed: %s %s over its bound: template_bytes %d > %d\n", s.shape, s.step, *templateBytes, s.bytes)
		over = true
	}
	return over
}

// overTime prints `shape-seed: <shape> <step> over its bound: seconds <took> > <bound>` to stderr
// where took passes the step's time's bound, and answers whether it did.
func (s *boundedStep) overTime(stderr io.Writer, took time.Duration) bool {
	if took <= s.bound {
		return false
	}
	fmt.Fprintf(stderr, "shape-seed: %s %s over its bound: seconds %s > %s\n", s.shape, s.step, seconds(took), seconds(s.bound))
	return true
}

// seconds is d in seconds, to the millisecond, with no trailing zero.
func seconds(d time.Duration) string {
	return strconv.FormatFloat(math.Round(d.Seconds()*1000)/1000, 'f', -1, 64)
}

// shapeDisk is the directory whose file system's free bytes a shape-seed line reports, or, where
// there is none, why.
type shapeDisk struct {
	directory string
	unread    string
}

// shapeDiskOf is the disk a step reports: the server's data directory, as SHOW data_directory on
// conn names it, where the seed can read it with statfs; otherwise the directory
// DISPATCH_E2E_SHAPE_DISK names, which the harness sets to the stack's data directory, where it
// can; otherwise none, and why neither could be read. A login that is neither a superuser nor a
// member of pg_read_all_settings may not read data_directory, and a server on another machine or in
// another container has its data directory on a file system the seed does not see.
func shapeDiskOf(ctx context.Context, conn *pgx.Conn) shapeDisk {
	var directory, unread string
	if err := conn.QueryRow(ctx, "show data_directory").Scan(&directory); err != nil {
		unread = "SHOW data_directory: " + err.Error()
	} else if _, err := freeBytes(directory); err != nil {
		unread = fmt.Sprintf("statfs of the data directory %s: %v", directory, err)
	} else {
		return shapeDisk{directory: directory}
	}
	named := os.Getenv(shapeDiskEnv)
	if named == "" {
		return shapeDisk{unread: unread + "; " + shapeDiskEnv + " is unset"}
	}
	if _, err := freeBytes(named); err != nil {
		return shapeDisk{unread: fmt.Sprintf("%s; statfs of %s, %s: %v", unread, shapeDiskEnv, named, err)}
	}
	return shapeDisk{directory: named}
}

// free is the disk's free bytes now, or nil and why they could not be read.
func (d shapeDisk) free() (*int64, string) {
	if d.directory == "" {
		return nil, d.unread
	}
	free, err := freeBytes(d.directory)
	if err != nil {
		return nil, fmt.Sprintf("statfs of %s: %v", d.directory, err)
	}
	return &free, ""
}

// freeBytes is the bytes of directory's file system that a process which is not root may still
// write, read with statfs.
func freeBytes(directory string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(directory, &stat); err != nil {
		return 0, err
	}
	// The fields' widths and signs differ by platform.
	return int64(uint64(stat.Bavail) * uint64(stat.Bsize)), nil
}
