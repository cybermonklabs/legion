package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const outcomesTable = "base_merge_read_outcomes"

const (
	baseMergeRead    = "base_merge_read"
	baseRecheck      = "base_recheck"
	baseSettlement   = "base_settlement"
	forwardMergeRead = "forward_merge_read"
)

type pullKey struct {
	repo   string
	number int
}

type pullState struct {
	issue, state, base, head string
	fence, readAt            time.Time
}

type receiptKey struct {
	request int64
	pull    pullKey
}

type owedTarget struct {
	request int64
	pull    pullKey
	fence   string
}

type baseReads struct {
	stands   bool
	table    map[string]int64
	requests int64
	inline   map[string]int64
	receipts map[receiptKey]string
	answered issues

	inlineOnly, copied, conflicts int64
	conflicting                   issues

	owed   map[owedTarget]string
	stale  int64
	unread int64

	queued map[string]int64
	issues map[string]issues

	stillOnBase, leftBase, overtaken int64
}

func (b *baseReads) empty() bool { return !b.stands && total(b.queued) == 0 }

func total(counts map[string]int64) int64 {
	var sum int64
	for _, count := range counts {
		sum += count
	}
	return sum
}

type baseRow struct {
	id          int64
	kind, issue string
	payload     []byte
}

type basePayload struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Pulls  []struct {
		Repo    string     `json:"repo"`
		Number  int        `json:"number"`
		Fence   *time.Time `json:"fence"`
		Outcome *string    `json:"outcome"`
	} `json:"pulls"`
	Moved []struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
		Issue  string `json:"issue"`
	} `json:"moved"`
	Number     int    `json:"number"`
	BaseBranch string `json:"baseBranch"`
	Head       string `json:"head"`
}

func readBaseReads(ctx context.Context, conn *pgx.Conn) (*baseReads, error) {
	b := &baseReads{table: map[string]int64{}, inline: map[string]int64{}, receipts: map[receiptKey]string{}, conflicting: issues{}, owed: map[owedTarget]string{},
		queued: map[string]int64{}, issues: map[string]issues{}, answered: issues{}}
	if err := conn.QueryRow(ctx, "select to_regclass($1::text) is not null", outcomesTable).Scan(&b.stands); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, "select id, kind, issue, payload from outbox where kind = any($1::text[]) order by id",
		[]string{baseMergeRead, baseRecheck, baseSettlement, forwardMergeRead})
	if err != nil {
		return nil, err
	}
	queue, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (q baseRow, err error) {
		return q, row.Scan(&q.id, &q.kind, &q.issue, &q.payload)
	})
	if err != nil || len(queue) == 0 && !b.stands {
		return b, err
	}
	pulls, err := readPulls(ctx, conn)
	if err != nil {
		return nil, err
	}
	if b.stands {
		if err := b.readTable(ctx, conn, pulls); err != nil {
			return nil, err
		}
	}
	for _, row := range queue {
		var work basePayload
		if err := json.Unmarshal(row.payload, &work); err != nil {
			b.unread++
			b.queue(row.kind, row.issue)
			continue
		}
		switch row.kind {
		case baseMergeRead:
			b.readRequest(row, work, pulls)
		case baseRecheck:
			b.queue(row.kind)
			for _, moved := range work.Moved {
				pull, stands := pulls[pullOf(moved.Repo, moved.Number)]
				if stands && pull.state == "open" && pull.base == work.Branch {
					b.stillOnBase++
					b.issues[row.kind].add(moved.Issue)
				} else {
					b.leftBase++
				}
			}
		case forwardMergeRead:
			pull, stands := pulls[pullOf(work.Repo, work.Number)]
			if !stands || pull.state == "open" && pull.base == work.BaseBranch && pull.head == work.Head {
				b.queue(row.kind, row.issue)
			} else {
				b.overtaken++
			}
		default:
			b.queue(row.kind, row.issue)
		}
	}
	return b, nil
}

func pullOf(repo string, number int) pullKey { return pullKey{strings.ToLower(repo), number} }

func readPulls(ctx context.Context, conn *pgx.Conn) (map[pullKey]pullState, error) {
	rows, err := conn.Query(ctx, "select repo, number, issue, state, base, head_sha, merge_read_fence, state_read_at from pull_requests")
	if err != nil {
		return nil, err
	}
	pulls := map[pullKey]pullState{}
	var repo string
	var number int
	var pull pullState
	_, err = pgx.ForEachRow(rows, []any{&repo, &number, &pull.issue, &pull.state, &pull.base, &pull.head, &pull.fence, &pull.readAt}, func() error {
		pulls[pullOf(repo, number)] = pull
		return nil
	})
	return pulls, err
}

func (b *baseReads) queue(kind string, keys ...string) {
	b.queued[kind]++
	if b.issues[kind] == nil {
		b.issues[kind] = issues{}
	}
	for _, key := range keys {
		b.issues[kind].add(key)
	}
}

func (b *baseReads) readTable(ctx context.Context, conn *pgx.Conn, pulls map[pullKey]pullState) error {
	rows, err := conn.Query(ctx, "select outbox_id, repo, number, outcome from base_merge_read_outcomes order by 1, 2, 3")
	if err != nil {
		return err
	}
	requests := map[int64]bool{}
	var request int64
	var repo, outcome string
	var number int
	_, err = pgx.ForEachRow(rows, []any{&request, &repo, &number, &outcome}, func() error {
		requests[request] = true
		b.table[outcome]++
		b.receipts[receiptKey{request, pullOf(repo, number)}] = outcome
		b.answered.add(pulls[pullOf(repo, number)].issue)
		return nil
	})
	b.requests = int64(len(requests))
	return err
}

func (b *baseReads) readRequest(row baseRow, work basePayload, pulls map[pullKey]pullState) {
	b.queue(row.kind)
	for _, target := range work.Pulls {
		key := receiptKey{row.id, pullOf(target.Repo, target.Number)}
		pull, stands := pulls[key.pull]
		if pull.issue != "" {
			b.issues[row.kind].add(pull.issue)
		}
		if target.Outcome != nil && *target.Outcome != "" {
			b.inline[*target.Outcome]++
			switch other, twice := b.receipts[key]; {
			case !twice:
				b.receipts[key] = *target.Outcome
				b.inlineOnly++
			case other == *target.Outcome:
				b.copied++
			default:
				b.conflicts++
				b.conflicting.add(pull.issue)
			}
			continue
		}
		if _, answered := b.receipts[key]; answered {
			continue
		}
		if target.Fence == nil {
			b.unread++
			continue
		}
		if stands && pull.state == "open" && pull.base == work.Branch && pull.fence.Equal(*target.Fence) && !pull.readAt.After(*target.Fence) {
			b.owed[owedTarget{row.id, key.pull, target.Fence.UTC().Format(time.RFC3339Nano)}] = pull.issue
		} else {
			b.stale++
		}
	}
}

func (b *baseReads) text() word {
	return say("outcomes in the table: %s; outcomes inside queued rows: %s; targets owed an answer: %d current, %d not current; "+
		"queued rows: base_merge_read=%d base_recheck=%d base_settlement=%d forward_merge_read=%d", outcomeCounts(b.table), outcomeCounts(b.inline),
		len(b.owed), b.stale, b.queued[baseMergeRead], b.queued[baseRecheck], b.queued[baseSettlement], b.queued[forwardMergeRead])
}

func (b *baseReads) overtakenText() word {
	return say("%d queued forward_merge_read row(s) belong to a pull request that moved on or closed, so nothing waits for them", b.overtaken)
}

func outcomeCounts(counts map[string]int64) word {
	return say("answered=%d no_answer=%d superseded=%d", counts["answered"], counts["no_answer"], counts["superseded"])
}

func (b *baseReads) owedIssues() issues {
	named := issues{}
	for _, issue := range b.owed {
		named.add(issue)
	}
	return named
}

func (c *check) readUntouchedBaseReads(ctx context.Context, conn *pgx.Conn) error {
	var err error
	if c.baseReads, err = readBaseReads(ctx, conn); err != nil {
		return err
	}
	if c.baseReads.stands {
		c.report.find(nil, "the new daemon does not know the table %s, which holds %d row(s) of %d open request(s)",
			word(outcomesTable), total(c.baseReads.table), c.baseReads.requests)
	}
	return nil
}

func (c *check) judgeBaseReads(ctx context.Context) (word, error) {
	before := c.baseReads
	if before == nil {
		c.report.findUnmeasured(nil, "not read, because the step versions could not finish")
		return "not read", nil
	}
	if before.empty() {
		if before.overtaken > 0 {
			return before.overtakenText() + "; the store holds no other base read", nil
		}
		return "the store holds no base read", nil
	}
	if before.overtaken > 0 {
		c.report.note("%s", before.overtakenText())
	}
	c.report.note("before: %s", before.text())
	if c.copies.made[booted] {
		conn, err := c.copies.connect(ctx, booted)
		if err != nil {
			return "", err
		}
		defer hangUp(ctx, conn)
		after, err := readBaseReads(ctx, conn)
		if err != nil {
			return "", err
		}
		c.report.note("after:  %s", after.text())
		c.lostReceipts(before, after)
	} else {
		c.report.note("after:  not counted, because the store was not migrated")
	}
	if before.unread > 0 {
		c.report.findUnmeasured(nil, "%d queued base read(s) cannot be read", before.unread)
	}
	if len(before.owed) > 0 {
		c.report.find(before.owedIssues().sorted(), "%s: %d target(s) are still owed an answer, and the new daemon never asks for them again (%d more are not current)",
			c.projects[0], len(before.owed), before.stale)
	}
	if before.conflicts > 0 {
		c.report.find(before.conflicting.sorted(), "%d finished read(s) stand with one outcome in the table and with another in their request", before.conflicts)
	}
	if before.copied > 0 {
		c.report.note("%d outcome(s) inside a queued row are copies of a row of the table, and count once", before.copied)
	}
	if total(before.queued) == 0 {
		c.report.note("no base work is queued that something waits for, which does not prove that each issue was settled after the last push to its base")
	}
	for _, held := range []struct {
		name   string
		count  int64
		issues issues
		more   word
	}{
		{outcomesTable, total(before.table), before.answered, ""},
		{"base_merge_read.outcome", before.inlineOnly, nil, ""},
		{baseMergeRead, before.queued[baseMergeRead], before.issues[baseMergeRead], ""},
		{baseRecheck, before.queued[baseRecheck], before.issues[baseRecheck],
			say(" that name %d pull request(s) still on that base and %d no longer on it", before.stillOnBase, before.leftBase)},
		{baseSettlement, before.queued[baseSettlement], before.issues[baseSettlement],
			say(" beside %d open forward_merge_read of any issue", before.queued[forwardMergeRead])},
		{forwardMergeRead, before.queued[forwardMergeRead], before.issues[forwardMergeRead], ""},
	} {
		if held.count == 0 {
			continue
		}
		stored := say("%s: %d stored%s%s", word(held.name), held.count, held.more, bracketed(held.issues))
		at := slices.IndexFunc(c.manifest.Unread, func(rule unreadRule) bool { return string(rule.Name) == held.name })
		if at < 0 {
			c.report.findNamed(held.issues.sorted(), stored+", and no reviewed entry says what becomes of them")
			continue
		}
		rule := c.manifest.Unread[at]
		if rule.Verdict == verdictHold {
			c.report.findNamed(held.issues.sorted(), say("%s, %s: %s %s%s", stored, rule.Verdict, rule.Reason, neededBeforeTheMove, rule.Evidence))
		} else {
			c.report.note("%s, %s: %s", stored, rule.Verdict, rule.Reason)
		}
	}
	return say("%d target(s) owed an answer", len(before.owed)), nil
}

func (c *check) lostReceipts(before, after *baseReads) {
	lost := 0
	for key, outcome := range before.receipts {
		if after.receipts[key] != outcome {
			lost++
		}
	}
	if lost > 0 {
		c.report.find(before.answered.sorted(), "%d receipt(s) of finished base reads do not stand as they stood, so their reads would be repeated", lost)
	}
	gone := 0
	for target := range before.owed {
		if _, stands := after.owed[target]; !stands {
			gone++
		}
	}
	if gone > 0 {
		c.report.find(before.owedIssues().sorted(), "%d owed target(s) do not stand as they stood before the migration", gone)
	}
}
