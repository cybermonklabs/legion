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

func nativeQueryFrom(now, previous time.Time) time.Time {
	if previous.Before(now.Add(-maxNativeWindow)) {
		return now.Add(-maxNativeAge).UTC().Truncate(time.Minute)
	}
	return previous
}

func (s *laneState) resumeNative(l lane, from, to time.Time, samples nativeSample, expired bool) bool {
	for at := to.UTC(); at.After(from); at = at.Add(-time.Minute) {
		begin := at.Add(-time.Minute)
		prior, hasPrior := samples.gauge[begin]
		count, hasCount := samples.gauge[at]
		if !hasPrior || !hasCount || begin.UnixNano() < max(s.BaseAt, s.BlindThrough) ||
			count-prior != samples.published[at]-samples.acknowledged[at] {
			continue
		}
		starts, confirms := s.activity(begin.UnixNano(), at.UnixNano(), at.UnixNano())
		if starts != samples.published[at] || confirms != samples.acknowledged[at] {
			continue
		}
		threshold := l.threshold()
		priorEstimate := s.estimate(begin.UnixNano(), threshold)
		absoluteAgreement := priorEstimate.count == prior &&
			s.estimate(at.UnixNano(), threshold).count == count
		if !absoluteAgreement && (!expired || s.BlindThrough != 0) {
			continue
		}
		needsAnchor := !absoluteAgreement || s.BlindThrough != 0
		if needsAnchor && (!at.Equal(to) || !s.canReanchorNative(begin, at, samples)) {
			continue
		}
		if needsAnchor {
			start := begin.UnixNano()
			since := int64(0)
			if s.BlindThrough == 0 {
				since = priorEstimate.since
			}
			tally := backlogTally{count: prior, since: above(since, start, prior, threshold)}
			tally = s.replayAfter(start, at.UnixNano(), threshold, tally)
			if !absoluteAgreement && tally.count != count {
				continue
			}
			s.Replay = &nativeReplay{At: at.UnixNano(), Count: count, AboveSince: tally.since}
			s.BlindThrough = 0
		}
		s.NativeAt, s.NativeCount, s.VerifiedAt, s.NativeOK = at.UnixNano(), count, at.UnixNano(), true
		return true
	}
	return false
}

func (s *laneState) canReanchorNative(begin, end time.Time, samples nativeSample) bool {
	if samples.published == nil || samples.acknowledged == nil ||
		begin.Add(-storeBoundary).UnixNano() < max(s.BaseAt, s.BlindThrough) {
		return false
	}
	first, _ := s.activity(begin.Add(-storeBoundary).UnixNano(), begin.UnixNano(), begin.UnixNano())
	last, _ := s.activity(end.Add(-storeBoundary).UnixNano(), end.UnixNano(), end.UnixNano())
	_, afterCut := s.activity(end.UnixNano(), end.Add(countSettle).UnixNano(), end.UnixNano())
	return first == 0 && last == 0 && afterCut == 0
}

func (c *checkpoint) reconcile(l lane, now time.Time, samples nativeSample) {
	s := &c.Lanes[l]
	from := time.Unix(0, s.NativeAt).UTC()
	limit := now.Add(-minNativeAge).UTC().Truncate(time.Minute)
	recent := now.Add(-maxNativeAge).UTC().Truncate(time.Minute)
	s.NativeOK = false
	if nativeQueryFrom(now, from).After(from) {
		if !s.resumeNative(l, recent, limit, samples, true) {
			return
		}
		from = time.Unix(0, s.NativeAt).UTC()
	}
	count := s.NativeCount
	if same, present := samples.gauge[from]; present && same == count && !from.Before(now.Add(-maxNativeAge)) {
		if s.VerifiedAt == s.NativeAt ||
			(s.NativeAt >= s.BaseAt && s.estimate(s.NativeAt, l.threshold()).count == same) {
			s.VerifiedAt, s.NativeOK = s.NativeAt, true
		}
	}
	explicit := true
	lastGauge := s.NativeAt
	needsCorroboration := false
	var blindPublishes int64
	for at := from.Add(time.Minute); !at.After(limit); at = at.Add(time.Minute) {
		t, begin := at.UnixNano(), at.Add(-time.Minute).UnixNano()
		published, hasPublish := samples.published[at]
		acked, hasAck := samples.acknowledged[at]
		missing := !hasPublish || !hasAck
		explicit = explicit && !missing
		logWindow := begin >= s.BaseAt || s.BaseAt == c.Seed
		if missing && (!logWindow || s.BlindThrough > s.NativeAt) {
			if !s.resumeNative(l, recent, limit, samples, false) {
				s.NativeOK = false
				break
			}
			at = time.Unix(0, s.NativeAt).UTC()
			count, lastGauge = s.NativeCount, s.NativeAt
			explicit, needsCorroboration, blindPublishes = true, false, 0
			continue
		}
		starts, confirms := s.activity(begin, t, t)
		unexplained := (!hasPublish && starts > 0) || (!hasAck && confirms > 0)
		unmatchedAck := logWindow && acked > confirms
		if unexplained || unmatchedAck {
			needsCorroboration, s.NativeOK = true, false
		}
		if published < 0 || acked < 0 || published > math.MaxInt64-count || acked > count+published {
			s.NativeOK = false
			break
		}
		count += published - acked
		if s.BlindThrough != 0 && t > s.BlindThrough {
			blindPublishes += min(published, math.MaxInt64-blindPublishes)
		}
		gauge, present := samples.gauge[at]
		if !present {
			continue
		}
		s.NativeOK = false
		if count != gauge {
			continue
		}
		adjacentGauge := lastGauge == begin
		lastGauge = t
		if unexplained || unmatchedAck || (needsCorroboration && !adjacentGauge) {
			continue
		}
		crossing, _ := s.activity(at.Add(-storeBoundary).UnixNano(), t, t)
		if missing && crossing > 0 {
			continue
		}
		covered := explicit
		blind := s.BlindThrough
		if blind == 0 || t <= blind {
			s.NativeAt, s.NativeCount = t, count
			explicit, needsCorroboration = true, false
		}
		if at.Before(now.Add(-maxNativeAge)) || t < s.BaseAt || (blind != 0 && (t <= blind || !covered)) {
			continue
		}
		threshold := l.threshold()
		estimate := s.estimate(t, threshold)
		if count != estimate.count {
			if !covered && missing && !adjacentGauge {
				continue
			}
			_, afterCut := s.activity(t, at.Add(countSettle).UnixNano(), t)
			if afterCut > 0 || (count < estimate.count && (crossing > 0 || starts > published)) {
				continue
			}
		}
		if count != estimate.count || blind != 0 {
			since := estimate.since
			if blind != 0 {
				from := max(blind, s.BaseAt)
				lowerBound := max(-maxEvents, count-blindPublishes)
				tally := backlogTally{count: lowerBound, since: above(0, from, lowerBound, threshold)}
				since = s.replayAfter(from, t, threshold, tally).since
			}
			s.Replay = &nativeReplay{At: t, Count: count, AboveSince: above(since, t, count, threshold)}
		}
		s.NativeAt, s.NativeCount, s.VerifiedAt, s.NativeOK = t, count, t, true
		s.BlindThrough, blindPublishes = 0, 0
		explicit, needsCorroboration = true, false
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
		queryFrom := nativeQueryFrom(now, from[l])
		start := queryFrom.Add(-time.Minute)
		end := now.Add(-minNativeAge).UTC().Truncate(time.Minute)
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
