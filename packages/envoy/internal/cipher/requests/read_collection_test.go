package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// This is sampled evidence, not an event stream: even adjacent successful
// samples cannot exclude work that begins and ends between them. Record every
// interval. A stalled observation invalidates the collection, never a slot retry
// or a larger read allowance. Full-corpus physical/history review remains required.
const (
	readObserverPoll = 10 * time.Millisecond
	readObserverLost = 250 * time.Millisecond
)

// All observer SQL is fixed here and logged once per collection. These reads
// touch only catalogs/statistics, never the measured heaps, indexes or TOAST.
// Only the startup inventory lists the current schema's tables; the samples
// never read that list again.
const readObserverInventorySQL = `select jsonb_build_object(
	'database',(select oid::bigint from pg_database where datname=current_database()),
	'relations',(select jsonb_agg(jsonb_build_object('name',n.name,'oid',c.oid::bigint,
		'toast',c.reltoastrelid::bigint,'options',c.reloptions,'toast_options',tc.reloptions) order by n.name)
		from unnest($1::text[]) n(name) left join pg_class c on c.oid=to_regclass(n.name)
		left join pg_class tc on tc.oid=c.reltoastrelid),
	'schema',current_schema(),
	'tables',coalesce((select jsonb_agg(jsonb_build_object('name',format('%I.%I',n.nspname,c.relname),
		'kind',c.relkind,'oid',c.oid::bigint,'toast',c.reltoastrelid::bigint,
		'toast_name',case when tc.oid is not null then format('%I.%I',tn.nspname,tc.relname) end,
		'options',c.reloptions,'toast_options',tc.reloptions) order by c.relname)
		from pg_class c join pg_namespace n on n.oid=c.relnamespace
		left join pg_class tc on tc.oid=c.reltoastrelid left join pg_namespace tn on tn.oid=tc.relnamespace
		where n.nspname=current_schema() and c.relkind in ('r','p')), '[]'::jsonb),
	'objects',coalesce((select jsonb_agg(jsonb_build_object('name',c.relname,
		'kind','relation','definition',case when c.relkind in ('v','m') then pg_get_viewdef(c.oid) else '' end))
		from pg_class c join pg_namespace n on n.oid=c.relnamespace
		where n.nspname not in ('pg_catalog','information_schema','pg_toast')
		and c.relkind in ('r','p','v','m','f')), '[]'::jsonb),
	'functions',coalesce((select jsonb_agg(jsonb_build_object('name',p.proname,
		'kind',l.lanname,'definition',pg_get_functiondef(p.oid)))
		from pg_proc p join pg_namespace n on n.oid=p.pronamespace
		join pg_language l on l.oid=p.prolang
		where n.nspname not in ('pg_catalog','information_schema','pg_toast') and p.prokind='f'), '[]'::jsonb))`

const readObserverSampleSQL = `select jsonb_build_object(
	'at',clock_timestamp(),
	'read_only',current_setting('transaction_read_only')::boolean,
	'stats_visible',pg_has_role(current_user,'pg_read_all_stats','USAGE'),
	'track_activities',current_setting('track_activities')::boolean,
	'track_counts',current_setting('track_counts')::boolean,
	'actors',coalesce((select jsonb_agg(jsonb_build_object(
		'pid',pid,'leader_pid',leader_pid,'datid',datid::bigint,'backend_type',backend_type,'state',state,
		'wait_type',wait_event_type,'wait',wait_event,'query_id',query_id,
		'backend_start',backend_start,'xact_start',xact_start,'query_start',query_start,
		'state_change',state_change) order by pid)
		from pg_stat_activity where datid=(select oid from pg_database where datname=current_database())), '[]'::jsonb),
	'vacuums',coalesce((select jsonb_agg(jsonb_build_object(
		'pid',p.pid,'datid',p.datid::bigint,'relid',p.relid::bigint,'phase',p.phase,
		'catalog',coalesce(n.nspname='pg_catalog' or hn.nspname='pg_catalog',false)) order by p.pid)
		from pg_stat_progress_vacuum p left join pg_class c on c.oid=p.relid
		left join pg_namespace n on n.oid=c.relnamespace
		left join pg_class h on h.reltoastrelid=c.oid
		left join pg_namespace hn on hn.oid=h.relnamespace), '[]'::jsonb),
	'analyzes',coalesce((select jsonb_agg(jsonb_build_object(
		'pid',p.pid,'datid',p.datid::bigint,'relid',p.relid::bigint,'phase',p.phase,
		'resolved',case when p.own_database then c.oid is not null end,
		'catalog',case when p.own_database then coalesce(n.nspname='pg_catalog',false) end) order by p.pid)
		from (select pid,datid,relid,phase,datid=(select oid from pg_database where datname=current_database()) as own_database
			from pg_stat_progress_analyze) p
		left join pg_class c on p.own_database and c.oid=p.relid
		left join pg_namespace n on n.oid=c.relnamespace), '[]'::jsonb))`

type readRelation struct {
	Name         string
	OID, Toast   uint32
	Options      []string
	ToastOptions []string `json:"toast_options"`
}

// readSchemaTable is startup metadata of one ordinary or partitioned table of
// the observer connection's current schema, named with its schema, as its
// TOAST is. It is evidence only: unlike a declared readRelation it is never
// protected, never a permitted dependency and never read again by a sample.
type readSchemaTable struct {
	readRelation
	Kind      string
	ToastName *string `json:"toast_name"`
}

type readObject struct{ Name, Kind, Definition string }

type readInventory struct {
	Database           uint32
	Relations          []readRelation
	Objects, Functions []readObject

	// The fixture schema's tables, apart from the declared Relations.
	Schema string
	Tables []readSchemaTable
}

type readActor struct {
	PID          uint32
	LeaderPID    *uint32 `json:"leader_pid"`
	Datid        uint32
	BackendType  string `json:"backend_type"`
	State        *string
	WaitType     *string `json:"wait_type"`
	Wait         *string
	QueryID      *int64     `json:"query_id"`
	BackendStart *time.Time `json:"backend_start"`
	XactStart    *time.Time `json:"xact_start"`
	QueryStart   *time.Time `json:"query_start"`
	StateChange  *time.Time `json:"state_change"`
}

type readVacuum struct {
	PID, Datid, Relid uint32
	Phase             string
	Catalog           bool
}

// The sample classifies an ANALYZE row's relation against this database's
// catalogs only for a row of this database. Another database's row, whose
// relation OID can equal a fixture relation's, keeps Resolved and Catalog nil.
// A SQL NULL database stays nil in the logged observation; both nil and 0 are
// refused as ambiguous_analyze_database.
type readAnalyze struct {
	PID      uint32
	Datid    *uint32
	Relid    uint32
	Phase    string
	Resolved *bool
	Catalog  *bool
}

type readObservation struct {
	Sent, Returned  time.Time
	At              time.Time
	ReadOnly        *bool `json:"read_only"`
	StatsVisible    *bool `json:"stats_visible"`
	TrackActivities *bool `json:"track_activities"`
	TrackCounts     *bool `json:"track_counts"`
	Actors          []readActor
	Vacuums         []readVacuum
	Analyzes        []readAnalyze
	Failure         string
}

// Began includes startup before BackendKeyData arrives. Closed is the client's
// close, not proof the server has exited. The first subsequent absence ends the
// server lifetime; a changed backend_start is a different actor even at one PID.
// Samples are classified retrospectively, so an observed startup is not a hole.
type readLifetime struct {
	PID                                          uint32
	Began, Connected, CloseBegan, Closed, Absent time.Time
	BackendStart                                 *time.Time
}

// Worker ownership is checked against the visible leader in every sample.
// Absence belongs to this incarnation, never just its PID or its leader's exit.
// StartupNull marks a worker first owned while its state was NULL, before any
// active sample. NULL state is not activity: FirstActiveSent is the send time
// of the first active sample, and it stays zero for a worker never seen active.
type readWorkerLifetime struct {
	PID, LeaderPID                   uint32
	BackendStart, LeaderBackendStart time.Time
	StartupNull                      bool
	FirstSent, FirstReturned         time.Time
	FirstActiveSent                  time.Time
	LastSent, LastReturned, Absent   time.Time
	seenNonNullState                 bool
}

type readFailure struct {
	Reason            string
	PID, Datid, Relid uint32
	Sent, Returned    time.Time
}

type readCollection struct {
	t            testing.TB
	conn         *pgx.Conn
	ctx          context.Context
	cancel       context.CancelFunc
	stop, done   chan struct{}
	changed      chan struct{}
	once         sync.Once
	mu           sync.Mutex
	inventory    readInventory
	observerPID  uint32
	observations []readObservation
	lifetimes    []*readLifetime
	workers      []*readWorkerLifetime
	judged       int
	failures     []readFailure
}

// readPreventionGap names the parts of r that lack autovacuum_enabled=false:
// "heap", "toast" (only where r has TOAST), "heap,toast", or "" for none.
func readPreventionGap(r readRelation) string {
	heapGap := !slices.Contains(r.Options, "autovacuum_enabled=false")
	toastGap := r.Toast != 0 && !slices.Contains(r.ToastOptions, "autovacuum_enabled=false")
	switch {
	case heapGap && toastGap:
		return "heap,toast"
	case heapGap:
		return "heap"
	case toastGap:
		return "toast"
	default:
		return ""
	}
}

func startReadCollection(t testing.TB, config *pgx.ConnConfig, relations []string) *readCollection {
	t.Helper()
	c, err := openReadCollection(t, config, relations)
	if err != nil {
		t.Fatalf("open catalog-only collection observer: %s", readObservationError(err))
	}
	t.Cleanup(func() { c.finish(t) })
	for _, r := range c.inventory.Relations {
		if readPreventionGap(r) != "" {
			t.Errorf("prerequisite gap: relation %s heap=%d toast=%d is not prevented before collection", r.Name, r.OID, r.Toast)
		}
		if (r.Name == "hot_enrollments" || r.Name == "hot_history") && r.Toast != 0 {
			t.Errorf("staging schema unexpectedly owns TOAST: relation=%s toast=%d", r.Name, r.Toast)
		}
	}
	return c
}

func readObserverConfig(config *pgx.ConnConfig) *pgx.ConnConfig {
	config = config.Copy()
	config.Tracer = nil
	config.AfterConnect = nil
	config.ValidateConnect = nil
	config.RuntimeParams["default_transaction_read_only"] = "on"
	return config
}

func openReadCollection(t testing.TB, config *pgx.ConnConfig, relations []string) (*readCollection, error) {
	config = readObserverConfig(config)
	ctx, cancel := context.WithCancel(t.Context())
	connectStart := time.Now()
	conn, err := pgx.ConnectConfig(ctx, config)
	connected := time.Since(connectStart)
	if err != nil {
		cancel()
		t.Logf("collection observer setup failed phase=connect elapsed=%s class=%s", connected, readObservationError(err))
		return nil, err
	}
	c := &readCollection{t: t, conn: conn, ctx: ctx, cancel: cancel,
		stop: make(chan struct{}), done: make(chan struct{}), changed: make(chan struct{}), observerPID: conn.PgConn().PID()}
	t.Logf("collection observer setup pid=%d inventory_sql=%s sample_sql=%s", c.observerPID, readObserverInventorySQL, readObserverSampleSQL)
	var raw []byte
	inventoryCtx, inventoryCancel := context.WithTimeout(ctx, readObserverLost)
	inventoryStart := time.Now()
	err = conn.QueryRow(inventoryCtx, readObserverInventorySQL, relations).Scan(&raw)
	inventoryElapsed := time.Since(inventoryStart)
	inventoryCancel()
	failedPhase := "inventory_read"
	if err == nil {
		failedPhase = "inventory_decode"
		err = json.Unmarshal(raw, &c.inventory)
	}
	if err == nil && (c.observerPID == 0 || c.inventory.Database == 0 || len(c.inventory.Relations) != len(relations)) {
		failedPhase = "inventory_shape"
		err = errors.New("incomplete observer identity or inventory")
	}
	if err == nil {
		for _, r := range c.inventory.Relations {
			if r.OID == 0 {
				failedPhase = "inventory_relation"
				err = fmt.Errorf("missing declared relation %s", r.Name)
				break
			}
		}
	}
	if err != nil {
		t.Logf("collection observer setup failed phase=%s connect_elapsed=%s inventory_elapsed=%s lost_interval=%s class=%s", failedPhase, connected, inventoryElapsed, readObserverLost, readObservationError(err))
		cancel()
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		if closeErr := conn.Close(closeCtx); closeErr != nil {
			t.Logf("observer setup cleanup failed: %s", readObservationError(closeErr))
		}
		return nil, err
	}
	inventory, marshalErr := json.Marshal(c.inventory.Relations)
	if marshalErr != nil {
		panic(marshalErr)
	}
	t.Logf("collection observer pid=%d datid=%d tracer=none read_only=startup poll=%s lost_interval=%s inventory=%s catalog_relations=%d catalog_functions=%d; samples cannot exclude intervening short work", c.observerPID, c.inventory.Database, readObserverPoll, readObserverLost, inventory, len(c.inventory.Objects), len(c.inventory.Functions))
	tables, marshalErr := json.Marshal(c.inventory.Tables)
	if marshalErr != nil {
		panic(marshalErr)
	}
	// A role without USAGE on the configured schema resolves no current schema
	// and lists no table; the metadata records that and refuses nothing.
	t.Logf("collection observer schema=%q schema_tables=%s; startup catalog metadata only: neither declared protected nor a permitted dependency, and never resampled", c.inventory.Schema, tables)
	// A completed sample precedes even the first connection attempt.
	first := c.sample()
	go func() {
		defer close(c.done)
		if !first {
			return
		}
		ticker := time.NewTicker(readObserverPoll)
		defer ticker.Stop()
		for {
			select {
			case <-c.stop:
				// Client close proves neither leader nor worker server exit.
				// Classify the completed history, then keep sampling every
				// unresolved measured incarnation within the same endpoint bound.
				end := time.Now().Add(readObserverLost)
				for {
					if !c.sample() || !c.measuredPresent() {
						return
					}
					if time.Now().After(end) {
						c.mu.Lock()
						c.failures = append(c.failures, readFailure{Reason: "measured_backend_did_not_exit", Sent: end})
						c.mu.Unlock()
						return
					}
					select {
					case <-ticker.C:
					case <-ctx.Done():
						return
					}
				}
			case <-ctx.Done():
				c.mu.Lock()
				c.failures = append(c.failures, readFailure{Reason: "observer_canceled_before_endpoint", Sent: time.Now()})
				c.mu.Unlock()
				return
			case <-ticker.C:
				if !c.sample() {
					return
				}
			}
		}
	}()
	return c, nil
}

// Never retain an error's text: a ConnectError can contain credentials, and a
// server error can quote SQL. The type, SQLSTATE and context state suffice here.
func readObservationError(err error) string {
	var decode *json.UnmarshalTypeError
	if errors.As(err, &decode) {
		return fmt.Sprintf("json_field=%s value_type=%s target_type=%s", decode.Field, decode.Value, decode.Type)
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return "sqlstate=" + pg.Code
	}
	if errors.Is(err, context.Canceled) {
		return "context_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "context_deadline"
	}
	return fmt.Sprintf("type=%T", err)
}

func (c *readCollection) sample() bool {
	s := readObservation{Sent: time.Now()}
	ctx, cancel := context.WithTimeout(c.ctx, readObserverLost)
	defer cancel()
	var raw []byte
	err := c.conn.QueryRow(ctx, readObserverSampleSQL).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	s.Returned = time.Now()
	if err != nil {
		s.Failure = readObservationError(err)
	}
	c.mu.Lock()
	c.observations = append(c.observations, s)
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
	return err == nil
}

func (c *readCollection) connect(ctx context.Context, config *pgx.ConnConfig) (*pgx.Conn, *readLifetime, error) {
	l := &readLifetime{Began: time.Now()}
	c.mu.Lock()
	c.lifetimes = append(c.lifetimes, l)
	c.mu.Unlock()
	config = config.Copy()
	after := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
		c.mu.Lock()
		l.PID, l.Connected = conn.PID(), time.Now()
		c.mu.Unlock()
		if after != nil {
			return after(ctx, conn)
		}
		return nil
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err == nil {
		// Pin backend_start while the metadata-confirmed socket is still open.
		// This adds no measured SQL or warmup, and disambiguates PID reuse even
		// when a very short connection would otherwise fit between samples.
		err = c.confirm(ctx, l)
		if err != nil {
			c.closing(l)
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = conn.Close(closeCtx)
			cancel()
		}
	}
	if err != nil {
		c.mu.Lock()
		l.Closed = time.Now()
		c.failures = append(c.failures, readFailure{Reason: "measured_connect_failed", PID: l.PID, Sent: l.Began, Returned: l.Closed})
		c.mu.Unlock()
	}
	return conn, l, err
}

func (c *readCollection) confirm(ctx context.Context, l *readLifetime) error {
	ctx, cancel := context.WithTimeout(ctx, readObserverLost)
	defer cancel()
	for {
		c.mu.Lock()
		for _, s := range c.observations {
			if s.Sent.Before(l.Connected) {
				continue
			}
			if s.Failure != "" || s.StatsVisible == nil || !*s.StatsVisible ||
				s.TrackActivities == nil || !*s.TrackActivities {
				c.mu.Unlock()
				return errors.New("connection identity observation unavailable")
			}
			for _, a := range s.Actors {
				if a.PID == l.PID && a.BackendStart != nil {
					l.BackendStart = a.BackendStart
					c.mu.Unlock()
					return nil
				}
			}
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-c.done:
			return errors.New("observer ended before connection identity confirmation")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *readCollection) closing(l *readLifetime) {
	c.mu.Lock()
	l.CloseBegan = time.Now()
	c.mu.Unlock()
}

func (c *readCollection) closed(l *readLifetime) {
	c.mu.Lock()
	l.Closed = time.Now()
	c.mu.Unlock()
}

func (c *readCollection) measuredPresent() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.judgeSamples()
	s := c.observations[len(c.observations)-1]
	for _, l := range c.lifetimes {
		if l.Closed.IsZero() {
			return false
		} // judge reports an incomplete lifetime
		if slices.ContainsFunc(s.Actors, func(a readActor) bool { return a.PID == l.PID }) {
			return true
		}
	}
	for _, w := range c.workers {
		if w.Absent.IsZero() {
			return true
		}
	}
	return false
}

var readIdentifiers = regexp.MustCompile(`[a-zA-Z_][a-zA-Z_0-9$]*`)

// Audit catalog names in the actual SQL, recursively including user SQL functions
// and views rather than inferring their dependencies from plan nodes. This is a
// conservative name audit, not a general SQL parser: non-SQL function languages
// are an unsupported prerequisite, never evidence of no internal reads.
func (c *readCollection) dependencyGap(sql string, visited map[string]bool) string {
	names := map[string]bool{}
	for _, name := range readIdentifiers.FindAllString(strings.ToLower(sql), -1) {
		names[name] = true
		// pg_get_functiondef's dollar delimiters can adjoin body identifiers.
		// Keep complete SQL identifiers and conservatively audit their pieces too.
		for rest := name; ; {
			before, after, found := strings.Cut(rest, "$")
			names[before] = true
			if !found {
				break
			}
			rest = after
		}
	}
	for _, objects := range [][]readObject{c.inventory.Objects, c.inventory.Functions} {
		for _, object := range objects {
			key := object.Kind + "/" + object.Name
			if !names[object.Name] || visited[key] {
				continue
			}
			visited[key] = true
			if object.Kind == "relation" {
				if !slices.ContainsFunc(c.inventory.Relations, func(r readRelation) bool { return r.Name == object.Name }) {
					return object.Name
				}
			} else if object.Kind != "sql" {
				return object.Kind + " function " + object.Name
			}
			if object.Definition != "" {
				if gap := c.dependencyGap(object.Definition, visited); gap != "" {
					return gap
				}
			}
		}
	}
	return ""
}

func (c *readCollection) requireStatements(t testing.TB, groups ...[]warmedStatement) {
	t.Helper()
	for _, group := range groups {
		for _, s := range group {
			if gap := c.dependencyGap(s.sql, map[string]bool{}); gap != "" {
				t.Fatalf("prerequisite gap: actual statement %s sha256=%x references undeclared/unsupported dependency %s", s.role, s.fingerprint, gap)
			}
		}
	}
}

func (c *readCollection) finish(t testing.TB) {
	t.Helper()
	for _, f := range c.end() {
		t.Errorf("invalid observation collection: reason=%s pid=%d datid=%d relid=%d sent=%s returned=%s", f.Reason, f.PID, f.Datid, f.Relid, f.Sent.Format(time.RFC3339Nano), f.Returned.Format(time.RFC3339Nano))
	}
}

func (c *readCollection) end() []readFailure {
	c.once.Do(func() {
		close(c.stop)
		<-c.done
		c.cancel()
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.conn.Close(closeCtx); err != nil {
			c.failures = append(c.failures, readFailure{Reason: "observer_close_failed"})
		}
		c.judge()
		for _, s := range c.observations {
			raw, err := json.Marshal(s)
			if err != nil {
				panic(err)
			}
			c.t.Logf("collection observation=%s", raw)
		}
		for _, l := range c.lifetimes {
			raw, err := json.Marshal(l)
			if err != nil {
				panic(err)
			}
			c.t.Logf("collection measured_lifetime=%s", raw)
		}
		for _, w := range c.workers {
			raw, err := json.Marshal(w)
			if err != nil {
				panic(err)
			}
			c.t.Logf("collection measured_worker_lifetime=%s", raw)
		}
		for _, f := range c.failures {
			raw, err := json.Marshal(f)
			if err != nil {
				panic(err)
			}
			c.t.Logf("collection failure=%s", raw)
		}
		c.t.Logf("collection endpoint=%s samples=%d failures=%d; guard verdict covers recorded samples only, not an absence proof or physical-preservation credit; worker ownership rests on consistent samples, since pg_stat_get_activity does not read a worker and its leader atomically", time.Now().Format(time.RFC3339Nano), len(c.observations), len(c.failures))
	})
	return c.failures
}

// Both endpoint polling and the final verdict use this classification, after
// measured connection metadata has been pinned. Each sample is judged once.
func (c *readCollection) judgeSamples() {
	for ; c.judged < len(c.observations); c.judged++ {
		i := c.judged
		s := c.observations[i]
		add := func(reason string, pid, datid, relid uint32) {
			c.failures = append(c.failures, readFailure{Reason: reason, PID: pid, Datid: datid, Relid: relid, Sent: s.Sent, Returned: s.Returned})
		}
		if s.Returned.Sub(s.Sent) > readObserverLost || i > 0 && s.Sent.Sub(c.observations[i-1].Returned) > readObserverLost {
			add("lost_observation_interval", c.observerPID, c.inventory.Database, 0)
		}
		if s.Failure != "" {
			add("observer_sample_failed/"+s.Failure, c.observerPID, c.inventory.Database, 0)
			continue
		}
		if s.ReadOnly == nil || !*s.ReadOnly {
			add("observer_not_read_only", c.observerPID, c.inventory.Database, 0)
		}
		if s.StatsVisible == nil || !*s.StatsVisible {
			add("insufficient_statistics_visibility", c.observerPID, c.inventory.Database, 0)
		}
		if s.TrackActivities == nil || !*s.TrackActivities || s.TrackCounts == nil || !*s.TrackCounts {
			add("disabled_activity_or_statistics_tracking", c.observerPID, c.inventory.Database, 0)
		}
		for _, v := range s.Vacuums {
			if v.Datid == 0 {
				add("ambiguous_vacuum_database", v.PID, v.Datid, v.Relid)
				continue
			}
			if v.Datid != c.inventory.Database {
				continue
			}
			owned := c.ownsRelation(v.Relid)
			if owned {
				add("owned_relation_vacuum", v.PID, v.Datid, v.Relid)
			}
			if v.Catalog {
				add("system_catalog_vacuum", v.PID, v.Datid, v.Relid)
			}
			if !owned && !v.Catalog {
				add("ambiguous_fixture_vacuum", v.PID, v.Datid, v.Relid)
			}
		}
		// ANALYZE progress only adds refusals; it never accepts an actor. Its
		// database is judged before its relation: another database's relation
		// OID names nothing here, even when it equals a fixture relation's.
		for _, p := range s.Analyzes {
			if p.Datid == nil || *p.Datid == 0 {
				add("ambiguous_analyze_database", p.PID, 0, p.Relid)
				continue
			}
			if *p.Datid != c.inventory.Database {
				continue
			}
			owned := c.ownsRelation(p.Relid)
			catalog := p.Catalog != nil && *p.Catalog
			if owned {
				add("owned_relation_analyze", p.PID, *p.Datid, p.Relid)
			}
			if catalog {
				add("system_catalog_analyze", p.PID, *p.Datid, p.Relid)
			}
			switch {
			case owned || catalog:
			case p.Resolved == nil || !*p.Resolved:
				add("unresolved_fixture_analyze", p.PID, *p.Datid, p.Relid)
			default:
				add("ambiguous_fixture_analyze", p.PID, *p.Datid, p.Relid)
			}
		}
		observerSeen := false
		for _, a := range s.Actors {
			if a.PID == c.observerPID {
				observerSeen = true
				continue
			}
			worker := c.measuredWorker(c.observations[:i], s, a, add)
			if worker || a.BackendType != "parallel worker" && c.measuredActor(s, a) {
				continue
			}
			if a.State == nil || a.BackendStart == nil {
				add("ambiguous_backend_activity", a.PID, a.Datid, 0)
				continue
			}
			switch *a.State {
			case "active", "fastpath function call":
				add("other_active_backend", a.PID, a.Datid, 0)
			case "idle", "idle in transaction", "idle in transaction (aborted)":
				// Retained in the sample, not mislabeled as active work.
			default:
				add("ambiguous_backend_activity", a.PID, a.Datid, 0)
			}
		}
		if !observerSeen {
			add("observer_identity_not_visible", c.observerPID, c.inventory.Database, 0)
		}
		for _, l := range c.lifetimes {
			if !l.Closed.IsZero() && s.Sent.After(l.Closed) && !slices.ContainsFunc(s.Actors, func(a readActor) bool { return a.PID == l.PID }) && l.Absent.IsZero() {
				l.Absent = s.Returned
			}
		}
		for _, w := range c.workers {
			if w.Absent.IsZero() && s.Sent.After(w.LastReturned) && !slices.ContainsFunc(s.Actors, func(a readActor) bool {
				// A hidden backend_start is ambiguous, not an exit witness.
				return a.PID == w.PID && (a.BackendStart == nil || w.BackendStart.Equal(*a.BackendStart))
			}) {
				w.Absent = s.Returned
			}
		}
	}
}

// ownsRelation reports whether relid is a declared relation's heap or TOAST.
func (c *readCollection) ownsRelation(relid uint32) bool {
	return slices.ContainsFunc(c.inventory.Relations, func(r readRelation) bool { return r.OID == relid || r.Toast != 0 && r.Toast == relid })
}

func (c *readCollection) measuredActor(s readObservation, a readActor) bool {
	if a.Datid != c.inventory.Database || a.PID == 0 || a.BackendStart == nil {
		return false
	}
	for _, l := range c.lifetimes {
		if a.PID == l.PID && !s.Returned.Before(l.Began) && l.Absent.IsZero() &&
			l.BackendStart != nil && l.BackendStart.Equal(*a.BackendStart) {
			return true
		}
	}
	return false
}

// A parallel worker is owned only through its own database, PID and
// backend_start and a leader row in the same sample whose exact PID and
// backend_start pass a measured lifetime's gates. pg_stat_get_activity does
// not read a worker row and its leader atomically. So ownership rests on
// consistent samples, not on an atomic witness. If consistent samples cannot
// tell a foreign worker from a measured one, that is a design conflict, not a
// reason to relax these rules.
//
// Only two transitions keep ownership:
//   - Startup: a worker incarnation first seen with NULL state, before any
//     active sample, is owned when its row names an exact measured leader.
//     Every sample of that incarnation must name the same exact leader, so an
//     earlier or later missing or different link fails. NULL is not activity.
//   - Shutdown: a missing link continues a pair that was verified while the
//     worker was active, for the same worker incarnation, while that exact
//     leader incarnation is still visible. This rule never excuses a worker
//     that the startup rule admitted.
//
// Timing, waits, query IDs, the database or backend_type alone give no ownership.
func (c *readCollection) measuredWorker(earlier []readObservation, s readObservation, a readActor, add func(string, uint32, uint32, uint32)) bool {
	var tracked *readWorkerLifetime
	for _, w := range c.workers {
		if a.PID == w.PID && (a.BackendStart == nil || w.BackendStart.Equal(*a.BackendStart)) {
			tracked = w
			tracked.LastSent, tracked.LastReturned = s.Sent, s.Returned
			break
		}
	}
	active := a.State != nil && (*a.State == "active" || *a.State == "fastpath function call")
	// NULL state is startup only before the incarnation's first non-NULL state.
	startup := a.State == nil && a.BackendType == "parallel worker" &&
		(tracked == nil || tracked.StartupNull && !tracked.seenNonNullState)
	if tracked == nil && (a.BackendType != "parallel worker" || !active && !startup) {
		// An idle visit is not evidence of measured ownership.
		return false
	}
	fail := func(reason string) bool {
		add(reason, a.PID, a.Datid, 0)
		return false
	}
	actorIndex := slices.IndexFunc(s.Actors, func(row readActor) bool { return row.PID == a.PID })
	if a.PID == 0 || a.BackendStart == nil || a.BackendStart.IsZero() ||
		slices.ContainsFunc(s.Actors[actorIndex+1:], func(row readActor) bool { return row.PID == a.PID }) {
		return fail("ambiguous_parallel_worker_identity")
	}
	if a.Datid != c.inventory.Database {
		return fail("parallel_worker_database_mismatch")
	}
	var leaderPID uint32
	switch {
	case a.LeaderPID != nil && *a.LeaderPID != 0:
		leaderPID = *a.LeaderPID
	case a.LeaderPID == nil && tracked != nil && !tracked.StartupNull:
		// Shutdown continuity: every exact leader check below still applies.
		leaderPID = tracked.LeaderPID
	default:
		return fail("parallel_worker_missing_leader")
	}
	if tracked != nil && (a.BackendType != "parallel worker" || leaderPID != tracked.LeaderPID) {
		return fail("parallel_worker_relationship_changed")
	}
	leaderIndex := slices.IndexFunc(s.Actors, func(row readActor) bool { return row.PID == leaderPID })
	if leaderIndex < 0 {
		return fail("parallel_worker_leader_not_visible")
	}
	leader := s.Actors[leaderIndex]
	if leader.BackendStart == nil || leader.BackendStart.IsZero() ||
		slices.ContainsFunc(s.Actors[leaderIndex+1:], func(row readActor) bool { return row.PID == leaderPID }) {
		return fail("ambiguous_parallel_worker_leader")
	}
	if leader.Datid != c.inventory.Database {
		return fail("parallel_worker_database_mismatch")
	}
	if tracked != nil && !tracked.LeaderBackendStart.Equal(*leader.BackendStart) {
		return fail("parallel_worker_relationship_changed")
	}
	if !c.measuredActor(s, leader) {
		return fail("parallel_worker_leader_not_measured")
	}
	if tracked != nil && !tracked.Absent.IsZero() {
		return fail("parallel_worker_reappeared_after_exit")
	}
	if !active && !startup {
		if tracked != nil && a.State != nil {
			tracked.seenNonNullState = true
		}
		// Revalidate tracked idle/ambiguous rows without giving them new credit.
		return false
	}
	if tracked == nil {
		// An earlier sample of this incarnation was not owned. The startup
		// rule needs the owned link in every sample, so it does not apply.
		if startup && slices.ContainsFunc(earlier, func(o readObservation) bool {
			return slices.ContainsFunc(o.Actors, func(row readActor) bool {
				return row.PID == a.PID && (row.BackendStart == nil || row.BackendStart.Equal(*a.BackendStart))
			})
		}) {
			return fail("parallel_worker_startup_link_inconsistent")
		}
		tracked = &readWorkerLifetime{
			PID: a.PID, BackendStart: *a.BackendStart,
			LeaderPID: leader.PID, LeaderBackendStart: *leader.BackendStart,
			FirstSent: s.Sent, FirstReturned: s.Returned,
			StartupNull: startup,
			LastSent:    s.Sent, LastReturned: s.Returned,
		}
		c.workers = append(c.workers, tracked)
	}
	if a.State != nil {
		tracked.seenNonNullState = true
	}
	if active && tracked.FirstActiveSent.IsZero() {
		tracked.FirstActiveSent = s.Sent
	}
	return true
}

func (c *readCollection) judge() {
	c.judgeSamples()
	for _, l := range c.lifetimes {
		if l.PID == 0 || l.Connected.IsZero() || l.Closed.IsZero() {
			c.failures = append(c.failures, readFailure{Reason: "incomplete_measured_lifetime", PID: l.PID, Sent: l.Began, Returned: l.Closed})
		}
	}
	if len(c.observations) == 0 {
		c.failures = append(c.failures, readFailure{Reason: "no_observations"})
	}
	for _, l := range c.lifetimes {
		if l.Absent.IsZero() {
			c.failures = append(c.failures, readFailure{Reason: "unobserved_measured_exit", PID: l.PID, Sent: l.Closed})
		}
	}
	for _, w := range c.workers {
		if w.Absent.IsZero() {
			c.failures = append(c.failures, readFailure{Reason: "unobserved_measured_worker_exit", PID: w.PID, Datid: c.inventory.Database, Sent: w.LastSent, Returned: w.LastReturned})
		}
	}
}
