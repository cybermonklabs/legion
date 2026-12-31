package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"google.golang.org/api/monitoring/v3"
)

const (
	minNativeAge    = 3 * time.Minute
	maxNativeAge    = 8 * time.Minute
	maxNativeWindow = 30 * time.Minute
	storeBoundary   = 10 * time.Second
)

type nativeSample struct {
	gauge        map[time.Time]int64
	published    map[time.Time]int64
	acknowledged map[time.Time]int64
}

type nativeRead struct {
	samples [laneCount]nativeSample
	failed  bool
}

func (c *checkpoint) reconcile(l lane, now time.Time, samples nativeSample) {
	s := &c.Lanes[l]
	from := time.Unix(0, s.NativeAt).UTC()
	limit := minTime(now.Add(-minNativeAge).Truncate(time.Minute), from.Add(maxNativeWindow))
	count := s.NativeCount
	s.NativeOK = s.VerifiedAt == s.NativeAt && samples.gauge != nil
	if same, present := samples.gauge[from]; !present || same != count {
		s.NativeOK = false
	}
	explicit := true
	for at := from.Add(time.Minute); !at.After(limit); at = at.Add(time.Minute) {
		t := at.UnixNano()
		published, hasPublish := samples.published[at]
		acked, hasAck := samples.acknowledged[at]
		if !hasPublish || !hasAck {
			explicit = false
			begin := at.Add(-time.Minute).UnixNano()
			if begin < now.Add(-historyWindow).UnixNano() || s.BlindThrough > s.NativeAt {
				break
			}
			starts, confirms := s.activity(begin, t, at.Add(-storeBoundary).UnixNano())
			if (!hasPublish && starts > 0) || (!hasAck && confirms > 0) {
				s.NativeOK = false
				break
			}
		}
		if published < 0 || acked < 0 || published > math.MaxInt64-count || acked > count+published {
			s.NativeOK = false
			break
		}
		count += published - acked
		gauge, present := samples.gauge[at]
		if !present {
			continue
		}
		s.NativeOK = false
		crossing, _ := s.activity(at.Add(-storeBoundary).UnixNano(), t, t)
		if count != gauge || (crossing > 0 && !explicit) {
			continue
		}
		local, since := s.replay(t, l.threshold())
		fresh := !at.Before(now.Add(-maxNativeAge))
		if !explicit && (!hasPublish && !hasAck && count != local) {
			continue
		}
		s.NativeAt, s.NativeCount = t, count
		if fresh && t >= s.BaseAt && crossing == 0 {
			s.BaseAt, s.BaseCount = t, count
			if s.BlindThrough > 0 {
				since = 0
			}
			s.BaseAboveSince = above(since, t, count, l.threshold())
			s.VerifiedAt, s.NativeOK = t, true
			if explicit && s.BlindThrough < t {
				s.BlindThrough = 0
			}
		}
		explicit = true
	}
}

func (s *laneState) activity(begin, end, startLimit int64) (starts, confirms int64) {
	first, _ := slices.BinarySearchFunc(s.Journal, begin+1, func(entry journalEntry, at int64) int {
		return cmp.Compare(entry.At, at)
	})
	for i := first; i < len(s.Journal) && s.Journal[i].At <= end; {
		at := s.Journal[i].At
		netStarts := int64(0)
		for i < len(s.Journal) && s.Journal[i].At == at {
			op := s.Journal[i].Op
			switch {
			case op == acknowledged:
				confirms++
			case at <= startLimit:
				netStarts += op.delta()
			}
			i++
		}
		starts += max(netStarts, 0)
	}
	return starts, confirms
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type nativeIDs struct {
	topic, subscription string
}

type monitorReader struct {
	service *monitoring.Service
	project string
	ids     [laneCount]nativeIDs
}

const (
	backlogMetric = "pubsub.googleapis.com/subscription/num_undelivered_messages"
	publishMetric = "pubsub.googleapis.com/topic/message_sizes"
	ackMetric     = "pubsub.googleapis.com/subscription/ack_message_count"
)

func (m monitorReader) read(ctx context.Context, now time.Time, from [laneCount]time.Time) nativeRead {
	type metricResult struct {
		lane   lane
		metric string
		points map[time.Time]int64
		err    error
	}
	var wg sync.WaitGroup
	results := make(chan metricResult, int(laneCount)*3)
	for l := range laneCount {
		ids := m.ids[l]
		start := from[l].Add(-time.Minute)
		end := minTime(now.Add(-minNativeAge).Truncate(time.Minute), from[l].Add(maxNativeWindow))
		if !end.After(start) {
			continue
		}
		for _, source := range []struct{ metric, kind, id string }{
			{backlogMetric, "subscription", ids.subscription},
			{publishMetric, "topic", ids.topic},
			{ackMetric, "subscription", ids.subscription},
		} {
			wg.Go(func() {
				points, err := m.series(ctx, source.metric, source.kind, source.id, start, end)
				results <- metricResult{l, source.metric, points, err}
			})
		}
	}
	wg.Wait()
	close(results)
	var out nativeRead
	var failed [laneCount]bool
	for result := range results {
		if result.err != nil {
			failed[result.lane] = true
			out.failed = true
			continue
		}
		s := &out.samples[result.lane]
		switch result.metric {
		case backlogMetric:
			s.gauge = result.points
		case publishMetric:
			s.published = result.points
		case ackMetric:
			s.acknowledged = result.points
		}
	}
	for l := range laneCount {
		if failed[l] {
			out.samples[l] = nativeSample{}
		}
	}
	return out
}

func (m monitorReader) series(ctx context.Context, metric, kind, id string, start, end time.Time) (map[time.Time]int64, error) {
	resource, label := "pubsub_"+kind, kind+"_id"
	filter := fmt.Sprintf("metric.type = %q AND resource.type = %q AND resource.labels.project_id = %q AND resource.labels.%s = %q", metric, resource, m.project, label, id)
	points := make(map[time.Time]int64)
	pages := 0
	call := m.service.Projects.TimeSeries.List("projects/" + m.project).Filter(filter).View("FULL").
		IntervalStartTime(start.Format(time.RFC3339Nano)).IntervalEndTime(end.Format(time.RFC3339Nano))
	err := call.Pages(ctx, func(page *monitoring.ListTimeSeriesResponse) error {
		pages++
		if pages > 64 || len(page.ExecutionErrors) != 0 {
			return errors.New("incomplete native time series response")
		}
		for _, series := range page.TimeSeries {
			if series == nil || series.Metric == nil || series.Resource == nil ||
				series.Metric.Type != metric || series.Resource.Type != resource ||
				series.Resource.Labels["project_id"] != m.project || series.Resource.Labels[label] != id ||
				(metric == ackMetric && series.Metric.Labels["delivery_type"] != "pull") {
				return errors.New("unexpected native time series identity")
			}
			for _, point := range series.Points {
				at, count, err := exactPoint(metric, point, start, end)
				if err != nil {
					return err
				}
				if _, repeated := points[at]; repeated {
					return errors.New("ambiguous native sample at one timestamp")
				}
				points[at] = count
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return points, nil
}

func exactPoint(metric string, point *monitoring.Point, start, end time.Time) (time.Time, int64, error) {
	bad := errors.New("invalid native sample")
	if point == nil || point.Interval == nil || point.Value == nil {
		return time.Time{}, 0, bad
	}
	at, err := time.Parse(time.RFC3339Nano, point.Interval.EndTime)
	if err != nil || !at.Equal(at.Truncate(time.Minute)) || !at.After(start) || at.After(end) {
		return time.Time{}, 0, bad
	}
	if metric != backlogMetric {
		begin, err := time.Parse(time.RFC3339Nano, point.Interval.StartTime)
		if err != nil || !begin.Equal(at.Add(-time.Minute+time.Millisecond)) {
			return time.Time{}, 0, bad
		}
	}
	var count int64
	if metric == publishMetric && point.Value.DistributionValue != nil {
		count = point.Value.DistributionValue.Count
	} else if metric != publishMetric && point.Value.Int64Value != nil {
		count = *point.Value.Int64Value
	} else {
		return time.Time{}, 0, bad
	}
	if count < 0 {
		return time.Time{}, 0, bad
	}
	return at.UTC(), count, nil
}
