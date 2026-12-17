package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// store is what the runner reads and records in the event store (clickHouseStore), and what its
// tests stand in for.
type store interface {
	// Rules answers each owner's newest version of its rules.
	Rules(ctx context.Context) ([]storedRule, error)
	// Columns answers the names of the columns query returns, without running it.
	Columns(ctx context.Context, query string) ([]string, error)
	// Items runs query and answers its rows.
	Items(ctx context.Context, query string) ([]item, error)
	// States answers the latest row of each rule's item in events.alert_state.
	States(ctx context.Context) ([]stateRow, error)
	// Record inserts rows into events.alert_state.
	Record(ctx context.Context, rows []stateRow) error
	// ProjectTokens answers, for each Dispatch project key whose Legion daemon has published a
	// state message the store holds, the project token of its newest one.
	ProjectTokens(ctx context.Context) (map[string]string, error)
}

// item is one row a rule's query returned, by the columns the runner reads.
type item struct {
	Key      string
	IssueKey string
	TreeRoot string
	Detail   string
}

// stateRow is one row of events.alert_state: one firing of one rule's item, as of its latest
// write. Times travel in milliseconds since the epoch, UTC.
type stateRow struct {
	Rule      string `json:"rule"`
	ItemKey   string `json:"item_key"`
	Firing    uint32 `json:"firing"`
	Again     uint8  `json:"again"`
	FirstAt   int64  `json:"first_at"`
	LastAt    int64  `json:"last_at"`
	Sent      uint8  `json:"sent"`
	Answer    string `json:"answer"`
	Tries     uint32 `json:"tries"`
	Recipient string `json:"recipient"`
	Holder    string `json:"holder"`
	Reason    string `json:"reason"`
	ClearedAt int64  `json:"cleared_at"`
}

// callTimeout bounds one statement. The runner's settings profile ends a query at 30 s, so a
// statement unanswered past this is one to a server that stopped answering.
const callTimeout = 2 * time.Minute

// clickHouseStore is the event store over ClickHouse's HTTP interface, as the runner's login.
type clickHouseStore struct {
	client *telemetry.Client
}

func (s *clickHouseStore) query(ctx context.Context, statement string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return s.client.Query(ctx, statement)
}

// rulesQuery reads each owner's newest version: a rule its owner left out of that version is no
// rule, whatever an older version held. It reads the rows of that version by their version
// rather than by the table's FINAL, which keeps one row of a name by the order of the inserts,
// and a migration applied again inserts its rows again: LIMIT 1 BY keeps one of such twins.
const rulesQuery = `SELECT name, owner, version, schedule, query, route, sources
FROM events.alert_rules
WHERE (owner, version) IN (SELECT owner, max(version) FROM events.alert_rules GROUP BY owner)
ORDER BY name, version DESC
LIMIT 1 BY name
FORMAT JSONEachRow`

// allVersionsQuery is rulesQuery with no choice of version, the all-versions control's alone.
const allVersionsQuery = `SELECT name, owner, version, schedule, query, route, sources
FROM events.alert_rules
ORDER BY name, version
FORMAT JSONEachRow`

func (s *clickHouseStore) Rules(ctx context.Context) ([]storedRule, error) {
	statement := rulesQuery
	if broken(brokenAllVersions) {
		statement = allVersionsQuery
	}
	answer, err := s.query(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("read the rules: %w", err)
	}
	var rules []storedRule
	err = eachRow(answer, func(line []byte) error {
		var stored storedRule
		if err := json.Unmarshal(line, &stored); err != nil {
			return err
		}
		rules = append(rules, stored)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the rules: %w", err)
	}
	return rules, nil
}

// subquery is query as the inside of a statement's parentheses: a query's own last semicolon
// would end the statement, and its last line comment would comment out the closing parenthesis.
func subquery(query string) string {
	return "(\n" + strings.TrimRight(strings.TrimSpace(query), ";") + "\n)"
}

func (s *clickHouseStore) Columns(ctx context.Context, query string) ([]string, error) {
	answer, err := s.query(ctx, "DESCRIBE TABLE "+subquery(query)+" FORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	var columns []string
	err = eachRow(answer, func(line []byte) error {
		var column struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(line, &column); err != nil {
			return err
		}
		columns = append(columns, column.Name)
		return nil
	})
	return columns, err
}

func (s *clickHouseStore) Items(ctx context.Context, query string) ([]item, error) {
	answer, err := s.query(ctx, "SELECT * FROM "+subquery(query)+" FORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	var items []item
	err = eachRow(answer, func(line []byte) error {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		items = append(items, item{
			Key:      text(row[columnItem]),
			IssueKey: text(row[columnIssueKey]),
			TreeRoot: text(row[columnTreeRoot]),
			Detail:   text(row[columnDetail]),
		})
		return nil
	})
	return items, err
}

// text is a JSONEachRow value as the runner reads a column: a string's own text, nothing for
// null or a missing column, and any other value as ClickHouse wrote it (a number's digits).
func text(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	return string(raw)
}

// statesQuery reads the latest row of each rule's item, its highest firing and of that firing's
// rows the last written: until a merge replaces them, the table holds every write of an item.
const statesQuery = `SELECT rule, item_key, firing, again,
    toUnixTimestamp64Milli(first_at) AS first_at, toUnixTimestamp64Milli(last_at) AS last_at,
    sent, answer, tries, recipient, holder, reason, toUnixTimestamp64Milli(cleared_at) AS cleared_at
FROM events.alert_state
ORDER BY rule, item_key, firing DESC, last_at DESC
LIMIT 1 BY rule, item_key
FORMAT JSONEachRow`

func (s *clickHouseStore) States(ctx context.Context) ([]stateRow, error) {
	answer, err := s.query(ctx, statesQuery)
	if err != nil {
		return nil, fmt.Errorf("read events.alert_state: %w", err)
	}
	var rows []stateRow
	err = eachRow(answer, func(line []byte) error {
		var row stateRow
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read events.alert_state: %w", err)
	}
	return rows, nil
}

// insertedRow is a stateRow as JSONEachRow inserts it: each time as ClickHouse parses a
// DateTime64, in UTC to the millisecond.
type insertedRow struct {
	stateRow
	FirstAt   string `json:"first_at"`
	LastAt    string `json:"last_at"`
	ClearedAt string `json:"cleared_at"`
}

// clickHouseTime is the text ClickHouse reads a DateTime64(3, 'UTC') from.
const clickHouseTime = "2006-01-02 15:04:05.000"

func millisText(ms int64) string { return time.UnixMilli(ms).UTC().Format(clickHouseTime) }

func (s *clickHouseStore) Record(ctx context.Context, rows []stateRow) error {
	var body strings.Builder
	body.WriteString("INSERT INTO events.alert_state (rule, item_key, firing, again, first_at, last_at, sent, answer, tries, recipient, holder, reason, cleared_at) FORMAT JSONEachRow\n")
	for _, row := range rows {
		encoded, err := json.Marshal(insertedRow{stateRow: row, FirstAt: millisText(row.FirstAt), LastAt: millisText(row.LastAt), ClearedAt: millisText(row.ClearedAt)})
		if err != nil {
			return err
		}
		body.Write(encoded)
		body.WriteByte('\n')
	}
	if _, err := s.query(ctx, body.String()); err != nil {
		return fmt.Errorf("record %d rows in events.alert_state: %w", len(rows), err)
	}
	return nil
}

// stateLanes reads the subjects of the Legion state lanes the store holds: a few, one for each
// deployment, read from the table's sort key alone.
const stateLanes = `SELECT DISTINCT subject FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS' AND startsWith(subject, 'notifications.legion.') AND endsWith(subject, '.state')
FORMAT JSONEachRow`

// projectToken is a project token as a Legion daemon spells it (claim.ProjectToken).
var projectToken = regexp.MustCompile(`^[a-z0-9]+$`)

func (s *clickHouseStore) ProjectTokens(ctx context.Context) (map[string]string, error) {
	answer, err := s.query(ctx, stateLanes)
	if err != nil {
		return nil, fmt.Errorf("read the Legion state lanes: %w", err)
	}
	var subjects []string
	err = eachRow(answer, func(line []byte) error {
		var lane struct {
			Subject string `json:"subject"`
		}
		if err := json.Unmarshal(line, &lane); err != nil {
			return err
		}
		token := strings.TrimSuffix(strings.TrimPrefix(lane.Subject, "notifications.legion."), ".state")
		if projectToken.MatchString(token) {
			subjects = append(subjects, "'notifications.legion."+token+".state'")
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the Legion state lanes: %w", err)
	}
	tokens := map[string]string{}
	if len(subjects) == 0 {
		return tokens, nil
	}
	// Each lane's newest message names the project its daemon works for; of two lanes naming one
	// project, the newer names its token.
	answer, err = s.query(ctx, `SELECT subject, project FROM (
    SELECT subject, JSONExtractString(JSONExtractString(body, 'payload'), 'project') AS project, written_at
    FROM events.bus
    WHERE stream = 'ENVOY_NOTIFICATIONS' AND subject IN (`+strings.Join(subjects, ", ")+`)
    ORDER BY subject, written_at DESC
    LIMIT 1 BY subject
)
ORDER BY written_at DESC
FORMAT JSONEachRow`)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the Legion state lanes: %w", err)
	}
	err = eachRow(answer, func(line []byte) error {
		var lane struct {
			Subject string `json:"subject"`
			Project string `json:"project"`
		}
		if err := json.Unmarshal(line, &lane); err != nil {
			return err
		}
		if _, named := tokens[lane.Project]; lane.Project != "" && !named {
			tokens[lane.Project] = strings.TrimSuffix(strings.TrimPrefix(lane.Subject, "notifications.legion."), ".state")
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the projects of the Legion state lanes: %w", err)
	}
	return tokens, nil
}

// eachRow calls fn with each line of a JSONEachRow answer.
func eachRow(answer string, fn func(line []byte) error) error {
	scanner := bufio.NewScanner(strings.NewReader(answer))
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := fn(line); err != nil {
			return fmt.Errorf("decode the row %.200s: %w", line, err)
		}
	}
	return scanner.Err()
}
