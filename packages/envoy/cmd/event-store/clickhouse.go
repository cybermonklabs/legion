package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// replicaWait bounds each request to a replica the writer does not serve, so a replica that hangs
// delays the writer by that much and no more.
const replicaWait = 5 * time.Second

// syncWait is each SYNC's receive_timeout, in whole seconds. It is a variable only so that the
// package's fake replicas, each of whose SYNCs that cannot complete waits it out, can shorten it.
var syncWait = replicaWait

// displayHeader names the server that answered; ClickHouse sets it on every HTTP answer.
const displayHeader = "X-ClickHouse-Server-Display-Name"

// codeTimeoutExceeded is TIMEOUT_EXCEEDED (ClickHouse's ErrorCodes.cpp): a SYNC that ran out of
// receive_timeout.
const codeTimeoutExceeded = 159

// configError is a fault of the writer's configuration, which no retry mends: it stops the writer.
type configError struct{ err error }

func (e configError) Error() string { return e.err.Error() }
func (e configError) Unwrap() error { return e.err }

// clickhouseError is a refused request, with the exception code ClickHouse gave, or 0.
type clickhouseError struct {
	status string
	code   int
	detail string
}

func (e *clickhouseError) Error() string { return e.status + ": " + e.detail }

var codePattern = regexp.MustCompile(`Code: (\d+)`)

// exceptionCode is the ClickHouse exception code of err, or 0.
func exceptionCode(err error) int {
	var refused *clickhouseError
	if errors.As(err, &refused) {
		return refused.code
	}
	return 0
}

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

// clickhouse sends each request to the replica it serves, one address per replica, and moves to
// the next address, in order, after any failure. Coverage rows are kept per replica, so each
// address must reach one replica only: the writer reads each address's replica macro when it
// first answers and refuses a second answer from another server.
type clickhouse struct {
	urls           []string
	ids            []replicaIdentity
	current        int
	user, password string
	client         *http.Client
	// lookupHost resolves an address's host; nil is the system resolver.
	lookupHost func(ctx context.Context, host string) ([]string, error)
}

// identity is the identity address i answered with, or none yet.
func (c *clickhouse) identity(i int) replicaIdentity {
	if i < len(c.ids) {
		return c.ids[i]
	}
	return replicaIdentity{}
}

func (c *clickhouse) setIdentity(i int, id replicaIdentity) {
	for len(c.ids) < len(c.urls) {
		c.ids = append(c.ids, replicaIdentity{})
	}
	c.ids[i] = id
}

// serving is the macro of the replica the writer serves.
func (c *clickhouse) serving() string {
	return c.identity(c.current).macro
}

// identify reads address i's replica macro and display name, refusing an address whose host
// resolves to more than one address and two addresses that reach one replica.
func (c *clickhouse) identify(ctx context.Context, i int) error {
	endpoint, err := url.Parse(c.urls[i])
	if err != nil {
		return configError{fmt.Errorf("clickhouse address %s: %w", c.urls[i], err)}
	}
	if host := endpoint.Hostname(); net.ParseIP(host) == nil {
		lookup := c.lookupHost
		if lookup == nil {
			lookup = net.DefaultResolver.LookupHost
		}
		addresses, err := lookup(ctx, host)
		if err != nil {
			return err
		}
		if len(addresses) != 1 {
			return configError{fmt.Errorf("clickhouse address %s resolves to %d addresses (%s): list each replica by a name of its own", c.urls[i], len(addresses), strings.Join(addresses, ", "))}
		}
	}
	body, header, err := c.do(ctx, i, nil, []byte("SELECT getMacro('replica')"))
	if err != nil {
		return err
	}
	macro := strings.TrimSpace(string(body))
	if macro == "" {
		return fmt.Errorf("clickhouse address %s named no replica macro", c.urls[i])
	}
	for j := range c.urls {
		if j != i && c.identity(j).macro == macro {
			return configError{fmt.Errorf("clickhouse addresses %s and %s both reach replica %q", c.urls[j], c.urls[i], macro)}
		}
	}
	c.setIdentity(i, replicaIdentity{macro: macro, display: header.Get(displayHeader)})
	return nil
}

// identifyAll reads the identity of each address that has not answered yet, each within
// replicaWait. An address that does not answer is skipped, so the writer runs with a replica down.
func (c *clickhouse) identifyAll(ctx context.Context) error {
	for i := range c.urls {
		if c.identity(i).macro != "" {
			continue
		}
		idCtx, cancel := context.WithTimeout(ctx, replicaWait)
		err := c.identify(idCtx, i)
		cancel()
		var fatal configError
		if errors.As(err, &fatal) {
			return err
		}
		if err != nil {
			slog.Warn("clickhouse replica did not answer; going on without it", "address", c.urls[i], "error", err)
		}
	}
	return nil
}

// choose moves the writer to the first address, from the one it serves on, that has answered.
func (c *clickhouse) choose() error {
	for range c.urls {
		if c.identity(c.current).macro != "" {
			return nil
		}
		c.current = (c.current + 1) % len(c.urls)
	}
	return errors.New("no clickhouse replica answered")
}

// insert sends body to events.table with deduplication off. Every table's ReplacingMergeTree key
// collapses a repeated row: bus by message_key, gaps by range and reason, coverage by stream and
// replica. Deduplication adds nothing to that, and after a rollback Keeper can still hold the block
// of an insert the writer must make again, which it would then drop. On ClickHouse 26.8
// deduplicate_insert supersedes insert_deduplicate, which alone leaves deduplication on.
func (c *clickhouse) insert(ctx context.Context, table string, body []byte) error {
	params := url.Values{"query": {"INSERT INTO events." + table + " FORMAT JSONEachRow"}, "wait_end_of_query": {"1"}, "deduplicate_insert": {"disable"}}
	if _, err := c.post(ctx, params, body); err != nil {
		return fmt.Errorf("clickhouse insert %s: %w", table, err)
	}
	return nil
}

func (c *clickhouse) query(ctx context.Context, sql string) ([]byte, error) {
	body, err := c.post(ctx, nil, []byte(sql))
	if err != nil {
		return nil, fmt.Errorf("clickhouse query: %w", err)
	}
	return body, nil
}

// post sends to the replica the writer serves; a failure moves it to the next address.
func (c *clickhouse) post(ctx context.Context, params url.Values, body []byte) ([]byte, error) {
	answer, err := c.send(ctx, c.current, params, body)
	if err != nil {
		c.failed(err)
	}
	return answer, err
}

// failed takes a failed request of the replica the writer serves and moves to the next address.
func (c *clickhouse) failed(err error) {
	c.forget(c.current, err)
	if len(c.urls) > 1 {
		failed := c.current
		c.current = (c.current + 1) % len(c.urls)
		slog.Warn("clickhouse replica failed; moving to the next", "failed_replica", failed, "next_replica", c.current, "error", err)
	}
}

// forget sends address i's identity to be read again when err is an answer from another server.
func (c *clickhouse) forget(i int, err error) {
	if errors.As(err, new(errAnsweredAs)) {
		c.setIdentity(i, replicaIdentity{})
	}
}

// send sends to address i and refuses an answer from another server than the one it first
// reached there.
func (c *clickhouse) send(ctx context.Context, i int, params url.Values, body []byte) ([]byte, error) {
	answer, header, err := c.do(ctx, i, params, body)
	if err != nil {
		return nil, err
	}
	if id := c.identity(i); id.macro != "" {
		if display := header.Get(displayHeader); display != id.display {
			return nil, errAnsweredAs{address: c.urls[i], display: display, want: id.display}
		}
	}
	return answer, nil
}

func (c *clickhouse) do(ctx context.Context, i int, params url.Values, body []byte) ([]byte, http.Header, error) {
	endpoint, err := url.Parse(c.urls[i])
	if err != nil {
		return nil, nil, err
	}
	if params != nil {
		query := endpoint.Query()
		for name, values := range params {
			query[name] = values
		}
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
		refused := &clickhouseError{status: resp.Status, detail: string(detail)}
		code := resp.Header.Get("X-ClickHouse-Exception-Code")
		if code == "" {
			if match := codePattern.FindSubmatch(detail); match != nil {
				code = string(match[1])
			}
		}
		refused.code, _ = strconv.Atoi(code)
		return nil, resp.Header, refused
	}
	answer, err := io.ReadAll(resp.Body)
	return answer, resp.Header, err
}

// syncTable sends SYSTEM SYNC REPLICA events.<table> LIGHTWEIGHT to address i, bounded by
// receive_timeout. It returns nil once that replica holds every part its queue held to fetch when
// the SYNC arrived. The HTTP client waits longer than receive_timeout (30 s), so a SYNC that runs
// out of time answers Code 159, not a client timeout.
func (c *clickhouse) syncTable(ctx context.Context, i int, table string) error {
	params := url.Values{"receive_timeout": {strconv.Itoa(int(syncWait / time.Second))}, "wait_end_of_query": {"1"}}
	_, err := c.send(ctx, i, params, []byte("SYSTEM SYNC REPLICA events."+table+" LIGHTWEIGHT"))
	return err
}

// syncReplica syncs events.bus and events.gaps on address i in parallel.
func (c *clickhouse) syncReplica(ctx context.Context, i int) (busErr, gapsErr error) {
	var wg sync.WaitGroup
	wg.Go(func() { busErr = c.syncTable(ctx, i, "bus") })
	wg.Go(func() { gapsErr = c.syncTable(ctx, i, "gaps") })
	wg.Wait()
	return busErr, gapsErr
}

// blocks reads, for events.bus and events.gaps, one past the highest block number of an active
// part that address i holds: the bound below which every part it held has its blocks. A table with
// no part reads 0. ClickHouse numbers a table's first part from block 0, so the highest block alone
// would not tell an empty table from one holding that part.
func (c *clickhouse) blocks(ctx context.Context, i int) (bus, gaps uint64, err error) {
	sql := []byte("SELECT table, toString(max(max_block_number) + 1) AS bound FROM system.parts WHERE database = 'events' AND table IN ('bus', 'gaps') AND active GROUP BY table FORMAT JSONEachRow")
	var answer []byte
	if i == c.current {
		answer, err = c.post(ctx, nil, sql)
	} else {
		answer, err = c.send(ctx, i, nil, sql)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read blocks: %w", err)
	}
	err = eachLine(answer, func(line []byte) error {
		var part struct {
			Table string `json:"table"`
			Bound uint64 `json:"bound,string"`
		}
		if err := json.Unmarshal(line, &part); err != nil {
			return fmt.Errorf("decode blocks: %w", err)
		}
		switch part.Table {
		case "bus":
			bus = part.Bound
		case "gaps":
			gaps = part.Bound
		}
		return nil
	})
	return bus, gaps, err
}

// queuedPart is a part the replica the writer serves is still to fetch or attach.
type queuedPart struct {
	Table string `json:"table"`
	Name  string `json:"new_part_name"`
}

// firstBlock is the lowest block number the part covers: the second field of its name,
// all_<min>_<max>_<level>.
func (p queuedPart) firstBlock() (uint64, error) {
	fields := strings.Split(p.Name, "_")
	if len(fields) < 4 {
		return 0, fmt.Errorf("part name %q", p.Name)
	}
	return strconv.ParseUint(fields[1], 10, 64)
}

// fetchQueue reads the parts of events.bus and events.gaps the replica the writer serves is still
// to fetch or attach.
func (c *clickhouse) fetchQueue(ctx context.Context) ([]queuedPart, error) {
	answer, err := c.query(ctx, "SELECT table, new_part_name FROM system.replication_queue WHERE database = 'events' AND table IN ('bus', 'gaps') AND type IN ('GET_PART', 'ATTACH_PART') FORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	var parts []queuedPart
	err = eachLine(answer, func(line []byte) error {
		var part queuedPart
		if err := json.Unmarshal(line, &part); err != nil {
			return fmt.Errorf("decode replication queue: %w", err)
		}
		parts = append(parts, part)
		return nil
	})
	return parts, err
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
