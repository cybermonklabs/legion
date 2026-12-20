package census

import (
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// method is the census info series' statement of how sessions are counted and what the count
// trusts: no program but the census writes a census key, yet every user that may write the
// known-session bucket can. A forged or deleted census key can lower the count or fake
// completeness, which no bound covers.
const method = "admitted_registration;only_the_census_writes_census_keys;census_keys_writable_by=listener_users,host_users,dispatch_user,rendered_edge_listener_user,held_operator"

// current is the report to export: one whose clock write landed within the last tick, so a
// stalled former owner stops exporting even though nothing refuses it.
func (p *Producer) current() (report, bool) {
	r := p.published.Load()
	if r == nil || !time.Now().Before(r.until) {
		return report{}, false
	}
	return *r, true
}

func (p *Producer) registerMetrics(met *metrics.Registry) {
	p.refused = met.NewCounter("envoy_absence_census_write_refused_total", "Census clock or state writes refused at the stream's byte bound in this process")
	p.refused.Declare()
	p.boundRefused = met.NewCounter("envoy_absence_census_records_refused_total", "Census state records this process refused before writing them, past the census's bound of kept records")
	p.boundRefused.Declare()
	// One call reads the report for every gauge of a scrape, so no scrape pairs one capture's
	// count with another's times, or an owner of 1 with no aggregate.
	met.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: "envoy_absence_census_owner", Help: "1 while this listener exports a settled census capture whose clock write landed within one tick"},
		{Name: "envoy_absence_census_absent_sessions", Help: "Decoded logical known sessions absent less than 72 observed hours; an upper bound"},
		{Name: "envoy_absence_census_known_sessions", Help: "Decoded logical known sessions at this capture"},
		{Name: "envoy_absence_census_capture_timestamp_seconds", Help: "Stored time of the clock write behind this capture"},
		{Name: "envoy_absence_census_window_start_timestamp_seconds", Help: "Stored time of the clock write that began the census window"},
		{Name: "envoy_absence_census_observed_seconds", Help: "Credited continuously observed census clock"},
		{Name: "envoy_absence_census_paused_seconds", Help: "Stored time in the census window that was not credited"},
		{Name: "envoy_absence_census_unexpected_machine", Help: "1 once a listener outside the census's configured machines registered a session in the window"},
		{Name: "envoy_absence_census_complete", Help: "1 after 72 observed hours with settled writes, continuing observation and only configured machines"},
		{Name: "envoy_absence_census_info", Help: "The census method, window and bound, exported by its owner"},
		{Name: "envoy_absence_census_registering_machine", Help: "1 for each configured machine that registered a session in the window, 0 for one that has not, exported by the owner"},
		{Name: "envoy_absence_census_window_start_cause", Help: "Why the current census window started (first, older_build_write or clock_replaced), exported by the owner"},
	}, func() [][]metrics.GaugeSample {
		r, owner := p.current()
		if !owner {
			return [][]metrics.GaugeSample{{{Value: 0}}}
		}
		one := func(value int64) []metrics.GaugeSample { return []metrics.GaugeSample{{Value: value}} }
		flag := func(set bool) []metrics.GaugeSample {
			if set {
				return one(1)
			}
			return one(0)
		}
		machines := make([]metrics.GaugeSample, 0, len(p.config.Machines))
		for at, machine := range p.config.Machines {
			var value int64
			if at < 8 && r.seen&(1<<at) != 0 {
				value = 1
			}
			machines = append(machines, metrics.GaugeSample{Labels: [][2]string{{"machine", machine}}, Value: value})
		}
		return [][]metrics.GaugeSample{
			one(1),
			one(int64(r.absent)),
			one(int64(r.known)),
			one(r.capture / int64(time.Second)),
			one(r.start / int64(time.Second)),
			one(int64(r.observed / uint64(time.Second))),
			one(int64(r.paused / uint64(time.Second))),
			flag(r.unexpected),
			flag(r.complete),
			{{Labels: [][2]string{{"method", method}, {"window", "72h"}, {"bound", "upper"}}, Value: 1}},
			machines,
			{{Labels: [][2]string{{"cause", r.cause.String()}}, Value: 1}},
		}
	})
}
