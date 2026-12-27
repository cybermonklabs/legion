package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// A record is one directory of JSON files, one reading each, as collect writes it and evaluate
// judges it. A file that is absent is a reading the record lacks, which fails the evaluation; an
// empty list inside a present file is a reading that found nothing.
const (
	fileMeta        = "record.json"
	fileAges        = "ages.json"
	fileSharedAges  = "shared-ages.json"
	fileXIDs        = "xids.json"
	fileWraparounds = "wraparounds.json"
	fileActivity    = "activity.json"
	fileWriteCounts = "write-counts.json"
	fileSearches    = "searches.json"
	fileIndexScans  = "index-scans.json"
	fileServerLines = "server-lines.json"
	fileReleases    = "releases.json"
	fileStatements  = "statements.json"
	filePlans       = "plans.json"
	fileGrowth      = "growth.json"
	filePlatform    = "platform.json"
)

// Meta is what the record knows that no line or series gives: the release, the table, when the
// cycle became due (the index_upkeep record's own time), and the bounds the acceptance runs under.
type Meta struct {
	Check   string `json:"check"`
	Table   string `json:"table"`
	Release string `json:"release"`
	// DeployAt is when the release that holds R5 to R10 first served.
	DeployAt time.Time `json:"deploy_at"`
	// From is when the acceptance starts: the deploy, or the end of a wraparound vacuum of a
	// relation the freeze may vacuum that began before the deploy and ran on past it.
	From time.Time `json:"from"`
	// CycleDueAt is the time the table's first cycle became due, from index_upkeep_tables.
	CycleDueAt time.Time `json:"cycle_due_at"`
	// WatchInterval is one interval of a release's lock watch, which a migration may wait on a
	// maintenance backend for at most.
	WatchInterval Duration `json:"watch_interval"`
	// CollectedAt is the end of the record: the end of the traffic window, or the deadline where
	// the cycle had not ended by then.
	CollectedAt time.Time `json:"collected_at"`
}

// AgeReading is one relation's age at one time: a row of a daily catalog read, the older of the
// relation's own age and its TOAST table's.
type AgeReading struct {
	ReadAt   time.Time `json:"read_at"`
	Relation string    `json:"relation"`
	// Kind is pg_class.relkind: r, m or t.
	Kind string `json:"kind"`
	Age  int64  `json:"age"`
}

// Ages is the daily catalog reads: each relation the freeze may vacuum as Dispatch's login and its
// TOAST table (sqlAges), read once each UTC day; or, for shared-ages.json, the shared catalogs.
type Ages struct {
	Readings []AgeReading `json:"readings"`
}

// XIDPoint is the transaction IDs the instance assigned, or the bytes it wrote, from Start to End:
// one aligned point of Cloud Monitoring's delta series.
type XIDPoint struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Value int64     `json:"value"`
}

// XIDs is database/postgresql/transaction_id_count with action assigned.
type XIDs struct {
	Metric string     `json:"metric"`
	Action string     `json:"action"`
	Points []XIDPoint `json:"points"`
}

// ActivityRow is one session of legion_read.activity(), the read login's view of
// pg_stat_activity, as the daily read keeps it: who it is, what it is doing, since when, and how
// far back its snapshot holds the removable cutoff. The query text is not kept.
type ActivityRow struct {
	PID         int32      `json:"pid"`
	Database    string     `json:"database"`
	User        string     `json:"user"`
	Application string     `json:"application"`
	State       string     `json:"state"`
	XactStart   *time.Time `json:"xact_start"`
	XminAge     *int64     `json:"xmin_age"`
}

// ActivityRead is one daily read of legion_read.activity().
type ActivityRead struct {
	ReadAt time.Time     `json:"read_at"`
	Rows   []ActivityRow `json:"rows"`
}

// Activity is the daily reads of legion_read.activity().
type Activity struct {
	Reads []ActivityRead `json:"reads"`
}

// Wraparound is one automatic vacuum to prevent wraparound that the instance log names.
type Wraparound struct {
	Relation  string    `json:"relation"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Line      string    `json:"line"`
}

// Wraparounds is the instance log's wraparound vacuums from ReadFrom to ReadTo.
type Wraparounds struct {
	ReadFrom time.Time    `json:"read_from"`
	ReadTo   time.Time    `json:"read_to"`
	Vacuums  []Wraparound `json:"vacuums"`
}

// ClassHour is the committed writes of one class to the table in one UTC hour: the sum of
// embeddings_write_counts' rows of that class whose transaction started in that hour. A class with
// no row in an hour wrote nothing of that class; an hour of the cycle, or a day of the seven before
// it, that holds no row of any class is a missing reading.
type ClassHour struct {
	Hour  time.Time `json:"hour"`
	Class string    `json:"class"`
	N     int64     `json:"n"`
}

// WriteCounts is the hourly committed writes of the seven days before the cycle and of each hour
// of the cycle, read from embeddings_write_counts. CoverageStart is the triggers' recorded install
// time: before it the table counted nothing.
type WriteCounts struct {
	CoverageStart *time.Time  `json:"coverage_start"`
	BaselineFrom  *time.Time  `json:"baseline_from"`
	BaselineTo    *time.Time  `json:"baseline_to"`
	CycleFrom     time.Time   `json:"cycle_from"`
	CycleTo       time.Time   `json:"cycle_to"`
	Hours         []ClassHour `json:"hours"`
}

// StepTiming is one search step's times in an hour, in microseconds.
type StepTiming struct {
	Count int64 `json:"count"`
	P50US int64 `json:"p50_us"`
	P90US int64 `json:"p90_us"`
	MaxUS int64 `json:"max_us"`
}

// SearchHour is the search records of one UTC hour: how many searches, how many failed, timed out
// or fell back past the meaning statement's bound, and how many of them showed any of the three
// (Bad, each record counted once), with each step's times.
type SearchHour struct {
	Hour           time.Time             `json:"hour"`
	Total          int64                 `json:"total"`
	Failed         int64                 `json:"failed"`
	TimedOut       int64                 `json:"timed_out"`
	MeaningTimeout int64                 `json:"meaning_timeout"`
	Bad            int64                 `json:"bad"`
	Steps          map[string]StepTiming `json:"steps"`
}

// Searches is GET /api/v1/search-records for the cycle's hours and the same hours of the seven
// days before it, by hour. An hour of the seven days with no entry held no search; an hour of the
// cycle with none is a missing reading.
type Searches struct {
	BaselineFrom *time.Time   `json:"baseline_from"`
	BaselineTo   *time.Time   `json:"baseline_to"`
	CycleFrom    time.Time    `json:"cycle_from"`
	CycleTo      time.Time    `json:"cycle_to"`
	Hours        []SearchHour `json:"hours"`
}

// IndexScan is one reading of an index's idx_scan in pg_stat_user_indexes. Index is qualified,
// <schema>.<index>, and names the logical index across the change of OID a rebuild makes.
type IndexScan struct {
	ReadAt  time.Time `json:"read_at"`
	Index   string    `json:"index"`
	OID     uint32    `json:"oid"`
	IdxScan int64     `json:"idx_scan"`
}

// IndexScans is every idx_scan reading of the table's indexes in the traffic window.
type IndexScans struct {
	Readings []IndexScan `json:"readings"`
}

// ServerLine is one line the server logged, as Cloud Logging keeps its text: its time, level and
// message, and its other fields by name.
type ServerLine struct {
	At      time.Time         `json:"at"`
	Level   string            `json:"level"`
	Message string            `json:"msg"`
	Fields  map[string]string `json:"fields"`
}

// ServerLines is the server's lines of the index upkeep and the freeze from ReadFrom to ReadTo.
type ServerLines struct {
	ReadFrom time.Time    `json:"read_from"`
	ReadTo   time.Time    `json:"read_to"`
	Lines    []ServerLine `json:"lines"`
}

// Wait is one wait of a release's migration on another backend, as its lock watch read it.
type Wait struct {
	At          time.Time `json:"at"`
	Waiter      string    `json:"waiter"`
	Blocker     string    `json:"blocker"`
	Maintenance bool      `json:"maintenance"`
	Waited      Duration  `json:"waited"`
}

// Release is one release applied from the deploy to the record's end, with its apply result
// (applied, or failed) and its migration's waits.
type Release struct {
	Commit    string    `json:"commit"`
	AppliedAt time.Time `json:"applied_at"`
	Outcome   string    `json:"outcome"`
	Waits     []Wait    `json:"waits"`
	Lines     []string  `json:"lines"`
}

// Releases is every release applied from the deploy to the record's end.
type Releases struct {
	Releases []Release `json:"releases"`
}

// Statement is one statement the check ran on the instance, at the time it began. CanScan marks
// one that can scan a measured index: an EXPLAIN (ANALYZE), or a read of embeddings' or
// meaning_vectors' rows. Evaluate also reads the text, so a statement marked wrongly is caught.
type Statement struct {
	At      time.Time `json:"at"`
	Purpose string    `json:"purpose"`
	SQL     string    `json:"sql"`
	CanScan bool      `json:"can_scan_measured_index"`
}

// Statements is every statement the check ran on the instance.
type Statements struct {
	Statements []Statement `json:"statements"`
}

// Plan is one identified search through the API and the executed plan of its statement, read
// with EXPLAIN (ANALYZE) through the read login after the traffic window.
type Plan struct {
	Kind        string          `json:"kind"`
	SearchID    string          `json:"search_id"`
	SearchedAt  time.Time       `json:"searched_at"`
	Words       string          `json:"words"`
	Shape       string          `json:"shape"`
	ExplainedAt time.Time       `json:"explained_at"`
	Plan        json.RawMessage `json:"plan"`
}

// Plans is the identified searches and their plans.
type Plans struct {
	Plans []Plan `json:"plans"`
}

// SeriesPoint is one point of a gauge series.
type SeriesPoint struct {
	At    time.Time `json:"at"`
	Value int64     `json:"value"`
}

// Growth is the disk in use (database/disk/bytes_used) and the write-ahead log written
// (database/postgresql/write_ahead_log/written_bytes_count, a delta series) over the record.
type Growth struct {
	DiskMetric string        `json:"disk_metric"`
	Disk       []SeriesPoint `json:"disk"`
	WALMetric  string        `json:"wal_metric"`
	WAL        []XIDPoint    `json:"wal"`
}

// BuildSetting is the one build memory and worker count every rebuild of a cycle runs with.
type BuildSetting struct {
	Workers int    `json:"workers"`
	Memory  string `json:"memory"`
}

// CopyRun is cf-cycle-copy's run under the same build setting, read from its stored verdict.
type CopyRun struct {
	Run           string       `json:"run"`
	BuildSetting  BuildSetting `json:"build_setting"`
	Rows          int64        `json:"rows"`
	Day           string       `json:"day"`
	RebuildWindow Duration     `json:"rebuild_window"`
	GraphRepair   Duration     `json:"graph_repair"`
	CleanupRest   Duration     `json:"cleanup_rest"`
	Cycle         Duration     `json:"cycle"`
}

// Platform is the measured platform factor: production's rebuild window over the copy's, and the
// spec Design's estimate of production's cycle at that factor against the deadline.
type Platform struct {
	BuildSetting           BuildSetting `json:"build_setting"`
	RebuildWindow          Duration     `json:"rebuild_window"`
	Cycle                  Duration     `json:"cycle"`
	Copy                   CopyRun      `json:"copy"`
	Factor                 float64      `json:"factor"`
	Estimate               Duration     `json:"estimate"`
	Deadline               Duration     `json:"deadline"`
	EstimatePassesDeadline bool         `json:"estimate_passes_deadline"`
	Note                   string       `json:"note"`
}

// Record is a record directory read whole. A nil member is a file the directory lacks.
type Record struct {
	Meta        *Meta
	Ages        *Ages
	SharedAges  *Ages
	XIDs        *XIDs
	Wraparounds *Wraparounds
	Activity    *Activity
	WriteCounts *WriteCounts
	Searches    *Searches
	IndexScans  *IndexScans
	ServerLines *ServerLines
	Releases    *Releases
	Statements  *Statements
	Plans       *Plans
	Growth      *Growth
	Platform    *Platform
}

// recordFile is one member of a Record and the file it is read from and written to.
type recordFile struct {
	name  string
	value any
}

// files is each member of a Record with its file name, in the order the files are written; each
// value points at the member.
func (r *Record) files() []recordFile {
	return []recordFile{
		{fileMeta, &r.Meta}, {fileAges, &r.Ages}, {fileSharedAges, &r.SharedAges}, {fileXIDs, &r.XIDs},
		{fileWraparounds, &r.Wraparounds}, {fileActivity, &r.Activity}, {fileWriteCounts, &r.WriteCounts}, {fileSearches, &r.Searches},
		{fileIndexScans, &r.IndexScans}, {fileServerLines, &r.ServerLines}, {fileReleases, &r.Releases},
		{fileStatements, &r.Statements}, {filePlans, &r.Plans}, {fileGrowth, &r.Growth}, {filePlatform, &r.Platform},
	}
}

// readRecord reads every file of dir that is there. A file that is not JSON of its shape, or that
// holds a member the shape does not name, is an error: a record a reader cannot read whole is no
// record.
func readRecord(dir string) (*Record, error) {
	record := &Record{}
	for _, file := range record.files() {
		raw, err := os.ReadFile(filepath.Join(dir, file.name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(file.value); err != nil {
			return nil, fmt.Errorf("read %s: %w", file.name, err)
		}
	}
	return record, nil
}

// writeRecord writes each member of record that is set to dir, which it makes, one indented file
// each, mode 0600, and writes no file for a nil member.
func writeRecord(dir string, record *Record) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, file := range record.files() {
		if reflect.ValueOf(file.value).Elem().IsNil() {
			continue
		}
		if err := writeJSON(filepath.Join(dir, file.name), file.value); err != nil {
			return err
		}
	}
	return nil
}

// writeJSON writes value as indented JSON with a final newline to path, mode 0600.
func writeJSON(path string, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(encoded, '\n'), 0o600)
}

// Duration is a time.Duration written in JSON as Go writes it, such as "1h2m3s".
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(raw []byte) error {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return fmt.Errorf("a duration is a string such as \"1h2m3s\": %w", err)
	}
	parsed, err := time.ParseDuration(text)
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}
