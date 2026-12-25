package intake_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	drainProject      = "LEGION"
	drainRepo         = "acme/widgets"
	drainRunning      = drainLegionIssues + 2
	drainRecords      = 2*drainRunning + 2*(1+drainDoneChildren)
	drainDoneChildren = 4
	drainLegionIssues = 2
	drainLegionSteps  = 5
	drainLegion       = drainLegionIssues * drainLegionSteps
	drainStride       = 5
	drainOthers       = drainLegion * drainStride
	drainKept         = drainOthers * 2 / drainStride
	lagMessage        = "intake: a durable consumer is behind its stream; every event it has not reached yet waits for it"
)

type drainRepositories struct{}

func (drainRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if resolved == drainRepo {
		return workflow.Resolution{Repo: drainRepo, DefaultBranch: "main", GitHubRepo: drainRepo}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

type transactions struct{ begun atomic.Int64 }

func (c *transactions) count(sql string) {
	sql = strings.ToLower(strings.TrimSpace(sql))
	if strings.HasPrefix(sql, "begin") && !strings.Contains(sql, "read only") {
		c.begun.Add(1)
	}
}

func (c *transactions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.count(data.SQL)
	return ctx
}

func (c *transactions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *transactions) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		c.count(query.SQL)
	}
	return ctx
}

func (*transactions) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*transactions) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type drainEvent struct {
	subject string
	data    []byte
	id      string
	legion  bool
	kept    bool
}

const drainSubjectPrefix = "notifications.github.acme.widgets"

func drainWebhookEnvelope(delivery, subject, summary string, payload map[string]string) drainEvent {
	return drainEvent{subject: subject, id: "github." + delivery, data: drainJSON(map[string]any{
		"event_id": delivery + "-event", "source": "github", "source_event_id": delivery, "topic": subject,
		"dedupe_key": "github." + delivery, "issued_at": int64(1_790_124_795_391), "payload_summary": summary,
		"payload": string(drainJSON(payload)), "trace_id": delivery + "-trace",
	})}
}

func drainJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}
