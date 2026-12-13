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
	p.refused = met.NewCounter("envoy_absence_census_write_refused_total", "Census clock or state writes that did not settle; the clock pauses until a later write settles")
	p.refused.Declare()
	met.NewGaugeFunc("envoy_absence_census_owner", "1 while this listener's last census clock write landed within one tick", func() int64 {
		if _, owner := p.current(); owner {
			return 1
		}
		return 0
	})
	owned := func(name, help string, value func(report) int64) {
		met.NewOptionalGaugeFunc(name, help, func() (int64, bool) {
			r, owner := p.current()
			return value(r), owner
		})
	}
	owned("envoy_absence_census_absent_sessions", "Decoded logical known sessions absent less than 72 observed hours; an upper bound", func(r report) int64 { return int64(r.absent) })
	owned("envoy_absence_census_known_sessions", "Decoded logical known sessions at this capture", func(r report) int64 { return int64(r.known) })
	owned("envoy_absence_census_capture_timestamp_seconds", "Stored time of the clock write behind this capture", func(r report) int64 { return r.capture / int64(time.Second) })
	owned("envoy_absence_census_window_start_timestamp_seconds", "Stored time of the clock write that began the census window", func(r report) int64 { return r.start / int64(time.Second) })
	owned("envoy_absence_census_observed_seconds", "Credited continuously observed census clock", func(r report) int64 { return int64(r.observed / uint64(time.Second)) })
	owned("envoy_absence_census_paused_seconds", "Stored time in the census window that was not credited", func(r report) int64 { return int64(r.paused / uint64(time.Second)) })
	owned("envoy_absence_census_unexpected_machine", "1 once a listener outside the census's configured machines registered a session in the window", func(r report) int64 {
		if r.unexpected {
			return 1
		}
		return 0
	})
	met.NewOptionalGaugeFunc("envoy_absence_census_complete", "1 after 72 observed hours with settled writes, continuing observation and only configured machines; 0 while the census is disabled", func() (int64, bool) {
		r, owner := p.current()
		if r.complete {
			return 1, true
		}
		return 0, owner || !p.config.Enabled
	})
	met.NewGaugeSetFunc("envoy_absence_census_info", "The census method, window and bound, exported by its owner", func() []metrics.GaugeSample {
		if _, owner := p.current(); !owner {
			return nil
		}
		return []metrics.GaugeSample{{Labels: [][2]string{
			{"method", method}, {"window", "72h"}, {"bound", "upper"},
		}, Value: 1}}
	})
	met.NewGaugeSetFunc("envoy_absence_census_registering_machine", "1 for each configured machine that registered a session in the window, 0 for one that has not, exported by the owner", func() []metrics.GaugeSample {
		r, owner := p.current()
		if !owner {
			return nil
		}
		samples := make([]metrics.GaugeSample, 0, len(p.config.Machines))
		for at, machine := range p.config.Machines {
			var value int64
			if at < 8 && r.seen&(1<<at) != 0 {
				value = 1
			}
			samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"machine", machine}}, Value: value})
		}
		return samples
	})
	met.NewGaugeSetFunc("envoy_absence_census_window_start_cause", "Why the current census window started (first, older_build_write or clock_replaced), exported by the owner", func() []metrics.GaugeSample {
		r, owner := p.current()
		if !owner {
			return nil
		}
		return []metrics.GaugeSample{{Labels: [][2]string{{"cause", r.cause.String()}}, Value: 1}}
	})
}
