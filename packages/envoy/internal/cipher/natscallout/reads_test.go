//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func readCounts(t *testing.T, registry *metrics.Registry) map[string]string {
	t.Helper()
	counts := map[string]string{}
	for line := range strings.Lines(scrape(t, registry)) {
		if sample, ok := strings.CutPrefix(line, `broker_nats_callout_reads_total{read="`); ok {
			read, rest, _ := strings.Cut(sample, `",result="`)
			result, count, _ := strings.Cut(strings.TrimSpace(rest), `"} `)
			counts[read+" "+result] = count
		}
	}
	return counts
}

func countedReads(t *testing.T, registry *metrics.Registry) map[string]string {
	t.Helper()
	counts := readCounts(t, registry)
	for pair, count := range counts {
		if count == "0" {
			delete(counts, pair)
		}
	}
	return counts
}

func TestEachReadStandsAtZeroForEachWayItCanEnd(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	NewMetrics(registry)
	require.Equal(t, map[string]string{
		"token ok": "0", "token no_answer": "0", "token bad_row": "0",
		"stop_record ok": "0", "stop_record no_answer": "0", "stop_record no_row": "0", "stop_record bad_row": "0",
		"path ok": "0", "path no_answer": "0", "path bad_row": "0",
		"project_list ok": "0", "project_list no_answer": "0",
		"label_key ok": "0", "label_key no_answer": "0", "label_key no_row": "0", "label_key bad_row": "0",
		"end ok": "0", "end no_answer": "0",
	}, readCounts(t, registry))
}

func TestAReadCountsOnlyWhereItSaysSomethingOfTheDatabase(t *testing.T) {
	t.Parallel()
	failed := errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	alive := func(t *testing.T) (context.Context, context.CancelFunc) { return context.WithCancel(t.Context()) }
	outOfTime := func(t *testing.T) (context.Context, context.CancelFunc) {
		return context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	}
	runsOut := &stoppedContext{err: context.DeadlineExceeded}
	for _, row := range []struct {
		name   string
		under  func(t *testing.T) (context.Context, context.CancelFunc)
		during func(leave context.CancelFunc)
		result ReadResult
		err    error
		want   map[string]string
	}{
		{"an_answer", alive, nil, ReadOK, nil, map[string]string{"path ok": "1"}},
		{"an_answer_that_is_not_taken", alive, nil, BadRow, nil, map[string]string{"path bad_row": "1"}},
		{"an_answer_as_the_caller_leaves", alive, func(leave context.CancelFunc) { leave() }, ReadOK, nil, map[string]string{"path ok": "1"}},
		{"an_error", alive, nil, ReadOK, failed, map[string]string{"path no_answer": "1"}},
		{"a_row_that_does_not_scan", alive, nil, ReadOK, fmt.Errorf("read the row: %w", pgx.ScanArgError{Err: failed}), map[string]string{"path bad_row": "1"}},
		{"a_limit_of_the_reads_own", alive, nil, ReadOK, context.DeadlineExceeded, map[string]string{"path no_answer": "1"}},
		{"the_time_used_up_in_it", func(t *testing.T) (context.Context, context.CancelFunc) {
			runsOut.Context = t.Context()
			return runsOut, func() { runsOut.stopped = true }
		}, func(stop context.CancelFunc) { stop() }, ReadOK, context.DeadlineExceeded, map[string]string{"path no_answer": "1"}},
		{"a_caller_that_leaves", alive, func(leave context.CancelFunc) { leave() }, ReadOK, context.Canceled, map[string]string{}},
		{"no_time_left_for_it", outOfTime, nil, ReadOK, context.DeadlineExceeded, map[string]string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := metrics.New()
			ctx, stop := row.under(t)
			defer stop()
			ended := NewMetrics(registry).Reading(ctx, ReadPath)
			if row.during != nil {
				row.during(stop)
			}
			ended(row.result, row.err)
			require.Equal(t, row.want, countedReads(t, registry))
		})
	}
}

type stoppedContext struct {
	context.Context
	stopped bool
	err     error
}

func (c *stoppedContext) Err() error {
	if c.stopped {
		return c.err
	}
	return nil
}

func TestASignInThatTheUnreadKeyRefusesCountsWhy(t *testing.T) {
	t.Parallel()
	now := time.Now()
	platform := platformToken{issued: now, expiry: now.Add(time.Hour)}
	service, operator := platform, platform
	service.account, operator.account = listenerAccount, operatorAccount
	s := newSession(t, "ses_a", 15*time.Minute)
	for _, unread := range []ReadResult{NoAnswer, NoRow, BadRow} {
		t.Run(string(unread), func(t *testing.T) {
			registry := metrics.New()
			deps := Deps{
				Introspect:   introspector(s),
				ServiceToken: serviceTokens(map[string]platformToken{"service": service, "operator": operator}),
				Label:        func() (func(kind, id string) string, ReadResult) { return nil, unread },
				Metrics:      NewMetrics(registry),
			}
			services := append([]config.NATSService{operatorEntry}, holdServices...)
			decision, err := Decide(t.Context(), deps, services, serviceRequest("operator"))
			require.NoError(t, err, "the operator")
			require.Empty(t, decision.Labels)
			require.Empty(t, countedReads(t, registry), "the operator's sign-in, which nothing refuses")
			for i, request := range []Request{serviceRequest("service"), s.request(t, "nonce")} {
				_, err := Decide(t.Context(), deps, services, request)
				var refused *Refusal
				require.ErrorAs(t, err, &refused)
				require.Equal(t, labelLoginDatabase, refused.Label)
				require.Equal(t, map[string]string{"label_key " + string(unread): []string{"1", "2"}[i]}, countedReads(t, registry))
			}
		})
	}
}
