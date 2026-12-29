package natscallout

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
)

// Read names a read of a database that a sign-in or a token needs.
type Read string

// ReadToken is the record of a session's token, which stands in the broker's own database. The
// others stand in the login's.
const (
	ReadToken       Read = "token"
	ReadStopRecord  Read = "stop_record"
	ReadPath        Read = "path"
	ReadProjectList Read = "project_list"
	ReadLabelKey    Read = "label_key"
	ReadEnd         Read = "end"
)

// ReadResult is how a read ended.
type ReadResult string

// NoAnswer is also a database that answers with an error or too late. BadRow is a row that came and
// that this release does not take: one that does not read, that does not verify, or that holds a word
// it does not know.
const (
	ReadOK      ReadResult = "ok"
	NoAnswer    ReadResult = "no_answer"
	NoRow       ReadResult = "no_row"
	BadRow      ReadResult = "bad_row"
	ReadChanged ReadResult = "changed"
)

var readResults = []struct {
	read    Read
	results []ReadResult
}{
	{ReadToken, []ReadResult{ReadOK, NoAnswer, BadRow}},
	{ReadStopRecord, []ReadResult{ReadOK, NoAnswer, NoRow, BadRow}},
	{ReadPath, []ReadResult{ReadOK, NoAnswer, BadRow}},
	{ReadProjectList, []ReadResult{ReadOK, NoAnswer, ReadChanged}},
	{ReadLabelKey, []ReadResult{ReadOK, NoAnswer, NoRow, BadRow}},
	{ReadEnd, []ReadResult{ReadOK, NoAnswer}},
}

type Metrics struct {
	decisions   *metrics.Counter
	seconds     *metrics.Histogram
	drops       *metrics.Counter
	holdUnknown *metrics.Gauge
	level       *metrics.Gauge
	refused     *metrics.Gauge
	reads       *metrics.Counter
}

func NewMetrics(registry *metrics.Registry) *Metrics {
	m := &Metrics{
		decisions: registry.NewCounter("broker_nats_callout_decisions_total",
			"NATS connections the auth service decided, by credential kind (session, service, clickhouse, none), outcome (admitted, refused) and the refusal's reason."),
		seconds: registry.NewHistogram("broker_nats_callout_seconds",
			"How long the auth service took to answer one NATS connection from the request's arrival, in seconds. Its buckets "+
				"straddle the decision's 1.5 s budget and the two seconds a client's connect allows.",
			[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 1.5, 2}),
		drops: registry.NewCounter("broker_nats_callout_dropped_total",
			"Authorization requests the auth service dropped unanswered, whose clients the hub refuses at its own timeout, by reason: "+
				"past_bounds (the replica already held all it bounds), hub_gave_up (the hub had stopped waiting, by its own clock), "+
				"unopened (not sealed to the service's curve key), not_a_request (no authorization request JWT), pending_limit "+
				"(dropped by the NATS client on arrival, past the subscription's pending limits, but for the time in which the "+
				"service leaves a queue) and too_large (over the limit on one request)."),
		holdUnknown: registry.NewGauge("broker_nats_callout_hold_unknown",
			"1 while the auth service's last reading of the NATS writer hold's row was unknown (no row, a row that does not verify, "+
				"a gen below the one already read, a phase outside the three, or a failed read), when every client but the operator "+
				"and the connection-cut login is refused hold_unknown; 0 otherwise, and 0 on a broker that does not read the hold (BROKER_NATS_HOLD_READ false)."),
		level: registry.NewGauge("broker_nats_callout_login_level",
			"The login level at which the auth service answers its hub, or -1 while it answers at none: before the hub's first "+
				"answer, while no connection stands, and while the hub refuses it."),
		refused: registry.NewGauge("broker_nats_callout_login_refused",
			"1 from the hub's refusal of each login level the auth service offers, or of its key, until the hub accepts one; 0 otherwise."),
		reads: registry.NewCounter("broker_nats_callout_reads_total",
			"Database reads of a sign-in at the hub or of a token's mail path, by read (token, stop_record, path, project_list, label_key, end) and "+
				"result: ok (the database answered, whatever follows for the sign-in), no_answer (it could not be reached, was not in "+
				"time or answered with an error), no_row (the row that has to be there is missing), bad_row (the row came, and it "+
				"does not read or does not pass its check), and changed (the applied access list changed before authority could be stored). "+
				"token stands in the broker's own database, the others in the login's."),
	}
	m.login(LoginState{Level: noLevel})
	for _, of := range readResults {
		for _, result := range of.results {
			m.reads.Declare(readLabels(of.read, result)...)
		}
	}
	return m
}

func readLabels(read Read, result ReadResult) [][2]string {
	return [][2]string{{"read", string(read)}, {"result", string(result)}}
}

// CountRead counts one read that ended with result.
func (m *Metrics) CountRead(read Read, result ReadResult) {
	if m == nil {
		return
	}
	m.reads.Inc(readLabels(read, result)...)
}

// Reading is called before a read under ctx. What it returns is called once the read has ended, with
// the result of an answer or with the read's error, which counts as BadRow where a row came and did
// not scan, and else as NoAnswer. A read is not counted
// where ctx had ended before it began, or where it failed since the caller left: neither says
// anything about the database.
func (m *Metrics) Reading(ctx context.Context, read Read) (ended func(answered ReadResult, err error)) {
	late := ctx.Err() != nil
	return func(answered ReadResult, err error) {
		switch {
		case late, err != nil && errors.Is(ctx.Err(), context.Canceled):
		case errors.As(err, new(pgx.ScanArgError)):
			m.CountRead(read, BadRow)
		case err != nil:
			m.CountRead(read, NoAnswer)
		default:
			m.CountRead(read, answered)
		}
	}
}

func (m *Metrics) login(state LoginState) {
	if m == nil {
		return
	}
	refused := int64(0)
	if state.Refused {
		refused = 1
	}
	m.level.Set(int64(state.Level))
	m.refused.Set(refused)
}

func (m *Metrics) dropped(reason string, n int64) {
	if m == nil {
		return
	}
	m.drops.Add(n, [2]string{"reason", reason})
}

func (m *Metrics) holdReading(unknown bool) {
	if m == nil {
		return
	}
	value := int64(0)
	if unknown {
		value = 1
	}
	m.holdUnknown.Set(value)
}

func (m *Metrics) record(kind string, refused *Refusal, took time.Duration) {
	if m == nil {
		return
	}
	outcome, reason := "admitted", ""
	if refused != nil {
		outcome, reason = "refused", refused.Label
	}
	m.decisions.Inc([2]string{"kind", kind}, [2]string{"outcome", outcome}, [2]string{"reason", reason})
	m.seconds.Observe(took.Seconds())
}
