//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The refused-squash and failed-stack runs of runtimeLandRefusal, two on B's server and two on H's,
// each written under MERGE_BOT_RUNTIME_COMPARE_DIR/<B|H>/<1|2>/ by its own go test, compare B's
// first run with H's first and B's second with H's second.
const runtimeCompareDirEnv = "MERGE_BOT_RUNTIME_COMPARE_DIR"

type runtimeComparisonManifest struct {
	Case        string            `json:"case"`
	Role        string            `json:"role"`
	RunID       string            `json:"run_id"`
	Commits     map[string]string `json:"commits"`
	Staging     string            `json:"staging"`
	Group       string            `json:"group"`
	BuildCommit string            `json:"build_commit"`
	GitHubURL   string            `json:"github_url"`
	WorkerURL   string            `json:"worker_url"`
	OriginURL   string            `json:"origin_url"`
	ProxyURL    string            `json:"broker_proxy_url"`
	BrokerCA    string            `json:"broker_ca"`
}

type runtimeComparisonRun struct {
	Manifest       runtimeComparisonManifest
	Dump           storetest.DatabaseDump
	GitHub, Worker []runtimeHTTP
}

// runtimeComparisonProjection is one run as the comparator takes it: the whole database, which
// keeps every table but those the rules of the runtime comparison record only, and one table for
// each rule's view of the run. Canonical names each generated value the run holds by its role,
// the same role on B's run and H's, so a projected row's key is the same on both trees.
type runtimeComparisonProjection struct {
	Side      identifierTreeSide
	Canonical map[string]string
	Recorded  map[string]int
	// Summaries is each head's last merge-window summary, as the run posted it.
	Summaries map[string]string
	proxyHost string
}

// runtimeSetTables are the projected tables whose rows are distinct contents: a pass, read or
// post that timing repeats adds no row, and a content only one run holds is a row only one side
// has.
var runtimeSetTables = []string{"runtime_groups", "runtime_window_posts", "runtime_decided_events", "runtime_distinct_reads", "runtime_mergeability_reads", "runtime_evaluator_asks", "runtime_read_token_mints", "runtime_recorded_events"}

// runtimeRecordedEventTypes are the events a run appends for what timing repeats: a group record
// with each group row the merge bot records (mergebotstore.GroupRecordedEventType and RecordGroup,
// mergebot/mergebotstore/store.go:48,260-278 at B d00d0711 and H), and a completed pass's change of
// a repository's stack lending, which a process's first pass of the repository appends whatever the
// lending (mergewindow.StackLendingChangedEventType and storeStackLending,
// mergewindow/evaluator_state.go:170,197-240). Each compares as a distinct content of
// runtime_recorded_events (projectRecordedEvents) and leaves the events table (runtimeTakeOutRecordedEvents).
var runtimeRecordedEventTypes = []string{"merge_bot.group_recorded", "merge_window.stack_lending_changed"}

// runtimeSeqPastRecorded stands for an owner sequence value that a recorded event advanced: the seq
// of an event of the owner after one, the owed_seq the outbox recorded from such a seq, and the
// owner's projects.last_seq, which are recorded only.
const runtimeSeqPastRecorded = "<owner seq past a recorded group or lending event>"

func TestMergeBotRuntimeBToHComparison(t *testing.T) {
	t.Parallel()
	root := os.Getenv(runtimeCompareDirEnv)
	if root == "" {
		t.Fatal(runtimeCompareDirEnv + " must name the directory holding B/1, B/2, H/1 and H/2 runtime outputs")
	}
	for _, name := range []string{"refused-squash", "failed-stack"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var runs [2][2]runtimeComparisonRun
			for tree, role := range []string{"B", "H"} {
				for run := range 2 {
					dir := filepath.Join(root, role, strconv.Itoa(run+1), "merge-bot-runtime", "TestMergeBotStagingRuntime-land-"+name)
					runs[tree][run] = readRuntimeComparisonRun(t, dir)
					got := runs[tree][run].Manifest
					if got.Role != role || got.Case != name || got.RunID == "" {
						t.Fatalf("%s: run identity case=%q role=%q run_id=%q, want case %q role %q and a run id", dir, got.Case, got.Role, got.RunID, name, role)
					}
					t.Logf("runtime run role=%s pair=%d run_id=%s dir=%s", role, run+1, got.RunID, dir)
				}
			}
			reportRuntimeVariation(t, runs)
			for pair, result := range compareRuntimePairs(t, runs, false) {
				result.Bindings = append(result.Bindings, wtobWB43Records(slices.Collect(maps.Keys(runs[0][pair].Dump.Tables)))...)
				if out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); out != "" {
					runtimeWrite(t, filepath.Join(out, "merge-bot-runtime-compare", fmt.Sprintf("%s-pair-%d.json", name, pair+1)), runtimeJSON(t, result))
				}
				if !result.Equal {
					t.Errorf("B%d (run %s) differs from H%d (run %s):\n%s", pair+1, runs[0][pair].Manifest.RunID, pair+1, runs[1][pair].Manifest.RunID, strings.Join(result.Differences, "\n"))
				}
			}
			runtimeComparisonControls(t, runs)
		})
	}
}

func readRuntimeComparisonRun(t *testing.T, dir string) runtimeComparisonRun {
	t.Helper()
	var run runtimeComparisonRun
	for name, target := range map[string]any{"run.json": &run.Manifest, "tables.json": &run.Dump, "github.json": &run.GitHub, "worker-http.json": &run.Worker} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(target); err != nil {
			t.Fatalf("%s/%s: %v", dir, name, err)
		}
	}
	if len(run.Dump.Tables) == 0 || len(run.GitHub) == 0 || len(run.Worker) == 0 {
		t.Fatalf("%s: the run recorded no database (%d tables), no GitHub request (%d) or no worker request (%d)", dir, len(run.Dump.Tables), len(run.GitHub), len(run.Worker))
	}
	return run
}

func projectRuntimeRuns(t *testing.T, runs [2][2]runtimeComparisonRun) [2][2]runtimeComparisonProjection {
	t.Helper()
	var projected [2][2]runtimeComparisonProjection
	for tree := range 2 {
		for run := range 2 {
			var err error
			if projected[tree][run], err = projectRuntimeRun(runs[tree][run]); err != nil {
				t.Fatalf("%s run %d (%s): %v", runs[tree][run].Manifest.Role, run+1, runs[tree][run].Manifest.RunID, err)
			}
		}
	}
	return projected
}

// compareRuntimePairs compares B's first run with H's first and B's second with H's second. Outside
// a control it also compares each tree's two runs: content one tree's runs do not agree on fails as
// variation within a tree, which no binding explains.
func compareRuntimePairs(t *testing.T, runs [2][2]runtimeComparisonRun, control bool) [2]identifierComparisonResult {
	t.Helper()
	projected := projectRuntimeRuns(t, runs)
	var results [2]identifierComparisonResult
	for pair := range 2 {
		left, right := projected[0][pair], projected[1][pair]
		cfg, err := runtimeComparisonConfig(left, right, control)
		if err != nil {
			t.Fatal(err)
		}
		results[pair] = compareIdentifierTreeDumps(left.Side, right.Side, cfg)
		t.Logf("runtime recorded counts pair=%d B=%v H=%v", pair+1, left.Recorded, right.Recorded)
	}
	if control {
		return results
	}
	for tree := range 2 {
		cfg, err := runtimeComparisonConfig(projected[tree][0], projected[tree][1], true)
		if err != nil {
			t.Fatal(err)
		}
		if within := compareIdentifierTreeDumps(projected[tree][0].Side, projected[tree][1].Side, cfg); !within.Equal {
			t.Errorf("architect review required: %s's runs %s and %s differ from each other:\n%s", runs[tree][0].Manifest.Role,
				runs[tree][0].Manifest.RunID, runs[tree][1].Manifest.RunID, strings.Join(within.Differences, "\n"))
		}
	}
	return results
}

// reportRuntimeVariation names each projected content a run holds that another of the four lacks:
// one present in one of a tree's runs and absent from its other fails as variation within a tree;
// one each tree's two runs agree on that B and H do not fails as a difference of the builds.
func reportRuntimeVariation(t *testing.T, runs [2][2]runtimeComparisonRun) {
	t.Helper()
	projected := projectRuntimeRuns(t, runs)
	for _, table := range runtimeSetTables {
		var present [2][2]map[string]bool
		all := map[string]bool{}
		for tree := range 2 {
			for run := range 2 {
				present[tree][run] = map[string]bool{}
				for _, row := range projected[tree][run].Side.ExtraTables[table] {
					present[tree][run][row.Key], all[row.Key] = true, true
				}
			}
		}
		for _, key := range slices.Sorted(maps.Keys(all)) {
			b1, b2, h1, h2 := present[0][0][key], present[0][1][key], present[1][0][key], present[1][1][key]
			switch {
			case b1 == h1 && b2 == h2:
			case b1 != b2 || h1 != h2:
				t.Errorf("architect review required: %s[%s] varies within a tree: B1=%t B2=%t H1=%t H2=%t (runs B %s, %s; H %s, %s)", table, key, b1, b2, h1, h2,
					runs[0][0].Manifest.RunID, runs[0][1].Manifest.RunID, runs[1][0].Manifest.RunID, runs[1][1].Manifest.RunID)
			default:
				t.Errorf("B-to-H difference stable in each tree's two runs: %s[%s] B=%t H=%t", table, key, b1, h1)
			}
		}
	}
}

func runtimeRows(dump storetest.DatabaseDump, name string) ([]map[string]any, error) {
	table, found := dump.Tables[name]
	if !found {
		return nil, fmt.Errorf("the database dump holds no table %s", name)
	}
	rows := make([]map[string]any, 0, len(table.Rows))
	for _, raw := range table.Rows {
		var row map[string]any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&row); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func runtimeValueJSON(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// runtimeContentKey is a projected row's key: its content with each generated value written as
// its role, longest value first so no value replaces part of a longer one.
func runtimeContentKey(value any, canonical map[string]string) string {
	keys := slices.SortedFunc(maps.Keys(canonical), func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	replacements := make([]string, 0, 2*len(keys))
	for _, key := range keys {
		replacements = append(replacements, key, canonical[key])
	}
	text := strings.NewReplacer(replacements...).Replace(runtimeValueJSON(value))
	return fmt.Sprintf("content=%x", sha256.Sum256([]byte(text)))
}

func projectRuntimeRun(run runtimeComparisonRun) (runtimeComparisonProjection, error) {
	out := runtimeComparisonProjection{
		Side:      identifierTreeSide{Dump: run.Dump, ExtraTables: map[string][]r4TableRow{}},
		Canonical: map[string]string{},
		Recorded:  map[string]int{},
		Summaries: map[string]string{},
	}
	// A merge-window summary names a head by its first seven characters, as git abbreviates it.
	for _, role := range slices.Sorted(maps.Keys(run.Manifest.Commits)) {
		commit := run.Manifest.Commits[role]
		if out.Canonical[commit] == "" {
			out.Canonical[commit] = "<commit:" + role + ">"
		}
		if short := commit[:min(7, len(commit))]; out.Canonical[short] == "" {
			out.Canonical[short] = "<abbreviated-commit:" + role + ">"
		}
	}
	proxy, err := url.Parse(run.Manifest.ProxyURL)
	if err != nil || proxy.Host == "" || run.Manifest.BrokerCA == "" {
		return out, fmt.Errorf("the run names no broker proxy %q or no broker certificate (%v)", run.Manifest.ProxyURL, err)
	}
	out.proxyHost = proxy.Host
	for role, value := range map[string]string{"staging": run.Manifest.Staging, "group": run.Manifest.Group, "build-commit": run.Manifest.BuildCommit,
		"github-url": run.Manifest.GitHubURL, "worker-url": run.Manifest.WorkerURL, "origin-url": run.Manifest.OriginURL, "broker-proxy-host": proxy.Host} {
		if value == "" {
			return out, fmt.Errorf("the run names no %s", role)
		}
		out.Canonical[value] = "<" + role + ">"
	}
	for _, table := range append([]string{"runtime_starting_group", "runtime_final_group", "runtime_final_checks", "runtime_github_wire", "runtime_worker_wire"}, runtimeSetTables...) {
		out.Side.ExtraTables[table] = []r4TableRow{}
	}
	merges, err := runtimeRows(run.Dump, "merge_bot_merges")
	if err != nil {
		return out, err
	}
	slices.SortFunc(merges, func(a, b map[string]any) int {
		return strings.Compare(fmt.Sprint(a["intended_at"]), fmt.Sprint(b["intended_at"]))
	})
	for i, row := range merges {
		out.Canonical["merge-bot-merge-"+fmt.Sprint(row["id"])] = fmt.Sprintf("<merge-journal:%d>", i+1)
	}
	if err := out.projectGroups(run); err != nil {
		return out, err
	}
	if err := out.projectRecordedEvents(run); err != nil {
		return out, err
	}
	if err := out.projectDecisionJournal(run); err != nil {
		return out, err
	}
	if err := out.projectRequests(run.GitHub, false, run.Manifest.BrokerCA); err != nil {
		return out, err
	}
	if err := out.projectRequests(run.Worker, true, run.Manifest.BrokerCA); err != nil {
		return out, err
	}
	if err := out.bindCopies(); err != nil {
		return out, err
	}
	if err := out.bindHorizon(); err != nil {
		return out, err
	}
	for _, table := range []string{"merge_bot_judgements", "merge_window_post_attempts"} {
		out.Recorded[table] = len(run.Dump.Tables[table].Rows)
	}
	for name := range out.Side.ExtraTables {
		slices.SortFunc(out.Side.ExtraTables[name], func(a, b r4TableRow) int { return strings.Compare(a.Key, b.Key) })
	}
	return out, nil
}

// bindHorizon writes the event horizon's safe id, the highest event id at or below which every
// event is final (events/horizon.go:8), as the events it covers, each by its runtimeSourceRoles
// name: which of two pull requests' events takes the lower id is the run's timing, not its content.
// A recorded event (runtimeRecordedEventTypes), whose count follows timing, is not named.
func (p *runtimeComparisonProjection) bindHorizon() error {
	roles, err := runtimeSourceRoles(p.Side.Dump)
	if err != nil {
		return err
	}
	var unread error
	if err := p.editRows("event_horizon", func(row map[string]any) {
		safe, err := strconv.ParseInt(fmt.Sprint(row["safe"]), 10, 64)
		if err != nil {
			unread = fmt.Errorf("event_horizon row %v holds no event id as safe: %w", row["id"], err)
			return
		}
		covered := []any{}
		for _, id := range slices.Sorted(maps.Keys(roles["events"])) {
			role := roles["events"][id]
			if slices.ContainsFunc(runtimeRecordedEventTypes, func(kind string) bool { return strings.HasPrefix(role, "<events:"+kind+"#") }) {
				continue
			}
			if n, err := strconv.ParseInt(id, 10, 64); err == nil && n <= safe {
				covered = append(covered, role)
			}
		}
		slices.SortFunc(covered, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
		row["safe"] = covered
	}); err != nil {
		return err
	}
	return unread
}

// projectRecordedEvents takes each recorded event (runtimeRecordedEventTypes) as a distinct content
// of runtime_recorded_events: its type, owner, actor and notify, and its payload but the counters
// and generated values a group row's are (a group record's group id, judgement and pass_at; a
// lending change's pass number, which storeStackLending draws from merge_window_judgements, and
// pass_at), each pass_at held to its run's window. It counts each type in Recorded. The owner
// sequence such an event advances is recorded only: each later event's seq of that owner, the
// owed_seq the outbox recorded at or past the first such seq, and the owner's projects.last_seq.
func (p *runtimeComparisonProjection) projectRecordedEvents(run runtimeComparisonRun) error {
	rows, err := runtimeRows(run.Dump, "events")
	if err != nil {
		return err
	}
	window := identifierTreeWindow(run.Dump)
	first := map[string]int64{}
	for _, row := range rows {
		kind := fmt.Sprint(row["type"])
		if !slices.Contains(runtimeRecordedEventTypes, kind) {
			continue
		}
		payload, _ := row["payload"].(map[string]any)
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(payload["pass_at"]))
		if err != nil || !window.contains(at) {
			return fmt.Errorf("event %v (%s) has pass_at %v outside its run's window %s..%s (%v)", row["id"], kind, payload["pass_at"],
				window.Start.Format(time.RFC3339Nano), window.End.Format(time.RFC3339Nano), err)
		}
		kept := map[string]any{}
		fields := []string{"repo", "mode", "members", "waits"}
		if kind == "merge_window.stack_lending_changed" {
			fields = []string{"repo", "lending"}
		}
		for _, field := range fields {
			kept[field] = payload[field]
		}
		p.addSet("runtime_recorded_events", map[string]any{"type": kind, "project_key": row["project_key"], "actor": row["actor"], "notify": row["notify"], "payload": kept})
		p.Recorded["events: "+kind]++
		owner := fmt.Sprint(row["project_key"])
		seq, err := strconv.ParseInt(fmt.Sprint(row["seq"]), 10, 64)
		if err != nil {
			return fmt.Errorf("event %v (%s) holds no seq: %w", row["id"], kind, err)
		}
		if least, held := first[owner]; !held || seq < least {
			first[owner] = seq
		}
	}
	if err := p.editRows("events", func(row map[string]any) {
		least, held := first[fmt.Sprint(row["project_key"])]
		if !held || slices.Contains(runtimeRecordedEventTypes, fmt.Sprint(row["type"])) {
			return
		}
		for _, column := range []string{"seq", "owed_seq"} {
			if n, err := strconv.ParseInt(fmt.Sprint(row[column]), 10, 64); err == nil && (n > least || column == "owed_seq" && n >= least) {
				row[column] = runtimeSeqPastRecorded
				p.Recorded["recorded owner sequence: events."+column]++
			}
		}
	}); err != nil {
		return err
	}
	return p.editRows("projects", func(row map[string]any) {
		if _, held := first[fmt.Sprint(row["key"])]; held {
			row["last_seq"] = runtimeSeqPastRecorded
			p.Recorded["recorded owner sequence: projects.last_seq"]++
		}
	})
}

// runtimeTakeOutRecordedEvents takes each recorded event out of the events table on both sides:
// runtime_recorded_events compares it by its content (projectRecordedEvents).
func runtimeTakeOutRecordedEvents(table string, left, right []r4TableRow) (leftKeys, rightKeys []string, why string, err error) {
	if table != "events" {
		return nil, nil, "", nil
	}
	recorded := func(rows []r4TableRow) []string {
		var keys []string
		for _, row := range rows {
			if slices.Contains(runtimeRecordedEventTypes, fmt.Sprint(row.Columns["type"])) {
				keys = append(keys, row.Key)
			}
		}
		return keys
	}
	return recorded(left), recorded(right), "a recorded group or lending event, which runtime_recorded_events compares by its payload apart from its counters", nil
}

// TestMergeBotRuntimeRecordedEventsCompareByPayloadApartFromCounters holds the runtime comparison of
// the recorded events (runtimeRecordedEventTypes): a group record and a lending change match one of
// the other tree's by payload, apart from the group id, judgement, pass number and pass_at, and the
// owner sequence they advance is recorded only, so an H run with one more pass, whose group record
// repeats one B holds, every later number one higher, compares equal, and so does one whose extra
// pass stored a lending change first, its numbers up to B's change two higher. A group record whose
// members no B record holds, a lending change of other lending, a pass_at outside its run's window,
// and the same runs compared without the rule's take-out each fail.
func TestMergeBotRuntimeRecordedEventsCompareByPayloadApartFromCounters(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	at := func(minutes int) string {
		return start.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339Nano)
	}
	type event struct {
		kind                      string
		seq, owed, number, minute int
		group, members, lending   string
	}
	row := func(id int, e event) json.RawMessage {
		owed := "null"
		if e.owed > 0 {
			owed = strconv.Itoa(e.owed)
		}
		var payload string
		switch e.kind {
		case "merge_bot.group_recorded":
			payload = fmt.Sprintf(`{"repo":"acme/runtime","group":%q,"judgement":%d,"pass_at":%q,"mode":"land","members":%s,"waits":[]}`, e.group, e.number, at(e.minute), e.members)
		case "merge_window.stack_lending_changed":
			payload = fmt.Sprintf(`{"repo":"acme/runtime","pass":%d,"pass_at":%q,"lending":%s}`, e.number, at(e.minute), e.lending)
		default:
			payload = `{}`
		}
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"project_key":"ACME","seq":%d,"owed_seq":%s,"type":%q,"actor":{"kind":"system","id":"runtime"},"notify":false,"payload":%s}`,
			id, e.seq, owed, e.kind, payload))
	}
	project := func(t *testing.T, events ...event) runtimeComparisonProjection {
		t.Helper()
		rows := make([]json.RawMessage, len(events))
		for i, e := range events {
			rows[i] = row(i+1, e)
		}
		dump := storetest.DatabaseDump{WindowStart: start, WindowEnd: start.Add(time.Hour), Tables: map[string]storetest.DatabaseTable{
			"events":   {PrimaryKey: []string{"id"}, Columns: map[string]storetest.DatabaseColumn{"id": {Type: "bigint", Default: "nextval('events_id_seq'::regclass)"}}, Rows: rows},
			"projects": {PrimaryKey: []string{"key"}, Rows: []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"key":"ACME","last_seq":%d}`, events[len(events)-1].seq))}},
		}}
		p := runtimeComparisonProjection{Side: identifierTreeSide{Dump: dump, ExtraTables: map[string][]r4TableRow{"runtime_recorded_events": {}}}, Canonical: map[string]string{}, Recorded: map[string]int{}}
		if err := p.projectRecordedEvents(runtimeComparisonRun{Dump: dump}); err != nil {
			t.Fatal(err)
		}
		return p
	}
	compare := func(b, h runtimeComparisonProjection, takeOut bool) identifierComparisonResult {
		cfg := identifierTreeCompareConfig{Control: true}
		if takeOut {
			cfg.TakeOut = runtimeTakeOutRecordedEvents
		}
		return compareIdentifierTreeDumps(b.Side, h.Side, cfg)
	}
	const one, two = `[{"number":1,"lower":0}]`, `[{"number":1,"lower":0},{"number":2,"lower":1}]`
	const lent, other = `[{"lower":1,"lender":2,"stack":7,"trunk":"main"}]`, `[{"lower":1,"lender":3,"stack":7,"trunk":"main"}]`
	group := func(seq, number, minute int, id, members string) event {
		return event{kind: "merge_bot.group_recorded", seq: seq, number: number, minute: minute, group: id, members: members}
	}
	lending := func(seq, number, minute int, edges string) event {
		return event{kind: "merge_window.stack_lending_changed", seq: seq, number: number, minute: minute, lending: edges}
	}
	update := func(seq, owed int) event { return event{kind: "issue.updated", seq: seq, owed: owed} }
	b := project(t, update(1, 1), lending(2, 3, 1, "[]"), group(3, 4, 2, "g-b1", one), group(4, 5, 3, "g-b2", two), lending(5, 6, 3, lent), update(6, 6))
	equal := []struct {
		name string
		h    runtimeComparisonProjection
	}{
		{"each-recorded-event-matched-by-payload", project(t, update(1, 1), lending(2, 3, 1, "[]"), group(3, 4, 4, "g-h1", one), group(4, 5, 5, "g-h2", two), lending(5, 6, 5, lent), update(6, 6))},
		{"one-more-pass-every-later-number-one-higher", project(t, update(1, 1), lending(2, 3, 1, "[]"), group(3, 4, 4, "g-h1", one), group(4, 5, 4, "g-h0", one),
			group(5, 6, 5, "g-h2", two), lending(6, 7, 5, lent), update(7, 7))},
		{"an-extra-pass-storing-the-lending-first-two-higher-up-to-b's-change", project(t, update(1, 1), lending(2, 3, 1, "[]"), group(3, 4, 4, "g-h1", one),
			group(4, 5, 4, "g-h0", two), lending(5, 6, 4, lent), group(6, 7, 5, "g-h2", two), update(7, 7))},
	}
	for _, c := range equal {
		t.Run(c.name, func(t *testing.T) {
			if res := compare(b, c.h, true); !res.Equal {
				t.Fatalf("%s must compare equal: %v", c.name, res.Differences)
			}
		})
	}
	t.Run("the-same-runs-without-the-rule-differ", func(t *testing.T) {
		res := compare(b, equal[1].h, false)
		if res.Equal {
			t.Fatal("one more pass's recorded event and the sequence it advanced must differ without the rule's take-out")
		}
		t.Logf("must-fail control the same runs without the rule: %v", res.Differences)
	})
	for _, c := range []struct {
		name string
		h    runtimeComparisonProjection
	}{
		{"a-group-record-of-other-members", project(t, update(1, 1), lending(2, 3, 1, "[]"), group(3, 4, 4, "g-h1", two), group(4, 5, 5, "g-h2", two), lending(5, 6, 5, lent), update(6, 6))},
		{"a-lending-change-of-other-lending", project(t, update(1, 1), lending(2, 3, 1, "[]"), group(3, 4, 4, "g-h1", one), group(4, 5, 5, "g-h2", two), lending(5, 6, 5, other), update(6, 6))},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := compare(b, c.h, true)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "runtime_recorded_events") }) {
				t.Fatalf("%s must differ in runtime_recorded_events: %v", c.name, res.Differences)
			}
			t.Logf("must-fail control %s: %v", c.name, res.Differences)
		})
	}
	t.Run("a-pass_at-outside-its-run's-window", func(t *testing.T) {
		late := lending(2, 3, 90, "[]")
		dump := storetest.DatabaseDump{WindowStart: start, WindowEnd: start.Add(time.Hour), Tables: map[string]storetest.DatabaseTable{
			"events":   {PrimaryKey: []string{"id"}, Rows: []json.RawMessage{row(1, late)}},
			"projects": {PrimaryKey: []string{"key"}, Rows: []json.RawMessage{json.RawMessage(`{"key":"ACME","last_seq":2}`)}},
		}}
		p := runtimeComparisonProjection{Side: identifierTreeSide{Dump: dump, ExtraTables: map[string][]r4TableRow{"runtime_recorded_events": {}}}, Canonical: map[string]string{}, Recorded: map[string]int{}}
		err := p.projectRecordedEvents(runtimeComparisonRun{Dump: dump})
		if err == nil || !strings.Contains(err.Error(), "outside its run's window") {
			t.Fatalf("a pass_at outside its run's window must fail the projection by name: %v", err)
		}
		t.Logf("must-fail control a pass_at outside its run's window: %v", err)
	})
}

// TestMergeBotRuntimeLendingFirstPassNumbersTwoHigherUpToTheChange holds the live control's extra
// pass that stores the lending change first (runtimeAddPassStoringLendingFirst) to Verification's
// numbering, on a run whose passes drew 1, then the first pass's lending change 2, then 3, then 4
// whose pass stored the change at 5, then 6: the extra pass takes 4 and the change 5, the pass that
// stored it 6 and the last pass 7, numbers before 4 stay, and runtimeLendingFirstNumbering accepts
// it. The same run with the stored pass one higher, not two, fails the numbering naming the place.
func TestMergeBotRuntimeLendingFirstPassNumbersTwoHigherUpToTheChange(t *testing.T) {
	t.Parallel()
	group := func(judgement int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":"g-%d","repo":"acme/runtime","judgement":%d,"mode":"land"}`, judgement, judgement))
	}
	event := func(id int, kind, payload string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"project_key":"ACME","seq":%d,"owed_seq":null,"type":%q,"payload":%s}`, id, id, kind, payload))
	}
	recorded := func(id, judgement int) json.RawMessage {
		return event(id, "merge_bot.group_recorded", fmt.Sprintf(`{"repo":"acme/runtime","group":"g-%d","judgement":%d}`, judgement, judgement))
	}
	lent := func(id, pass int, edges string) json.RawMessage {
		return event(id, "merge_window.stack_lending_changed", fmt.Sprintf(`{"repo":"acme/runtime","pass":%d,"lending":%s}`, pass, edges))
	}
	original := runtimeComparisonRun{
		Dump: storetest.DatabaseDump{Tables: map[string]storetest.DatabaseTable{
			"merge_bot_groups":     {Rows: []json.RawMessage{group(1), group(3), group(4), group(6)}},
			"merge_bot_judgements": {Rows: []json.RawMessage{json.RawMessage(`{"repo":"acme/runtime","judgement":6}`)}},
			"events": {Rows: []json.RawMessage{recorded(1, 1), lent(2, 2, "[]"), recorded(3, 3), recorded(4, 4),
				lent(5, 5, `[{"lower":1,"lender":2}]`), recorded(6, 6)}},
			"projects":                   {Rows: []json.RawMessage{json.RawMessage(`{"key":"ACME","last_seq":6}`)}},
			"merge_window_post_attempts": {},
		}},
		GitHub: []runtimeHTTP{{Method: http.MethodPost, URL: runtimeRepoPath + "/check-runs", Body: `{"name":"merge-window"}`, Status: http.StatusCreated, Answer: `{"id":10}`}},
	}
	changed := runtimeCloneRuns(t, [2][2]runtimeComparisonRun{{original, original}, {original, original}})[1][0]
	runtimeAddPassStoringLendingFirst(t, &changed)
	want := map[string][]int64{
		"merge_bot_groups.judgement":              {1, 3, 4, 6, 7},
		"merge_bot_judgements.judgement":          {7},
		"merge_bot.group_recorded judgement":      {1, 3, 4, 6, 7},
		"merge_window.stack_lending_changed pass": {2, 5},
	}
	if got := runtimeJudgementNumbers(t, &changed); !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the extra pass storing the change first numbers the run %v, want %v", got, want)
	}
	var moved map[string]any
	for _, row := range runtimeDumpRows(t, &changed, "events") {
		if payload, _ := row["payload"].(map[string]any); row["type"] == "merge_window.stack_lending_changed" && fmt.Sprint(payload["pass"]) == "5" {
			moved = payload
		}
	}
	if moved == nil || runtimeValueJSON(moved["lending"]) != `[{"lender":2,"lower":1}]` {
		t.Fatalf("the change the extra pass stored must be the run's last, at 5: %v", moved)
	}
	if err := runtimeLendingFirstNumbering(t, &original, &changed); err != nil {
		t.Fatal(err)
	}
	groups := runtimeDumpRows(t, &changed, "merge_bot_groups")
	for _, row := range groups {
		if fmt.Sprint(row["judgement"]) == "6" {
			row["judgement"] = 5
		}
	}
	runtimeSetRows(&changed, "merge_bot_groups", groups)
	err := runtimeLendingFirstNumbering(t, &original, &changed)
	if err == nil || !strings.Contains(err.Error(), "merge_bot_groups.judgement holds [1 3 4 5 7], want [1 3 4 6 7]") {
		t.Fatalf("the stored pass one higher, not two, must fail the numbering naming merge_bot_groups.judgement: %v", err)
	}
	t.Logf("must-fail control the stored pass one higher, not two: %v", err)
}

// projectGroups is merge_bot_groups by SameGroup's fields: the group the staging started from, the
// run's last group, and every group row as a distinct content.
func (p *runtimeComparisonProjection) projectGroups(run runtimeComparisonRun) error {
	groups, err := runtimeRows(run.Dump, "merge_bot_groups")
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		return fmt.Errorf("the run recorded no group")
	}
	slices.SortFunc(groups, func(a, b map[string]any) int {
		return strings.Compare(fmt.Sprint(a["pass_at"]), fmt.Sprint(b["pass_at"]))
	})
	p.Recorded["merge_bot_groups"] = len(groups)
	for i, row := range groups {
		group := runtimeSameGroup(row)
		p.addSet("runtime_groups", group)
		if fmt.Sprint(row["id"]) == run.Manifest.Group {
			p.Side.ExtraTables["runtime_starting_group"] = []r4TableRow{{Key: "starting", Columns: group}}
		}
		if i == len(groups)-1 {
			p.Side.ExtraTables["runtime_final_group"] = []r4TableRow{{Key: "last", Columns: group}}
		}
	}
	if len(p.Side.ExtraTables["runtime_starting_group"]) != 1 {
		return fmt.Errorf("merge_bot_groups holds no row of the staging's group %s", run.Manifest.Group)
	}
	return nil
}

// projectDecisionJournal pairs each merge_window_events row with the same event of the other run
// before anything it decided is compared: its repository, pull request, head, kind, source and
// bound source_id, and among rows that share those, the order of event_at.
func (p *runtimeComparisonProjection) projectDecisionJournal(run runtimeComparisonRun) error {
	journal, err := runtimeRows(run.Dump, "merge_window_events")
	if err != nil {
		return err
	}
	sources, err := runtimeSourceRoles(run.Dump)
	if err != nil {
		return err
	}
	p.Recorded["merge_window_events"] = len(journal)
	slices.SortFunc(journal, func(a, b map[string]any) int {
		return strings.Compare(fmt.Sprint(a["event_at"]), fmt.Sprint(b["event_at"]))
	})
	ordinals := map[string]int{}
	for _, row := range journal {
		if row["decided_at"] == nil {
			return fmt.Errorf("merge_window_events row %v is undecided", row["id"])
		}
		identity := map[string]any{}
		for _, column := range []string{"repo", "number", "head", "kind", "source", "source_id"} {
			identity[column] = row[column]
		}
		if row["source"] == "dispatch" {
			role, err := runtimeJournalSourceRole(sources, fmt.Sprint(row["kind"]), fmt.Sprint(row["source_id"]))
			if err != nil {
				return fmt.Errorf("merge_window_events row %v: %w", row["id"], err)
			}
			if role != "" {
				identity["source_id"] = role
			}
		}
		key := runtimeContentKey(identity, p.Canonical)
		ordinals[key]++
		decided := maps.Clone(identity)
		for _, column := range []string{"event_at", "decided_at", "verdict", "changed", "holders", "mergeable"} {
			decided[column] = row[column]
		}
		p.Side.ExtraTables["runtime_decided_events"] = append(p.Side.ExtraTables["runtime_decided_events"], r4TableRow{Key: fmt.Sprintf("%s#%d", key, ordinals[key]), Columns: decided})
	}
	return nil
}

// runtimeJournalSources are the tables whose rows a Dispatch journal row of each kind takes its
// source_id from (merge_window_dispatch_rows' callers, store/migrations/20261217165232_merge_window_events.up.sql:178-217).
// A group row's source_id is its staging's id, which the run's Canonical names.
var runtimeJournalSources = map[string][]string{
	"rank":        {"events"},
	"issue_link":  {"events"},
	"result":      {"events", "workflow_nodes"},
	"design_gate": {"design_gate_changes"},
}

// runtimeJournalSourceRole is the name of the row a Dispatch journal row of kind takes its
// source_id from, or "" for a kind whose source no table here holds.
func runtimeJournalSourceRole(sources map[string]map[string]string, kind, id string) (string, error) {
	var found []string
	for _, table := range runtimeJournalSources[kind] {
		if role, held := sources[table][id]; held {
			found = append(found, role)
		}
	}
	switch {
	case len(found) > 1:
		return "", fmt.Errorf("source_id %s of kind %s names a row of each of %v", id, kind, found)
	case len(found) == 1:
		return found[0], nil
	case len(runtimeJournalSources[kind]) > 0:
		return "", fmt.Errorf("source_id %s of kind %s names no row of %v", id, kind, runtimeJournalSources[kind])
	}
	return "", nil
}

// runtimeSourceRoles names each row of the tables a Dispatch journal row can take its source_id
// from, by table and id: the table, the fields that say what the row is, and its place by id among
// that table's rows of those fields.
func runtimeSourceRoles(dump storetest.DatabaseDump) (map[string]map[string]string, error) {
	roles := map[string]map[string]string{}
	for _, table := range []string{"events", "design_gate_changes", "workflow_nodes"} {
		rows, err := runtimeRows(dump, table)
		if err != nil {
			return nil, err
		}
		slices.SortFunc(rows, func(a, b map[string]any) int {
			x, xErr := strconv.ParseInt(fmt.Sprint(a["id"]), 10, 64)
			y, yErr := strconv.ParseInt(fmt.Sprint(b["id"]), 10, 64)
			if xErr != nil || yErr != nil {
				return strings.Compare(fmt.Sprint(a["id"]), fmt.Sprint(b["id"]))
			}
			return cmp.Compare(x, y)
		})
		roles[table] = map[string]string{}
		seen := map[string]int{}
		for _, row := range rows {
			what := table
			for _, field := range []string{"type", "kind", "issue_key", "issue"} {
				if value, held := row[field]; held && value != nil {
					what += ":" + fmt.Sprint(value)
				}
			}
			seen[what]++
			roles[table][fmt.Sprint(row["id"])] = fmt.Sprintf("<%s#%d>", what, seen[what])
		}
	}
	return roles, nil
}

// runtimeSameGroup is a merge_bot_groups row as mergebot.SameGroup compares groups.
func runtimeSameGroup(row map[string]any) map[string]any {
	group := map[string]any{}
	for _, column := range []string{"repo", "mode", "base_sha", "size", "waits"} {
		group[column] = row[column]
	}
	for column, fields := range map[string][]string{
		"members":  {"number", "head", "lower", "order_link", "order_holders"},
		"left_out": {"number", "reason", "check", "behind", "fact"},
	} {
		items := []any{}
		values, _ := row[column].([]any)
		for _, value := range values {
			item, _ := value.(map[string]any)
			kept := map[string]any{}
			for _, field := range fields {
				if v, ok := item[field]; ok {
					kept[field] = v
				}
			}
			items = append(items, kept)
		}
		group[column] = items
	}
	return group
}

func (p *runtimeComparisonProjection) addSet(table string, row map[string]any) {
	key := runtimeContentKey(row, p.Canonical)
	if !slices.ContainsFunc(p.Side.ExtraTables[table], func(r r4TableRow) bool { return r.Key == key }) {
		p.Side.ExtraTables[table] = append(p.Side.ExtraTables[table], r4TableRow{Key: key, Columns: row})
	}
}

func runtimeDecodeBody(text string) any {
	if text == "" {
		return ""
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if decoder.Decode(&value) == nil && !decoder.More() {
		return value
	}
	return text
}

// projectRequests sorts the run's requests by the rules: the mergeability queries as the pull
// requests they name with GitHub's head and base, every other read as a distinct method, URL and
// body, each installation token minted with read permissions alone as a distinct method, URL and
// body, each merge-window post (create or patch) as a distinct content with each head's last one
// apart, the evaluator's worker asks as distinct contents, and every other write exactly, as many
// times as it was made.
func (p *runtimeComparisonProjection) projectRequests(requests []runtimeHTTP, worker bool, brokerCA string) error {
	created := map[string]map[string]any{}
	last := map[string]map[string]any{}
	seen := map[string]int{}
	for _, request := range requests {
		path, _, _ := strings.Cut(request.URL, "?")
		body := runtimeDecodeBody(request.Body)
		answer := runtimeDecodeBody(request.Answer)
		object, _ := body.(map[string]any)
		switch {
		case !worker && path == "/graphql" && strings.Contains(fmt.Sprint(object["query"]), "mergeable}"):
			if err := p.projectMergeability(object, answer); err != nil {
				return err
			}
			continue
		case !worker && request.Method == http.MethodPost && path == runtimeRepoPath+"/check-runs" && object["name"] == "merge-window",
			!worker && request.Method == http.MethodPatch && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/"):
			post, err := p.projectWindowPost(request, path, object, answer, created)
			if err != nil {
				return err
			}
			if post != nil {
				last[fmt.Sprint(post["head"])] = post
				if output, _ := post["output"].(map[string]any); output != nil {
					p.Summaries[fmt.Sprint(post["head"])], _ = output["summary"].(string)
				}
				continue
			}
		case !worker && (request.Method == http.MethodGet || path == "/graphql"):
			p.addSet("runtime_distinct_reads", map[string]any{"method": request.Method, "url": request.URL, "body": body})
			p.Recorded["distinct_read_calls"]++
			continue
		case !worker && runtimeReadTokenMint(request.Method, path, object):
			p.addSet("runtime_read_token_mints", map[string]any{"method": request.Method, "url": request.URL, "body": body})
			p.Recorded["read_token_mints"]++
			continue
		}
		bearer := request.Bearer
		switch {
		case request.Profile != "":
			bearer = "<broker-profile:" + request.Profile + ">"
		case strings.HasPrefix(bearer, "Bearer ") && strings.Count(bearer, ".") == 2:
			bearer = "<signed-app-jwt>"
		}
		if worker {
			p.bindWorkerCredentials(object, request.Profile, brokerCA)
		}
		row := map[string]any{"method": request.Method, "url": request.URL, "bearer": bearer, "body": body, "status": json.Number(strconv.Itoa(request.Status)), "answer": answer}
		if request.AnswerBytes != nil {
			row["answer_bytes"] = fmt.Sprintf("sha256:%x", sha256.Sum256(request.AnswerBytes))
		}
		p.bindGeneratedRequestValues(row)
		if worker && path != "/v1/staging" && path != "/v1/staging-refs/delete" {
			p.addSet("runtime_evaluator_asks", row)
			p.Recorded["evaluator_asks"]++
			continue
		}
		table := "runtime_github_wire"
		if worker {
			table = "runtime_worker_wire"
		}
		key := runtimeContentKey(row, p.Canonical)
		seen[key]++
		p.Side.ExtraTables[table] = append(p.Side.ExtraTables[table], r4TableRow{Key: fmt.Sprintf("%s#%d", key, seen[key]), Columns: row})
	}
	for head, post := range last {
		p.Side.ExtraTables["runtime_final_checks"] = append(p.Side.ExtraTables["runtime_final_checks"], r4TableRow{Key: runtimeContentKey(head, p.Canonical), Columns: post})
	}
	return nil
}

// runtimeInstallationTokenPath is GitHub's mint of an installation access token.
var runtimeInstallationTokenPath = regexp.MustCompile(`^/app/installations/[0-9]+/access_tokens$`)

// runtimeReadTokenMint is whether a request mints an installation token whose permissions are all
// read. Such a token serves only reads, and githubapp.Client.token mints after a cache miss with no
// singleflight, so two first reads at once mint it twice in some runs and once in others.
func runtimeReadTokenMint(method, path string, body map[string]any) bool {
	permissions, _ := body["permissions"].(map[string]any)
	if method != http.MethodPost || !runtimeInstallationTokenPath.MatchString(path) || len(permissions) == 0 {
		return false
	}
	for _, access := range permissions {
		if access != "read" {
			return false
		}
	}
	return true
}

func (p *runtimeComparisonProjection) projectMergeability(query map[string]any, answer any) error {
	response, _ := answer.(map[string]any)
	data, _ := response["data"].(map[string]any)
	repository, _ := data["repository"].(map[string]any)
	variables, _ := query["variables"].(map[string]any)
	for variable, number := range variables {
		alias, named := strings.CutPrefix(variable, "n")
		if !named || variable == "name" {
			continue
		}
		pull, answered := repository["p"+alias].(map[string]any)
		if !answered {
			return fmt.Errorf("GitHub answered no pull request for the mergeability query's #%v", number)
		}
		p.addSet("runtime_mergeability_reads", map[string]any{"number": number, "head": pull["headRefOid"], "base": pull["baseRefName"]})
	}
	p.Recorded["mergeability_queries"]++
	return nil
}

// projectWindowPost is one merge-window post as the check run stands after it: the head and the
// conclusion of the create or of the last write that completed the run, and the output of this
// post's request. It answers nil for a patch of a check run that is no merge-window run.
func (p *runtimeComparisonProjection) projectWindowPost(request runtimeHTTP, path string, object map[string]any, answer any, created map[string]map[string]any) (map[string]any, error) {
	var run map[string]any
	if request.Method == http.MethodPost {
		response, _ := answer.(map[string]any)
		run = maps.Clone(object)
		created[fmt.Sprint(response["id"])] = run
	} else {
		run = created[path[strings.LastIndex(path, "/")+1:]]
		if run == nil {
			return nil, nil
		}
		if object["status"] == "completed" {
			run["status"], run["conclusion"] = "completed", object["conclusion"]
		}
		run["output"] = object["output"]
	}
	post := map[string]any{"head": run["head_sha"], "status": run["status"], "conclusion": run["conclusion"], "output": object["output"]}
	p.addSet("runtime_window_posts", post)
	p.Recorded["merge_window_posts"]++
	return post, nil
}

// bindWorkerCredentials writes a worker request's broker grant as its profile: the placeholder
// the worker fetches or pushes with, and the airlock proxy's URL, which carries the grant's
// password, at the host and with the certificate of the run's own broker.
func (p *runtimeComparisonProjection) bindWorkerCredentials(body map[string]any, profile, ca string) {
	if body == nil || profile == "" {
		return
	}
	for _, field := range []string{"token", "fetch_token"} {
		if _, held := body[field].(string); held {
			body[field] = "<broker-placeholder:" + profile + ">"
		}
	}
	proxy, _ := body["proxy"].(map[string]any)
	if proxy == nil {
		return
	}
	raw, _ := proxy["url"].(string)
	if parsed, err := url.Parse(raw); err == nil && parsed.User != nil && parsed.Host == p.proxyHost {
		proxy["url"] = fmt.Sprintf("<airlock proxy of the run's broker, user %s, password of the %s grant>", parsed.User.Username(), profile)
	}
	if proxy["ca"] == ca {
		proxy["ca"] = "<broker-ca>"
	}
}

// bindGeneratedRequestValues takes out of a recorded write what the rules record only, a check
// run's id in GitHub's answer, and writes each clock value the run made as its clock's role once
// it lies in the run's own window: a post's completion time, and a minted token's expiry an hour
// after.
func (p *runtimeComparisonProjection) bindGeneratedRequestValues(row map[string]any) {
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if _, run := value["head_sha"]; run && value["app"] != nil {
				delete(value, "id")
			}
			for key, child := range value {
				text, isText := child.(string)
				offset, clock := map[string]time.Duration{"completed_at": 0, "expires_at": time.Hour}[key]
				if !isText || !clock {
					walk(child)
					continue
				}
				at, err := time.Parse(time.RFC3339Nano, text)
				start, end := p.Side.Dump.WindowStart.Add(offset).Truncate(time.Second), p.Side.Dump.WindowEnd.Add(offset)
				if err == nil && !at.Before(start) && !at.After(end) {
					value[key] = "<run-clock:" + key + ">"
				}
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(row)
}

func runtimeComparisonConfig(left, right runtimeComparisonProjection, control bool) (identifierTreeCompareConfig, error) {
	cfg := identifierTreeCompareConfig{
		Control:         control,
		LoneCRColumns:   identifierTreeOwnerLoneCRColumns,
		RecordedTables:  []string{"merge_bot_groups", "merge_bot_judgements", "merge_window_events", "merge_window_post_attempts"},
		RecordedColumns: map[string][]string{"merge_window_passes": {"failures"}, "merge_window_verdicts": {"check_run_id"}},
		TokenColumns:    []string{"merge_window_passes.pending", "merge_window_passes.completed", "merge_window_decision_inputs.input"},
		Generated:       slices.Concat(identifierTreeOwnerGenerated, runtimeGenerated),
		References:      identifierTreeOwnerReferences,
		PairPermissions: runtimePairPermissions(left, right),
		TakeOut:         runtimeTakeOutRecordedEvents,
	}
	cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	for _, column := range []string{"event_at", "decided_at"} {
		cfg.TableTimestamps["runtime_decided_events."+column] = identifierTimestampBinding{SourceColumn: "merge_window_events." + column}
	}
	cfg.TableTimestamps["duty_passes.boundary"] = identifierTimestampBinding{
		SourceColumn: "duty.periodBoundary of the pass's due time (duty/exclusive.go:193)",
		Derived:      runtimePeriodBoundary(delivery.WindowReconcileInterval, left.Side.Dump, right.Side.Dump),
	}
	for _, table := range []string{"merge_bot_staging_claims", "merge_bot_outcome_claims"} {
		held, err := runtimeHeldClaims(table, left.Side.Dump, right.Side.Dump)
		if err != nil {
			return cfg, err
		}
		cfg.TableTimestamps[table+".claimed_at"] = held
	}
	byRole := map[string]string{}
	for value, role := range right.Canonical {
		byRole[role] = value
	}
	for _, value := range slices.Sorted(maps.Keys(left.Canonical)) {
		role := left.Canonical[value]
		if other, found := byRole[role]; found {
			cfg.Bindings = append(cfg.Bindings, identifierTreeBinding{Left: value, Right: other, Source: role})
		}
	}
	return cfg, nil
}

// runtimeGenerated are the values a runtime run mints beyond the owner tests' own
// (identifierTreeOwnerGenerated), each named with the code that mints it; that code is the same at
// B and at H.
var runtimeGenerated = []identifierTreeGenerated{
	{Column: "design_gate_publications.published_at", Kind: identifierTreeGeneratedTime, Source: "now() of the runtime harness's gate insert (merge_bot_runtime_harness_test.go, startMergeBotRuntime)"},
	{Column: "events.published_at", Kind: identifierTreeGeneratedTime, Source: "now() of the outbox's publish (outbox/publisher.go:1157)"},
	{Column: "graph_nodes.made_at", Kind: identifierTreeGeneratedTime, Source: "the issue's created_at, the issue node's made_at (graphstore/write.go:600)"},
	{Column: "graph_tuples.at", Kind: identifierTreeGeneratedTime, Source: "the issue node's made_at, its tuples' at (graphstore/write.go:785)"},
	{Column: "search_items.written_at", Kind: identifierTreeGeneratedTime, Source: "issues.created_at (store/search_items.go:150)"},
	{Column: "issues.last_event_at", Kind: identifierTreeGeneratedTime, Source: "the appended event's created_at (events/broker.go:281)"},
	{Column: "server_build_announcements.published_at", Kind: identifierTreeGeneratedTime, Source: "now() of the build announcement's publish (startup/started.go:494)"},
	{Column: "search_text_versions_fill.event_at", Kind: identifierTreeGeneratedTime, Source: "created_at of the last event a keyword batch wrote (textversions/fill.go:375)"},
	{Column: "search_text_versions_fill.reach", Kind: identifierTreeGeneratedTime, Source: "the reach a keyword batch computes (textversions/fill.go:375)"},
	{Column: "search_text_versions_fill.holder", Kind: identifierTreeGeneratedID, Source: "the process's keyword-fill holder token (textversions/fill.go:348,375)"},
	{Column: "search_coverage_filled.done_at", Kind: identifierTreeGeneratedTime, Source: "now() of the coverage fill's end (embedqueue/counts.go:231)"},
	{Column: "priority_members_fill.completed_at", Kind: identifierTreeGeneratedTime, Source: "now() of the fill's last batch (store/cursor_fill.go:227)"},
	{Column: "priority_members_fields_fill.completed_at", Kind: identifierTreeGeneratedTime, Source: "now() of the fill's last batch (store/cursor_fill.go:227)"},
	{Column: "priority_members_order_fill.completed_at", Kind: identifierTreeGeneratedTime, Source: "now() of the fill's last batch (store/cursor_fill.go:227)"},
	{Column: "issue_resolved_fill.completed_at", Kind: identifierTreeGeneratedTime, Source: "now() of the fill's last batch (store/cursor_fill.go:227)"},
	{Column: "merge_window_repositories.read_at", Kind: identifierTreeGeneratedTime, Source: "the reconcile's read of the repository (delivery/window_reconcile.go:700)"},
	{Column: "merge_window_queues.read_at", Kind: identifierTreeGeneratedTime, Source: "the queue read's start (delivery/window_queue.go:275)"},
	{Column: "merge_bot_queue_reads.read_at", Kind: identifierTreeGeneratedTime, Source: "the queue read's start (delivery/window_queue.go:306)"},
	{Column: "issue_facts_cursor.at", Kind: identifierTreeGeneratedTime, Source: "the time of the last Legion fact the cursor reached (legionfacts/feeds.go:988)"},
	{Column: "event_horizon.safe_at", Kind: identifierTreeGeneratedTime, Source: "created_at of the horizon's event (events/horizon.go:361)"},
	{Column: "merge_window_stack_lending.pass_at", Kind: identifierTreeGeneratedTime, Source: "the evaluator pass's moment (mergewindow/evaluator_state.go:213)"},
	{Column: "merge_bot_stagings.id", Kind: identifierTreeGeneratedID, Source: "uuid.NewV7 of a staging's start (mergebot/staging.go:251)"},
	{Column: "merge_bot_merges.posted_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of the success post's record (mergebot/mergebotstore/landing.go)"},
	{Column: "merge_bot_merges.confirmed_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a merge's confirmation (mergebot/mergebotstore/landing.go)"},
	{Column: "merge_window_verdicts.posted_at", Kind: identifierTreeGeneratedTime, Source: "the moment GitHub answered the verdict's post (mergewindow/evaluator.go)"},
	{Column: "merge_window_decision_inputs.decided_at", Kind: identifierTreeGeneratedTime, Source: "the evaluator pass's moment (mergewindow/evaluator.go)"},
}

// runtimePeriodBoundary binds a duty pass's period boundary: on each side a multiple of period, from
// the period its run's window starts in through the window's end, as duty.Exclusive records a
// pass's period (periodBoundary).
func runtimePeriodBoundary(period time.Duration, left, right storetest.DatabaseDump) func(string, any, any, func(any, any) error, *identifierComparisonResult) {
	return func(path string, l, r any, _ func(any, any) error, res *identifierComparisonResult) {
		for i, side := range []struct {
			value any
			dump  storetest.DatabaseDump
		}{{l, left}, {r, right}} {
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(side.value))
			if err != nil || !at.Equal(at.Truncate(period)) || at.Before(side.dump.WindowStart.Truncate(period)) || at.After(side.dump.WindowEnd) {
				res.differ(fmt.Sprintf("%s %s period boundary %v is no %s boundary of its run's window (%v)", path, [2]string{"left", "right"}[i], side.value, period, err),
					identifierGeneratedFact("timestamp", path, "no period boundary of the run's window", l, r))
				return
			}
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "period-boundary", Source: "duty/exclusive.go:193"})
	}
}

// runtimePairPermissions are the permissions of values a run derives from what it generated: an
// issue's search coverage inputs, which hold the issue's created_at in seconds and its embedding's
// xmin (search_coverage_issue_inputs, store/migrations/20261124011834_search_coverage_counts.up.sql:200).
func runtimePairPermissions(left, right runtimeComparisonProjection) func(table, leftKey string, l, r map[string]any) []r4TablePermission {
	return func(table, leftKey string, l, r map[string]any) []r4TablePermission {
		if table != "search_coverage_issues" {
			return nil
		}
		return []r4TablePermission{{RuleID: "runtime search coverage inputs", Location: r4TableLocation(table, leftKey, "inputs"),
			Check: func(lv, rv any) error {
				return runtimeCoverageInputs(fmt.Sprint(lv), fmt.Sprint(rv), left.Side.Dump, right.Side.Dump)
			}}}
	}
}

// bindCopies writes each value a row copies from another value of its own run as that source,
// once it equals the source, in a copy of the run's dump:
//   - a project.updated event's payload created_at, the created_at of the project the payload is
//     (the delivery rank cutover appends the project row, api/delivery_rank_cutover.go:142-146);
//   - a staging member's own and effective rank times, each the created_at of an issue of the run,
//     as the window's delivery rank reads it;
//   - a verdict's summary digest, the SHA-256 of the summary the run last posted on its head
//     (merge_window_verdicts.summary_sha256), which names that head abbreviated.
//
// A copy that equals no source stays as it is, and compares exactly.
func (p *runtimeComparisonProjection) bindCopies() error {
	issues, err := runtimeRows(p.Side.Dump, "issues")
	if err != nil {
		return err
	}
	created := map[int64]string{}
	for _, issue := range issues {
		if at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(issue["created_at"])); err == nil {
			created[at.UnixNano()] = fmt.Sprint(issue["key"])
		}
	}
	projects, err := runtimeRows(p.Side.Dump, "projects")
	if err != nil {
		return err
	}
	projectCreated := map[string]any{}
	for _, project := range projects {
		projectCreated[fmt.Sprint(project["key"])] = project["created_at"]
	}
	sameTime := func(a, b any) bool {
		x, xErr := time.Parse(time.RFC3339Nano, fmt.Sprint(a))
		y, yErr := time.Parse(time.RFC3339Nano, fmt.Sprint(b))
		return xErr == nil && yErr == nil && x.Equal(y)
	}
	if err := p.editRows("events", func(row map[string]any) {
		payload, _ := row["payload"].(map[string]any)
		if row["type"] != "project.updated" || payload == nil {
			return
		}
		key := fmt.Sprint(payload["key"])
		if source, found := projectCreated[key]; found && sameTime(payload["created_at"], source) {
			payload["created_at"] = "<created_at of project " + key + ">"
			p.Recorded["bound copy: events.payload.created_at"]++
		}
	}); err != nil {
		return err
	}
	if err := p.editRows("merge_bot_stagings", func(row map[string]any) {
		members, _ := row["members"].([]any)
		for _, member := range members {
			m, _ := member.(map[string]any)
			rank, _ := m["rank"].(map[string]any)
			ranked, _ := rank["ranked"].(map[string]any)
			for _, which := range []string{"Own", "Effective"} {
				r, _ := ranked[which].(map[string]any)
				if r == nil {
					continue
				}
				at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(r["CreatedAt"]))
				if issue, found := created[at.UnixNano()]; err == nil && found {
					r["CreatedAt"] = "<created_at of issue " + issue + ">"
					p.Recorded["bound copy: merge_bot_stagings.members rank CreatedAt"]++
				}
			}
		}
	}); err != nil {
		return err
	}
	return p.editRows("merge_window_verdicts", func(row map[string]any) {
		summary, posted := p.Summaries[fmt.Sprint(row["head_sha"])]
		if posted && fmt.Sprintf("%x", sha256.Sum256([]byte(summary))) == row["summary_sha256"] {
			row["summary_sha256"] = "<SHA-256 of the run's last merge-window summary on this head>"
			p.Recorded["bound copy: merge_window_verdicts.summary_sha256"]++
		}
	})
}

// editRows replaces table's rows in the projection's own copy of the dump with each row as edit
// leaves it.
func (p *runtimeComparisonProjection) editRows(table string, edit func(map[string]any)) error {
	dumped, found := p.Side.Dump.Tables[table]
	if !found {
		return nil
	}
	rows, err := runtimeRows(p.Side.Dump, table)
	if err != nil {
		return err
	}
	dumped.Rows = make([]json.RawMessage, len(rows))
	for i, row := range rows {
		edit(row)
		dumped.Rows[i] = json.RawMessage(runtimeValueJSON(row))
	}
	tables := maps.Clone(p.Side.Dump.Tables)
	tables[table] = dumped
	p.Side.Dump.Tables = tables
	return nil
}

// runtimeCoverageInputs checks two issues' search coverage inputs, "<created_at epoch>:<key>:<embedding
// xmin>:...": the epoch lies in its run's window, the xmin is a transaction id, and every other
// field is equal.
func runtimeCoverageInputs(l, r string, left, right storetest.DatabaseDump) error {
	lf, rf := strings.Split(l, ":"), strings.Split(r, ":")
	if len(lf) != len(rf) || len(lf) < 3 {
		return fmt.Errorf("inputs %q and %q hold different fields", l, r)
	}
	for i, fields := range [2][]string{lf, rf} {
		dump := [2]storetest.DatabaseDump{left, right}[i]
		seconds, err := strconv.ParseFloat(fields[0], 64)
		at := time.Unix(0, int64(seconds*1e9))
		if err != nil || at.Before(dump.WindowStart.Add(-time.Millisecond)) || at.After(dump.WindowEnd) {
			return fmt.Errorf("created_at %q is outside its run's window", fields[0])
		}
		if _, err := strconv.ParseUint(fields[2], 10, 64); err != nil {
			return fmt.Errorf("embedding xmin %q is no transaction id", fields[2])
		}
	}
	if !slices.Equal(lf[1:2], rf[1:2]) || !slices.Equal(lf[3:], rf[3:]) {
		return fmt.Errorf("inputs %q and %q differ beyond created_at and the embedding's xmin", l, r)
	}
	return nil
}

// runtimeHeldClaims binds table's one claim on each side to its own value once each lies a day
// ahead of its run's start, where the run's holds put it, so no step of the run took it after.
func runtimeHeldClaims(table string, left, right storetest.DatabaseDump) (identifierTimestampBinding, error) {
	var held [2]time.Time
	for i, dump := range []storetest.DatabaseDump{left, right} {
		rows, err := runtimeRows(dump, table)
		if err != nil {
			return identifierTimestampBinding{}, err
		}
		if len(rows) != 1 {
			return identifierTimestampBinding{}, fmt.Errorf("%s holds %d rows, want the run's one claim", table, len(rows))
		}
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(rows[0]["claimed_at"]))
		if err != nil || !at.After(dump.WindowStart.Add(23*time.Hour)) {
			return identifierTimestampBinding{}, fmt.Errorf("%s claim %v is not held a day past the run's start %s (%v)", table, rows[0]["claimed_at"], dump.WindowStart, err)
		}
		held[i] = at
	}
	return identifierTimestampBinding{SourceColumn: table + ".claimed_at held a day ahead", LeftExpected: held[0], RightExpected: held[1], Preexisting: true}, nil
}

// runtimeComparisonControls changes copies of H's two runs, never the runs themselves. Each change
// must add a difference, beyond the pair's own, in the table that names it; the extra pass, which
// repeats contents both trees hold and renumbers what the rules record only, must add none. The
// pair's own differences are the comparison's to report.
func runtimeComparisonControls(t *testing.T, runs [2][2]runtimeComparisonRun) {
	t.Helper()
	baseline := compareRuntimePairs(t, runs, true)
	added := func(pair int, result identifierComparisonResult) []string {
		return slices.DeleteFunc(slices.Clone(result.Differences), func(d string) bool { return slices.Contains(baseline[pair].Differences, d) })
	}
	for _, control := range []struct {
		name, table string
		change      func(*testing.T, *runtimeComparisonRun)
	}{
		{"extra-refusal-write", "runtime_github_wire", func(t *testing.T, run *runtimeComparisonRun) {
			run.GitHub = append(run.GitHub, runtimeFind(t, run.GitHub, func(r runtimeHTTP) bool {
				return r.Method == http.MethodPost && strings.Contains(r.Body, `"name":"merge-bot"`) && strings.Contains(r.Body, `"conclusion":"failure"`)
			}))
		}},
		{"extra-merge-attempt", "runtime_github_wire", func(t *testing.T, run *runtimeComparisonRun) {
			run.GitHub = append(run.GitHub, runtimeFind(t, run.GitHub, func(r runtimeHTTP) bool {
				return r.Method == http.MethodPut && runtimeMergePath.MatchString(strings.SplitN(r.URL, "?", 2)[0])
			}))
		}},
		{"different-last-group", "runtime_final_group", func(t *testing.T, run *runtimeComparisonRun) {
			runtimeChangeLastGroup(t, run)
		}},
		{"different-last-check-post", "runtime_final_checks", func(t *testing.T, run *runtimeComparisonRun) {
			for i := len(run.GitHub) - 1; i >= 0; i-- {
				if runtimeWindowWrite(run.GitHub[i]) {
					run.GitHub[i].Body = runtimeChangeOutput(t, run.GitHub[i].Body, func(body map[string]any) {
						body["output"].(map[string]any)["title"] = "control: a final title B never posts"
					})
					return
				}
			}
			t.Fatal("the run made no merge-window post")
		}},
		{"h-only-intermediate-post", "runtime_window_posts", func(t *testing.T, run *runtimeComparisonRun) {
			i := slices.IndexFunc(run.GitHub, func(r runtimeHTTP) bool { return r.Method == http.MethodPost && runtimeWindowWrite(r) })
			if i < 0 {
				t.Fatal("the run made no merge-window create")
			}
			post := run.GitHub[i]
			post.Body = runtimeChangeOutput(t, post.Body, func(body map[string]any) {
				body["conclusion"] = "neutral"
				body["output"].(map[string]any)["title"] = "control: a title no B post has"
			})
			run.GitHub = slices.Insert(run.GitHub, i, post)
		}},
		{"h-only-read-token-mint", "runtime_read_token_mints", func(t *testing.T, run *runtimeComparisonRun) {
			i := slices.IndexFunc(run.GitHub, func(r runtimeHTTP) bool {
				var body map[string]any
				return json.Unmarshal([]byte(r.Body), &body) == nil && runtimeReadTokenMint(r.Method, r.URL, body)
			})
			if i < 0 {
				t.Fatal("the run minted no read token")
			}
			mint := run.GitHub[i]
			var body map[string]any
			if err := json.Unmarshal([]byte(mint.Body), &body); err != nil {
				t.Fatal(err)
			}
			body["permissions"].(map[string]any)["issues"] = "read"
			mint.Body = runtimeValueJSON(body)
			run.GitHub = slices.Insert(run.GitHub, i, mint)
		}},
		{"head-not-matched-by-pull-role", "merge_bot_stagings", func(t *testing.T, run *runtimeComparisonRun) {
			runtimeReplaceEverywhere(t, run, run.Manifest.Commits["pull-1"], strings.Repeat("e", 40))
		}},
		{"h-only-group-record", "runtime_recorded_events", func(t *testing.T, run *runtimeComparisonRun) {
			runtimeAppendRecordedEvent(t, run, "merge_bot.group_recorded", nil, func(payload map[string]any) {
				payload["mode"] = "control: a mode no B group record has"
			})
		}},
		{"different-lending-change", "runtime_recorded_events", func(t *testing.T, run *runtimeComparisonRun) {
			runtimeAppendRecordedEvent(t, run, "merge_window.stack_lending_changed", nil, func(payload map[string]any) {
				payload["lending"] = []any{map[string]any{"lower": 1, "lender": 99, "stack": 99, "trunk": "control"}}
			})
		}},
	} {
		t.Run("control-"+control.name, func(t *testing.T) {
			changed := runtimeCloneRuns(t, runs)
			for pair := range 2 {
				control.change(t, &changed[1][pair])
			}
			for pair, result := range compareRuntimePairs(t, changed, true) {
				own := added(pair, result)
				if !slices.ContainsFunc(own, func(d string) bool { return strings.Contains(d, control.table) }) {
					t.Errorf("control %s, pair %d: equal=%t, want a difference in %s beyond the pair's own; differences it added:\n%s", control.name, pair+1, result.Equal, control.table, strings.Join(own, "\n"))
					continue
				}
				t.Logf("control %s, pair %d failed as it should:\n%s", control.name, pair+1, strings.Join(own, "\n"))
			}
		})
	}
	t.Run("control-extra-pass-compares-equal", func(t *testing.T) {
		changed := runtimeCloneRuns(t, runs)
		for pair := range 2 {
			runtimeAddRepeatedPass(t, &changed[1][pair])
		}
		for pair, result := range compareRuntimePairs(t, changed, true) {
			if own := added(pair, result); len(own) > 0 || baseline[pair].Equal && !result.Equal {
				t.Errorf("pair %d with one more pass on H differs beyond the pair's own differences:\n%s", pair+1, strings.Join(own, "\n"))
			}
		}
	})
	t.Run("control-extra-pass-storing-the-lending-first-compares-equal", func(t *testing.T) {
		changed := runtimeCloneRuns(t, runs)
		for pair := range 2 {
			runtimeAddPassStoringLendingFirst(t, &changed[1][pair])
			if err := runtimeLendingFirstNumbering(t, &runs[1][pair], &changed[1][pair]); err != nil {
				t.Fatalf("pair %d: %v", pair+1, err)
			}
		}
		wrong := runtimeCloneRuns(t, changed)
		stored, _, _ := runtimeLendingStore(t, &runs[1][0])
		groups := runtimeDumpRows(t, &wrong[1][0], "merge_bot_groups")
		for _, group := range groups {
			if runtimeNumber(t, group["judgement"], "merge_bot_groups.judgement") == stored+2 {
				group["judgement"] = stored + 1
			}
		}
		runtimeSetRows(&wrong[1][0], "merge_bot_groups", groups)
		if err := runtimeLendingFirstNumbering(t, &runs[1][0], &wrong[1][0]); err == nil || !strings.Contains(err.Error(), "merge_bot_groups.judgement holds") {
			t.Fatalf("a stored pass judged one higher, not two, must fail the numbering naming merge_bot_groups.judgement: %v", err)
		} else {
			t.Logf("must-fail control the stored pass judged one higher, not two: %v", err)
		}
		for pair, result := range compareRuntimePairs(t, changed, true) {
			if own := added(pair, result); len(own) > 0 || baseline[pair].Equal && !result.Equal {
				t.Errorf("pair %d whose extra pass on H stored the lending change first differs beyond the pair's own differences:\n%s", pair+1, strings.Join(own, "\n"))
			}
		}
	})
}

func runtimeFind(t *testing.T, requests []runtimeHTTP, match func(runtimeHTTP) bool) runtimeHTTP {
	t.Helper()
	i := slices.IndexFunc(requests, match)
	if i < 0 {
		t.Fatal("the run made no request the control changes")
	}
	return requests[i]
}

func runtimeWindowWrite(r runtimeHTTP) bool {
	path, _, _ := strings.Cut(r.URL, "?")
	return r.Method == http.MethodPost && path == runtimeRepoPath+"/check-runs" && strings.Contains(r.Body, `"name":"merge-window"`) ||
		r.Method == http.MethodPatch && strings.HasPrefix(path, runtimeRepoPath+"/check-runs/")
}

func runtimeChangeOutput(t *testing.T, text string, change func(map[string]any)) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(text), &body); err != nil || body["output"] == nil {
		t.Fatalf("a merge-window post without an output: %s (%v)", text, err)
	}
	change(body)
	return runtimeValueJSON(body)
}

func runtimeChangeLastGroup(t *testing.T, run *runtimeComparisonRun) {
	t.Helper()
	table := run.Dump.Tables["merge_bot_groups"]
	latest, at := -1, ""
	for i, raw := range table.Rows {
		var row map[string]any
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		if passAt := fmt.Sprint(row["pass_at"]); latest < 0 || passAt > at {
			latest, at = i, passAt
		}
	}
	var row map[string]any
	if latest < 0 || json.Unmarshal(table.Rows[latest], &row) != nil {
		t.Fatal("the run recorded no group")
	}
	row["waits"] = "control_wait_b_never_records"
	table.Rows[latest] = json.RawMessage(runtimeValueJSON(row))
	run.Dump.Tables["merge_bot_groups"] = table
}

func runtimeReplaceEverywhere(t *testing.T, run *runtimeComparisonRun, old, replacement string) {
	t.Helper()
	if old == "" {
		t.Fatal("the run names no head of pull request 1")
	}
	manifest := run.Manifest
	manifest.Commits = maps.Clone(manifest.Commits)
	text := strings.ReplaceAll(runtimeValueJSON(run), old, replacement)
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(run); err != nil {
		t.Fatal(err)
	}
	run.Manifest = manifest
}

// runtimeAddRepeatedPass gives H's run one more evaluator pass, after its last, that repeats what
// the run's last pass held: a group row of the same contents and its group record at the next
// judgement number, and the pass's posts (runtimeRepeatPassPosts).
func runtimeAddRepeatedPass(t *testing.T, run *runtimeComparisonRun) {
	t.Helper()
	groups := run.Dump.Tables["merge_bot_groups"]
	var group map[string]any
	if len(groups.Rows) == 0 || json.Unmarshal(groups.Rows[len(groups.Rows)-1], &group) != nil {
		t.Fatal("the run recorded no group")
	}
	judgement, _ := strconv.ParseInt(fmt.Sprint(group["judgement"]), 10, 64)
	group["id"], group["judgement"] = uuid.Must(uuid.NewV7()).String(), judgement+1
	groups.Rows = append(groups.Rows, json.RawMessage(runtimeValueJSON(group)))
	run.Dump.Tables["merge_bot_groups"] = groups
	runtimeAppendRecordedEvent(t, run, "merge_bot.group_recorded", nil, func(payload map[string]any) {
		payload["group"], payload["judgement"] = group["id"], judgement+1
	})
	runtimeRepeatPassPosts(t, run)
}

// runtimeRepeatPassPosts gives run the posts of one more pass that repeats its last: a
// post-attempt row, a merge-window create and a conflict ask, with every later post-attempt id and
// check-run id one higher.
func runtimeRepeatPassPosts(t *testing.T, run *runtimeComparisonRun) {
	t.Helper()
	attempts := run.Dump.Tables["merge_window_post_attempts"]
	if len(attempts.Rows) > 0 {
		var attempt map[string]any
		if err := json.Unmarshal(attempts.Rows[len(attempts.Rows)-1], &attempt); err != nil {
			t.Fatal(err)
		}
		id, _ := strconv.ParseInt(fmt.Sprint(attempt["id"]), 10, 64)
		attempt["id"] = id + 1
		attempts.Rows = append(attempts.Rows, json.RawMessage(runtimeValueJSON(attempt)))
		run.Dump.Tables["merge_window_post_attempts"] = attempts
	}
	i := slices.IndexFunc(run.GitHub, func(r runtimeHTTP) bool { return r.Method == http.MethodPost && runtimeWindowWrite(r) })
	if i < 0 {
		t.Fatal("the run made no merge-window create")
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(run.GitHub[i].Answer), &created); err != nil {
		t.Fatal(err)
	}
	extra := run.GitHub[i]
	for j := i; j < len(run.GitHub); j++ {
		runtimeShiftCheckRunID(t, &run.GitHub[j], created.ID)
	}
	run.GitHub = slices.Insert(run.GitHub, i, extra)
	if k := slices.IndexFunc(run.Worker, func(r runtimeHTTP) bool { return r.URL == "/v1/conflicts" }); k >= 0 {
		run.Worker = append(run.Worker, run.Worker[k])
	}
}

// runtimeDumpRows decodes table's rows of run's dump with their numbers kept as written.
func runtimeDumpRows(t *testing.T, run *runtimeComparisonRun, table string) []map[string]any {
	t.Helper()
	rows, err := runtimeRows(run.Dump, table)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// runtimeSetRows writes rows as table's rows of run's dump.
func runtimeSetRows(run *runtimeComparisonRun, table string, rows []map[string]any) {
	dumped := run.Dump.Tables[table]
	dumped.Rows = make([]json.RawMessage, len(rows))
	for i, row := range rows {
		dumped.Rows[i] = json.RawMessage(runtimeValueJSON(row))
	}
	run.Dump.Tables[table] = dumped
}

// runtimeNumber is value, a whole number a dump holds, or fails naming what.
func runtimeNumber(t *testing.T, value any, what string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
	if err != nil {
		t.Fatalf("%s %v is no whole number: %v", what, value, err)
	}
	return n
}

// runtimeAppendRecordedEvent appends to run's events a copy of its last event of kind whose
// payload from accepts (any, where from is nil), with mutate applied to the copy's payload
// (runtimeAppendEvent).
func runtimeAppendRecordedEvent(t *testing.T, run *runtimeComparisonRun, kind string, from func(map[string]any) bool, mutate func(map[string]any)) {
	t.Helper()
	var last map[string]any
	for _, row := range runtimeDumpRows(t, run, "events") {
		payload, _ := row["payload"].(map[string]any)
		if row["type"] == kind && payload != nil && (from == nil || from(payload)) {
			last = row
		}
	}
	if last == nil {
		t.Fatalf("the run appended no %s the control can copy", kind)
	}
	mutate(last["payload"].(map[string]any))
	runtimeAppendEvent(t, run, last)
}

// runtimeAppendEvent appends row to run's events at the next id and its owner's next seq, which
// the owner's projects.last_seq then holds, with no owed_seq, as a pass of the run appends one.
func runtimeAppendEvent(t *testing.T, run *runtimeComparisonRun, row map[string]any) {
	t.Helper()
	var maxID int64
	maxSeq := map[string]int64{}
	events := runtimeDumpRows(t, run, "events")
	for _, event := range events {
		owner := fmt.Sprint(event["project_key"])
		maxID = max(maxID, runtimeNumber(t, event["id"], "events.id"))
		maxSeq[owner] = max(maxSeq[owner], runtimeNumber(t, event["seq"], "events.seq"))
	}
	owner := fmt.Sprint(row["project_key"])
	row["id"], row["seq"], row["owed_seq"] = maxID+1, maxSeq[owner]+1, nil
	runtimeSetRows(run, "events", append(events, row))
	projects := runtimeDumpRows(t, run, "projects")
	for _, project := range projects {
		if fmt.Sprint(project["key"]) == owner {
			project["last_seq"] = maxSeq[owner] + 1
		}
	}
	runtimeSetRows(run, "projects", projects)
}

// runtimeLendingStore is run's last lending change (lending), its pass number, and stored, the
// judgement of the pass that stored it: a pass draws its judgement from merge_window_judgements as
// it starts (mergewindow/evaluator.go:765 at B d00d0711 and H) and a change's pass number from it
// as it completes (storeStackLending, evaluator_state.go:236), so stored is the greatest group
// judgement below the change's pass. A run with no lending change, or no group judged before it,
// fails by name.
func runtimeLendingStore(t *testing.T, run *runtimeComparisonRun) (stored, pass int64, lending map[string]any) {
	t.Helper()
	for _, row := range runtimeDumpRows(t, run, "events") {
		if row["type"] == "merge_window.stack_lending_changed" {
			lending = row
		}
	}
	if lending == nil {
		t.Fatal("the run stored no lending change, so no extra pass can store one first")
	}
	payload, _ := lending["payload"].(map[string]any)
	if payload == nil {
		t.Fatalf("the run's lending change %v holds no payload", lending["id"])
	}
	pass, stored = runtimeNumber(t, payload["pass"], "the lending change's pass"), -1
	for _, group := range runtimeDumpRows(t, run, "merge_bot_groups") {
		if judgement := runtimeNumber(t, group["judgement"], "merge_bot_groups.judgement"); judgement < pass && judgement > stored {
			stored = judgement
		}
	}
	if stored < 0 {
		t.Fatalf("no group of the run was judged before its lending change's pass %d", pass)
	}
	return stored, pass, lending
}

// runtimeLendingFirstShift is the number a run whose extra pass stores the lending change first
// holds for each number n the run without it held, where that run's pass judged stored stored the
// change at pass: the extra pass, inserted before the stored pass, takes stored and the change
// stored+1, so n from stored up to the change's pass is two higher, every n past it one higher,
// and every n before stored is as it was.
func runtimeLendingFirstShift(stored, pass int64) func(int64) int64 {
	return func(n int64) int64 {
		switch {
		case n >= stored && n < pass:
			return n + 2
		case n > pass:
			return n + 1
		}
		return n
	}
}

// runtimeAddPassStoringLendingFirst gives H's run one more evaluator pass, just before the pass
// that stored the run's last lending change (runtimeLendingStore), that repeats that pass's group
// and stores the change first: the extra pass's group row and group record take the stored pass's
// judgement and the change the number after it, the stored pass stores no change, every other
// judgement number, group record judgement, lending change pass and judgement marker moves by
// runtimeLendingFirstShift, and the pass posts as runtimeRepeatPassPosts has it.
func runtimeAddPassStoringLendingFirst(t *testing.T, run *runtimeComparisonRun) {
	t.Helper()
	stored, pass, lending := runtimeLendingStore(t, run)
	shift := runtimeLendingFirstShift(stored, pass)
	groups := runtimeDumpRows(t, run, "merge_bot_groups")
	var repeated map[string]any
	for _, group := range groups {
		judgement := runtimeNumber(t, group["judgement"], "merge_bot_groups.judgement")
		if judgement == stored && repeated == nil {
			repeated = maps.Clone(group)
		}
		group["judgement"] = shift(judgement)
	}
	repeated["id"], repeated["judgement"] = uuid.Must(uuid.NewV7()).String(), stored
	runtimeSetRows(run, "merge_bot_groups", append(groups, repeated))
	marks := runtimeDumpRows(t, run, "merge_bot_judgements")
	for _, mark := range marks {
		mark["judgement"] = shift(runtimeNumber(t, mark["judgement"], "merge_bot_judgements.judgement"))
	}
	runtimeSetRows(run, "merge_bot_judgements", marks)
	events := runtimeDumpRows(t, run, "events")
	kept := make([]map[string]any, 0, len(events))
	for _, row := range events {
		payload, _ := row["payload"].(map[string]any)
		switch row["type"] {
		case "merge_bot.group_recorded":
			payload["judgement"] = shift(runtimeNumber(t, payload["judgement"], "a group record's judgement"))
		case "merge_window.stack_lending_changed":
			if fmt.Sprint(row["id"]) == fmt.Sprint(lending["id"]) {
				continue
			}
			payload["pass"] = shift(runtimeNumber(t, payload["pass"], "a lending change's pass"))
		}
		kept = append(kept, row)
	}
	runtimeSetRows(run, "events", kept)
	runtimeAppendRecordedEvent(t, run, "merge_bot.group_recorded", func(payload map[string]any) bool {
		return fmt.Sprint(payload["judgement"]) == strconv.FormatInt(shift(stored), 10)
	}, func(payload map[string]any) {
		payload["group"], payload["judgement"] = repeated["id"], stored
	})
	lending["payload"].(map[string]any)["pass"] = stored + 1
	runtimeAppendEvent(t, run, lending)
	runtimeRepeatPassPosts(t, run)
}

// runtimeJudgementNumbers is each number merge_window_judgements issued that run holds, by where:
// each group's judgement, each judgement marker, each group record's judgement and each lending
// change's pass, each list in order.
func runtimeJudgementNumbers(t *testing.T, run *runtimeComparisonRun) map[string][]int64 {
	t.Helper()
	out := map[string][]int64{}
	for _, group := range runtimeDumpRows(t, run, "merge_bot_groups") {
		out["merge_bot_groups.judgement"] = append(out["merge_bot_groups.judgement"], runtimeNumber(t, group["judgement"], "merge_bot_groups.judgement"))
	}
	for _, mark := range runtimeDumpRows(t, run, "merge_bot_judgements") {
		out["merge_bot_judgements.judgement"] = append(out["merge_bot_judgements.judgement"], runtimeNumber(t, mark["judgement"], "merge_bot_judgements.judgement"))
	}
	for _, row := range runtimeDumpRows(t, run, "events") {
		payload, _ := row["payload"].(map[string]any)
		switch row["type"] {
		case "merge_bot.group_recorded":
			out["merge_bot.group_recorded judgement"] = append(out["merge_bot.group_recorded judgement"], runtimeNumber(t, payload["judgement"], "a group record's judgement"))
		case "merge_window.stack_lending_changed":
			out["merge_window.stack_lending_changed pass"] = append(out["merge_window.stack_lending_changed pass"], runtimeNumber(t, payload["pass"], "a lending change's pass"))
		}
	}
	for where := range out {
		slices.Sort(out[where])
	}
	return out
}

// runtimeLendingFirstNumbering is nil where changed holds the judgement numbers Verification's
// extra-pass pair gives a run whose extra pass stores the lending change first, against original,
// the run without it: original's stored pass judged stored stored the change at pass
// (runtimeLendingStore); changed holds each of original's numbers from stored up to pass two
// higher and each past pass one higher, one more group and group record judged stored, and the
// change at stored+1 in place of pass. It names each place whose numbers are otherwise.
func runtimeLendingFirstNumbering(t *testing.T, original, changed *runtimeComparisonRun) error {
	t.Helper()
	stored, pass, _ := runtimeLendingStore(t, original)
	want := map[string][]int64{}
	for where, numbers := range runtimeJudgementNumbers(t, original) {
		for _, n := range numbers {
			switch {
			case where == "merge_window.stack_lending_changed pass" && n == pass:
				n = stored + 1
			case n >= stored && n < pass:
				n += 2
			case n > pass:
				n++
			}
			want[where] = append(want[where], n)
		}
	}
	for _, where := range []string{"merge_bot_groups.judgement", "merge_bot.group_recorded judgement"} {
		want[where] = append(want[where], stored)
	}
	got := runtimeJudgementNumbers(t, changed)
	places := slices.Sorted(maps.Keys(want))
	for where := range got {
		if _, held := want[where]; !held {
			places = append(places, where)
		}
	}
	var wrong []string
	for _, where := range places {
		slices.Sort(want[where])
		if !slices.Equal(want[where], got[where]) {
			wrong = append(wrong, fmt.Sprintf("%s holds %v, want %v", where, got[where], want[where]))
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("the extra pass storing the lending change judged %d first (stored at pass %d) numbers otherwise than two higher up to the change and one higher past it: %s", stored, pass, strings.Join(wrong, "; "))
	}
	return nil
}

// runtimeShiftCheckRunID puts each check-run id from first on one higher in r's path and answer.
func runtimeShiftCheckRunID(t *testing.T, r *runtimeHTTP, first int64) {
	t.Helper()
	prefix := runtimeRepoPath + "/check-runs/"
	if rest, found := strings.CutPrefix(r.URL, prefix); found {
		if id, err := strconv.ParseInt(rest, 10, 64); err == nil && id >= first {
			r.URL = prefix + strconv.FormatInt(id+1, 10)
		}
	}
	var answer map[string]any
	decoder := json.NewDecoder(strings.NewReader(r.Answer))
	decoder.UseNumber()
	if decoder.Decode(&answer) != nil || answer["head_sha"] == nil {
		return
	}
	if id, err := strconv.ParseInt(fmt.Sprint(answer["id"]), 10, 64); err == nil && id >= first {
		answer["id"] = id + 1
		r.Answer = runtimeValueJSON(answer)
	}
}

func runtimeCloneRuns(t *testing.T, runs [2][2]runtimeComparisonRun) [2][2]runtimeComparisonRun {
	t.Helper()
	var copied [2][2]runtimeComparisonRun
	decoder := json.NewDecoder(strings.NewReader(runtimeValueJSON(runs)))
	decoder.UseNumber()
	if err := decoder.Decode(&copied); err != nil {
		t.Fatal(err)
	}
	return copied
}
