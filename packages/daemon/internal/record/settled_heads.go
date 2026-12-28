package record

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	settledOfPullRequest = "pull_request"
	settledOfHeadRun     = "head_run"
)

type storedFence struct {
	Settlement
	Head      *struct{}     `json:"head,omitempty"`
	CheckRuns []fenceRun    `json:"checkRuns"`
	Statuses  []fenceStatus `json:"statuses"`
	Report    *fenceReport  `json:"report,omitempty"`
}

type fenceRun struct {
	AttemptRun
	Head *string `json:"head,omitempty"`
}

type fenceStatus struct {
	CommitStatus
	Head *string `json:"head,omitempty"`
}

type fenceReport struct {
	CheckRunReport
	Head *string `json:"head,omitempty"`
}

func storedHead(own, row string) *string {
	if own == row {
		return nil
	}
	return &own
}

func readHead(stored *string, row string) string {
	if stored == nil {
		return row
	}
	return *stored
}

func eachOf[T, U any](items []T, f func(T) U) []U {
	if items == nil {
		return nil
	}
	out := make([]U, len(items))
	for i, item := range items {
		out[i] = f(item)
	}
	return out
}

func fenceOfEntry(entry Settlement) storedFence {
	var report *fenceReport
	if entry.Report != nil {
		report = &fenceReport{CheckRunReport: *entry.Report, Head: storedHead(entry.Report.Head, entry.Head)}
	}
	return storedFence{Settlement: entry, Report: report,
		CheckRuns: eachOf(entry.CheckRuns, func(run AttemptRun) fenceRun {
			return fenceRun{AttemptRun: run, Head: storedHead(run.Head, entry.Head)}
		}),
		Statuses: eachOf(entry.Statuses, func(status CommitStatus) fenceStatus {
			return fenceStatus{CommitStatus: status, Head: storedHead(status.Head, entry.Head)}
		})}
}

func entryOfFence(head string, fence []byte) (Settlement, error) {
	var stored storedFence
	if err := json.Unmarshal(fence, &stored); err != nil {
		return Settlement{}, fmt.Errorf("decode the fence of settled head %s: %w", head, err)
	}
	entry := stored.Settlement
	entry.Head = head
	if stored.Report != nil {
		entry.Report = stored.Report.CheckRunReport.Clone()
		entry.Report.Head = readHead(stored.Report.Head, head)
	}
	entry.CheckRuns = eachOf(stored.CheckRuns, func(run fenceRun) AttemptRun {
		run.AttemptRun.Head = readHead(run.Head, head)
		return run.AttemptRun
	})
	entry.Statuses = eachOf(stored.Statuses, func(status fenceStatus) CommitStatus {
		status.CommitStatus.Head = readHead(status.Head, head)
		return status.CommitStatus
	})
	return entry, nil
}

func loadSettledHeads(ctx context.Context, tx pgx.Tx, pr *PullRequest) error {
	rows, err := tx.Query(ctx, `select kind, head, fence from pull_request_settled_heads where repo = $1 and number = $2 order by kind, position`,
		pr.Repo, pr.Number)
	if err != nil {
		return fmt.Errorf("read the settled heads: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, head string
		var fence []byte
		if err := rows.Scan(&kind, &head, &fence); err != nil {
			return fmt.Errorf("read the settled heads: %w", err)
		}
		if err := keepSettledHead(pr, kind, head, fence); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the settled heads: %w", err)
	}
	return nil
}

func loadEachSettledHeads(ctx context.Context, tx pgx.Tx, issue string, prs []PullRequest) error {
	if len(prs) == 0 {
		return nil
	}
	type pullKey struct {
		repo   string
		number int
	}
	byKey := make(map[pullKey]*PullRequest, len(prs))
	for i := range prs {
		byKey[pullKey{repo: prs[i].Repo, number: prs[i].Number}] = &prs[i]
	}
	rows, err := tx.Query(ctx, `select h.repo, h.number, h.kind, h.head, h.fence from pull_request_settled_heads h
		join pull_requests pr on pr.repo = h.repo and pr.number = h.number
		where pr.issue = $1 order by h.repo, h.number, h.kind, h.position`, issue)
	if err != nil {
		return fmt.Errorf("read the settled heads: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var repo, kind, head string
		var number int
		var fence []byte
		if err := rows.Scan(&repo, &number, &kind, &head, &fence); err != nil {
			return fmt.Errorf("read the settled heads: %w", err)
		}
		pr := byKey[pullKey{repo: repo, number: number}]
		if pr == nil {
			continue
		}
		if err := keepSettledHead(pr, kind, head, fence); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the settled heads: %w", err)
	}
	return nil
}

func keepSettledHead(pr *PullRequest, kind, head string, fence []byte) error {
	var list *[]Settlement
	switch {
	case kind == settledOfPullRequest:
		list = &pr.SettledHeads
	case kind == settledOfHeadRun && pr.Run != nil:
		list = &pr.Run.Settled
	default:
		return nil
	}
	entry, err := entryOfFence(head, fence)
	if err != nil {
		return err
	}
	*list = append(*list, entry)
	return nil
}

type settledRow struct {
	Kind     string      `json:"kind"`
	Position int         `json:"position"`
	Head     string      `json:"head"`
	Fence    storedFence `json:"fence"`
}

func putSettledHeads(ctx context.Context, tx pgx.Tx, pr PullRequest) error {
	size := len(pr.SettledHeads)
	if pr.Run != nil {
		size += len(pr.Run.Settled)
	}
	held := make([]settledRow, 0, size)
	for i, entry := range pr.SettledHeads {
		held = append(held, settledRow{Kind: settledOfPullRequest, Position: i, Head: entry.Head, Fence: fenceOfEntry(entry)})
	}
	if pr.Run != nil {
		for i, entry := range pr.Run.Settled {
			held = append(held, settledRow{Kind: settledOfHeadRun, Position: i, Head: entry.Head, Fence: fenceOfEntry(entry)})
		}
	}
	encoded, err := json.Marshal(held)
	if err != nil {
		return fmt.Errorf("encode the settled heads: %w", err)
	}
	if _, err := tx.Exec(ctx, `with held as (
			select kind, position, head, fence
			from jsonb_to_recordset($3::jsonb) as entry(kind text, position smallint, head text, fence jsonb)),
		gone as (
			delete from pull_request_settled_heads stored where stored.repo = $1 and stored.number = $2
				and not exists (select 1 from held where held.kind = stored.kind and held.head = stored.head))
		insert into pull_request_settled_heads (repo, number, kind, position, head, fence)
		select $1, $2, kind, position, head, fence from held
		on conflict (repo, number, kind, head) do update set position = excluded.position, fence = excluded.fence
		where (pull_request_settled_heads.position, pull_request_settled_heads.fence)
			is distinct from (excluded.position, excluded.fence)`, pr.Repo, pr.Number, encoded); err != nil {
		return fmt.Errorf("write the settled heads: %w", err)
	}
	return nil
}
