package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// displayHeader names the server that answered; ClickHouse sets it on every HTTP answer.
const displayHeader = "X-ClickHouse-Server-Display-Name"

// replicatedTables are the events tables whose replicas rule 1 counts. events.bus_items is among
// them because events.bus_items_mv fills it inside each insert into events.bus, under its quorum.
var replicatedTables = []string{"bus", "gaps", "writer_marks", "bus_items"}

const replicasQuery = "SELECT table, is_session_expired, replica_is_active FROM system.replicas WHERE database = 'events' AND table IN ('bus', 'gaps', 'writer_marks', 'bus_items') FORMAT JSONEachRow"

// clickhouseError is a refused request: its HTTP status, the exception code ClickHouse gave in
// X-ClickHouse-Exception-Code (0 for none), and the start of the answer.
type clickhouseError struct {
	status string
	code   int
	detail string
}

func (e *clickhouseError) Error() string { return e.status + ": " + e.detail }

// stopError is a fault of the replica configuration that rule 1 stops the writer's rounds for:
// two addresses on one replica, or an address whose replica is not registered for the events
// tables. Only an operator mends it, so the writer stores nothing until a check finds it gone.
type stopError struct{ reason string }

func (e stopError) Error() string { return "the writer stopped: " + e.reason }

// errReplicasUnread is a replica read that no answering address served. Rule 1 counts it as a
// quorum failure: no insert carries a quorum count until a read succeeds.
var errReplicasUnread = errors.New("no clickhouse address answered the replica read")

// errNoAnswer is an address that did not answer its identification.
var errNoAnswer = errors.New("the address did not answer")

// replicaIdentity is what an address answered the first time: its replica's {replica} macro and
// the display name of the server. An empty macro is an address that has not answered yet.
type replicaIdentity struct {
	macro, display string
}

// errAnsweredAs is an answer from another server than the one the address first reached.
type errAnsweredAs struct {
	address, display, want string
}

func (e errAnsweredAs) Error() string {
	return fmt.Sprintf("clickhouse address %s answered as %q, which it first answered as %q", e.address, e.display, e.want)
}

// clickhouse reaches one address per replica. Every request goes to an address whose identity
// the writer holds, identifying it first, and an answer under another display name fails.
type clickhouse struct {
	urls           []string
	user, password string
	client         *http.Client
	replicaWait    time.Duration
	quorumTimeout  time.Duration

	mu  sync.Mutex
	ids []replicaIdentity
	// current is the address a request tries first: the last one that answered.
	current int
	// stop is the rule 1 fault the writer is stopped for, or nil.
	stop error
}

func newClickhouse(urls []string, user, password string, t timing) *clickhouse {
	return &clickhouse{urls: urls, user: user, password: password, client: &http.Client{Timeout: t.requestWait}, replicaWait: t.replicaWait, quorumTimeout: t.quorumTimeout, ids: make([]replicaIdentity, len(urls))}
}

func (c *clickhouse) identity(i int) replicaIdentity {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[i]
}

// stopped is the rule 1 fault the writer is stopped for, or nil.
func (c *clickhouse) stopped() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stop
}

func (c *clickhouse) halt(err stopError) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stop = err
	return err
}

// macros maps the macro of each address that answered to that address.
func (c *clickhouse) macros() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	known := map[string]int{}
	for i, id := range c.ids {
		if id.macro != "" {
			known[id.macro] = i
		}
	}
	return known
}

// identify reads address i's replica macro and the display name of its answer, and stops the
// writer when another address already reached that replica.
func (c *clickhouse) identify(ctx context.Context, i int) error {
	idCtx, cancel := context.WithTimeout(ctx, c.replicaWait)
	defer cancel()
	body, header, err := c.do(idCtx, i, nil, []byte("SELECT getMacro('replica')"))
	if err != nil {
		return err
	}
	macro := strings.TrimSpace(string(body))
	if macro == "" {
		return fmt.Errorf("clickhouse address %s named no replica macro", c.urls[i])
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for j, id := range c.ids {
		if j != i && id.macro == macro {
			c.stop = stopError{fmt.Sprintf("clickhouse addresses %s and %s both reach replica %q", c.urls[j], c.urls[i], macro)}
			return c.stop
		}
	}
	c.ids[i] = replicaIdentity{macro: macro, display: header.Get(displayHeader)}
	return nil
}

// ready identifies address i unless the writer holds its identity.
func (c *clickhouse) ready(ctx context.Context, i int) error {
	if c.identity(i).macro != "" {
		return nil
	}
	if err := c.identify(ctx, i); err != nil {
		if !errors.As(err, new(stopError)) {
			slog.Warn("clickhouse address did not answer; going on without it", "address", c.urls[i], "error", err)
		}
		return err
	}
	return nil
}

// identifyAll identifies every address that has not answered yet and answers now, so a second
// address on one replica stops the writer before any request goes through either.
func (c *clickhouse) identifyAll(ctx context.Context) error {
	for i := range c.urls {
		if err := c.ready(ctx, i); errors.As(err, new(stopError)) {
			return err
		}
	}
	return nil
}

// send sends to address i and fails an answer from another server than the one the address first
// reached, whose identity it then reads again.
func (c *clickhouse) send(ctx context.Context, i int, params url.Values, body []byte) ([]byte, error) {
	if err := c.ready(ctx, i); err != nil {
		return nil, err
	}
	answer, header, err := c.do(ctx, i, params, body)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if want := c.ids[i].display; header.Get(displayHeader) != want {
		c.ids[i] = replicaIdentity{}
		return nil, errAnsweredAs{address: c.urls[i], display: header.Get(displayHeader), want: want}
	}
	c.current = i
	return answer, nil
}

// order is every address, from the one that last answered.
func (c *clickhouse) order() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	order := make([]int, len(c.urls))
	for k := range order {
		order[k] = (c.current + k) % len(c.urls)
	}
	return order
}

// query runs sql on the first address that answers it.
func (c *clickhouse) query(ctx context.Context, sql string) ([]byte, error) {
	var errs []error
	for _, i := range c.order() {
		answer, err := c.send(ctx, i, nil, []byte(sql))
		if err == nil {
			return answer, nil
		}
		if errors.As(err, new(stopError)) {
			return nil, err
		}
		errs = append(errs, fmt.Errorf("%s: %w", c.urls[i], err))
	}
	return nil, fmt.Errorf("clickhouse query: %w", errors.Join(errs...))
}

// replicaRead is one read of system.replicas: for each events table, every replica Keeper
// registers for it and whether that replica is active.
type replicaRead map[string]map[string]bool

// readReplicas is rule 1's replica read, on the first address that answers it with a live Keeper
// session, after it identifies every address that answers for the first time. Keeper's answer
// names every replica of each table, so one address's answer is the whole read.
func (c *clickhouse) readReplicas(ctx context.Context) (replicaRead, error) {
	if err := c.identifyAll(ctx); err != nil {
		return nil, err
	}
	for _, i := range c.order() {
		if c.identity(i).macro == "" {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, c.replicaWait)
		answer, err := c.send(readCtx, i, nil, []byte(replicasQuery))
		cancel()
		if errors.As(err, new(stopError)) {
			return nil, err
		}
		if err != nil {
			slog.Warn("clickhouse address did not answer the replica read", "address", c.urls[i], "error", err)
			continue
		}
		read, expired, err := decodeReplicas(answer)
		if err != nil || expired {
			slog.Warn("clickhouse address gave no replica read", "address", c.urls[i], "session_expired", expired, "error", err)
			continue
		}
		return read, nil
	}
	return nil, errReplicasUnread
}

func decodeReplicas(answer []byte) (replicaRead, bool, error) {
	read := replicaRead{}
	expired := false
	err := eachLine(answer, func(line []byte) error {
		var row struct {
			Table   string           `json:"table"`
			Expired uint8            `json:"is_session_expired"`
			Active  map[string]uint8 `json:"replica_is_active"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return fmt.Errorf("decode system.replicas: %w", err)
		}
		expired = expired || row.Expired != 0
		read[row.Table] = map[string]bool{}
		for name, active := range row.Active {
			read[row.Table][name] = active != 0
		}
		return nil
	})
	return read, expired, err
}

// quorum is rule 1's insert_quorum for read: every address, whether it answers or not, plus each
// active replica that is not the known macro of an address, so an unlisted replica cannot complete
// a quorum in place of a listed one.
func (c *clickhouse) quorum(read replicaRead) int {
	known := c.macros()
	unlisted := map[string]bool{}
	for _, replicas := range read {
		for name, active := range replicas {
			if _, ok := known[name]; active && !ok {
				unlisted[name] = true
			}
		}
	}
	return len(c.urls) + len(unlisted)
}

// checkMembership stops the writer when an address's macro is not a replica Keeper registers for
// every events table of rule 1.
func (c *clickhouse) checkMembership(read replicaRead) error {
	known := c.macros()
	for _, macro := range slices.Sorted(maps.Keys(known)) {
		for _, table := range replicatedTables {
			if _, ok := read[table][macro]; !ok {
				return c.halt(stopError{fmt.Sprintf("clickhouse address %s reaches replica %q, which is not a replica of events.%s", c.urls[known[macro]], macro, table)})
			}
		}
	}
	return nil
}

// recheck runs rule 1's checks again for a stopped writer: it reads every address's identity
// anew, then the replicas, and clears the stop only when the read succeeds and neither finds a
// fault. The stop holds while it runs.
func (c *clickhouse) recheck(ctx context.Context) error {
	c.mu.Lock()
	c.ids = make([]replicaIdentity, len(c.urls))
	c.mu.Unlock()
	read, err := c.readReplicas(ctx)
	if err != nil {
		return err
	}
	if err := c.checkMembership(read); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stop = nil
	return nil
}

// insertParams are the settings every insert carries (rule 1): one synchronous part, no
// deduplication, and no view error ignored. Each table's key collapses a repeated row, and after
// a store rollback Keeper can still hold the block of an insert the writer must make again, which
// deduplication would drop. On ClickHouse 26.8 deduplicate_insert supersedes insert_deduplicate.
func insertParams(table string) url.Values {
	return url.Values{
		"query":                            {"INSERT INTO events." + table + " FORMAT JSONEachRow"},
		"wait_end_of_query":                {"1"},
		"async_insert":                     {"0"},
		"deduplicate_insert":               {"disable"},
		"materialized_views_ignore_errors": {"0"},
	}
}

// insertQuorum inserts body into events.table on the first address that answers, returning only
// once quorum replicas hold its part. An address that does not answer passes the insert to the
// next; an answer that refuses it, Codes 285 and 319 among them, is the quorum's failure.
func (c *clickhouse) insertQuorum(ctx context.Context, table string, body []byte, quorum int) error {
	params := insertParams(table)
	params.Set("insert_quorum", strconv.Itoa(quorum))
	params.Set("insert_quorum_parallel", "1")
	params.Set("insert_quorum_timeout", strconv.FormatInt(c.quorumTimeout.Milliseconds(), 10))
	var errs []error
	for _, i := range c.order() {
		_, err := c.send(ctx, i, params, body)
		if err == nil {
			return nil
		}
		if errors.As(err, new(stopError)) || errors.As(err, new(*clickhouseError)) {
			return fmt.Errorf("clickhouse quorum insert %s: %w", table, err)
		}
		errs = append(errs, fmt.Errorf("%s: %w", c.urls[i], err))
	}
	return fmt.Errorf("clickhouse quorum insert %s: %w", table, errors.Join(errs...))
}

// insertEach sends body to events.table with no quorum on every address that answers (rule 7's
// fallback), and returns how many stored it.
func (c *clickhouse) insertEach(ctx context.Context, table string, body []byte) (int, error) {
	if err := c.identifyAll(ctx); err != nil {
		return 0, err
	}
	params := insertParams(table)
	errs := make([]error, len(c.urls))
	var wg sync.WaitGroup
	for i := range c.urls {
		wg.Go(func() {
			if c.identity(i).macro == "" {
				errs[i] = fmt.Errorf("%s: %w", c.urls[i], errNoAnswer)
				return
			}
			if _, err := c.send(ctx, i, params, body); err != nil {
				errs[i] = fmt.Errorf("%s: %w", c.urls[i], err)
			}
		})
	}
	wg.Wait()
	stored := 0
	for _, err := range errs {
		if err == nil {
			stored++
		}
	}
	if stored == 0 {
		return 0, fmt.Errorf("clickhouse insert %s on every address: %w", table, errors.Join(errs...))
	}
	return stored, nil
}

func (c *clickhouse) do(ctx context.Context, i int, params url.Values, body []byte) ([]byte, http.Header, error) {
	endpoint, err := url.Parse(c.urls[i])
	if err != nil {
		return nil, nil, err
	}
	if params != nil {
		query := endpoint.Query()
		maps.Copy(query, params)
		endpoint.RawQuery = query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		code, _ := strconv.Atoi(resp.Header.Get("X-ClickHouse-Exception-Code"))
		return nil, resp.Header, &clickhouseError{status: resp.Status, code: code, detail: string(detail)}
	}
	answer, err := io.ReadAll(resp.Body)
	return answer, resp.Header, err
}

// eachLine calls f with each line of a JSONEachRow answer.
func eachLine(answer []byte, f func([]byte) error) error {
	for line := range bytes.SplitSeq(answer, []byte("\n")) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		if err := f(line); err != nil {
			return err
		}
	}
	return nil
}

// quote is a ClickHouse string literal.
func quote(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}
