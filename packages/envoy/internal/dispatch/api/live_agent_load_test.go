//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

var (
	agentLoadDuration      = flag.Duration("agent-load-duration", 0, "live output duration; default 20s for the smoke and 5m for qualification")
	agentLoadBusiestMinute = flag.Int("agent-load-busiest-minute", -1, "largest production minute in the preceding 24 hours, summed over every Dispatch process")
	agentLoadHold          = flag.Duration("agent-load-hold", 0, "negative control: hold each NATS frame for this duration before the relay receives it")
	agentLoadDrop          = flag.Int("agent-load-drop", 0, "negative control: drop this output frame's ordinal before the relay receives it")
)

//nolint:paralleltest // The latency assertion needs the package's other tests to stay idle.
func TestAnAgentViewRelaysTenTimesTheBusiestMinuteWithinASecond(t *testing.T) {
	span := *agentLoadDuration
	if span == 0 {
		span = 20 * time.Second
	}
	if span <= 0 || span > 20*time.Second {
		t.Fatal("the smoke duration must be above 0 and at most 20s; use the qualification test for a longer run")
	}
	runAgentViewLoad(t, span, max(308, *agentLoadBusiestMinute))
}

func runAgentViewLoad(t *testing.T, span time.Duration, busiest int) {
	t.Helper()
	const views = 3
	frames := int(math.Ceil(float64(10*busiest) * math.Max(1, span.Minutes())))
	burst := busiest
	if *agentLoadHold < 0 || *agentLoadDrop < 0 || *agentLoadDrop > frames {
		t.Fatal("agent-load-hold must be nonnegative and agent-load-drop must be between 0 and the output frame count")
	}
	_, url := testnats.Start(t)
	registry := metrics.New()
	var source agentstream.Source = agentstream.NewNATS(dialReplayAgentStream(t, url))
	if *agentLoadHold != 0 || *agentLoadDrop != 0 {
		source = &heldAgentLoadSource{Source: source, hold: *agentLoadHold, drop: *agentLoadDrop, buffer: frames + views}
	}
	rig := newLiveSocketRig(t, testServerOptions{agentStream: source, metrics: registry}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	sessions := make([]*replaySession, views)
	ids := make([]string, views)
	subs := make(map[string]int, views)
	for index := range views {
		ids[index] = fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1)
		sessions[index] = startReplaySessionFor(t, url, ids[index])
		sub := fmt.Sprintf("agent-%d", index+1)
		subs[sub] = index
		client.subscribeAgent(t, sub, ids[index])
		client.agentFrame(t, sub, agentEventResponder)
	}

	ctx, cancel := context.WithTimeout(t.Context(), span+25*time.Second)
	defer cancel()
	published := make(chan error, 1)
	started := time.Now()
	t.Logf("duration=%s production busiest minute=%d effective minute=%d frames=%d views=%d hold=%s drop=%d",
		span, *agentLoadBusiestMinute, busiest, frames, views, *agentLoadHold, *agentLoadDrop)
	go func() {
		sequences := make([]int, views)
		paced := 0
		for ordinal := 1; ordinal <= frames; ordinal++ {
			due := started.Add(span / 2)
			if ordinal <= (frames-burst)/2 || ordinal > (frames-burst)/2+burst {
				paced++
				due = started.Add(time.Duration(paced) * span / time.Duration(frames-burst))
			}
			timer := time.NewTimer(time.Until(due))
			select {
			case <-ctx.Done():
				timer.Stop()
				published <- ctx.Err()
				return
			case <-timer.C:
			}
			index := (ordinal - 1) % views
			sequences[index]++
			data := fmt.Appendf(nil, `{"v":1,"kind":"message","seq":%d,"ordinal":%d,"publishedAt":%d}`, sequences[index], ordinal, time.Now().UnixMilli())
			if err := sessions[index].conn.Publish(contracts.AgentStreamFramesSubject(ids[index]), data); err != nil {
				published <- err
				return
			}
		}
		for index, session := range sessions {
			data := fmt.Appendf(nil, `{"v":1,"kind":"message","seq":%d}`, sequences[index]+1)
			if err := session.conn.Publish(contracts.AgentStreamFramesSubject(ids[index]), data); err != nil {
				published <- err
				return
			}
			if err := session.conn.FlushWithContext(ctx); err != nil {
				published <- err
				return
			}
		}
		published <- nil
	}()

	lags := make([]time.Duration, 0, frames)
	next := make([]int, views)
	complete := make([]bool, views)
	for index := range next {
		next[index] = 1
	}
	for remaining := views; remaining > 0; {
		select {
		case <-ctx.Done():
			t.Fatalf("received %d of %d frames before the load deadline: %v", len(lags), frames, ctx.Err())
		case <-client.ended:
			t.Fatalf("the socket ended after %d of %d frames: %v", len(lags), frames, client.err)
		case data := <-client.frames:
			received := time.Now()
			frame := decodeSocketFrame(t, data)
			if _, heartbeat := frame.(LiveHeartbeat); heartbeat {
				continue
			}
			agent, ok := frame.(LiveAgentFrame)
			if !ok || agent.Event != agentEventFrame {
				t.Fatalf("received %+v, want a live agent frame", frame)
			}
			index, known := subs[agent.Sub]
			if !known || complete[index] {
				t.Fatalf("received a frame for an unknown or completed view: %+v", agent)
			}
			var body struct {
				Seq         int   `json:"seq"`
				Ordinal     int   `json:"ordinal"`
				PublishedAt int64 `json:"publishedAt"`
			}
			if err := json.Unmarshal(agent.Data, &body); err != nil {
				t.Fatalf("decode the frame of view %s: %v", agent.Sub, err)
			}
			if body.Seq != next[index] {
				t.Errorf("view %s received sequence %d, want %d: a frame was lost, duplicated or reordered", agent.Sub, body.Seq, next[index])
			}
			next[index] = body.Seq + 1
			count := frames / views
			if index < frames%views {
				count++
			}
			if body.Seq == count+1 && body.PublishedAt == 0 && body.Ordinal == 0 {
				complete[index] = true
				remaining--
				continue
			}
			if body.Ordinal < 1 || body.Ordinal > frames || (body.Ordinal-1)%views != index || body.Seq != (body.Ordinal-1)/views+1 {
				t.Fatalf("view %s received an output frame from another sequence: %s", agent.Sub, agent.Data)
			}
			if body.PublishedAt <= 0 || body.PublishedAt > received.UnixMilli() {
				t.Fatalf("frame %d has invalid publish time %d at receipt %d", body.Ordinal, body.PublishedAt, received.UnixMilli())
			}
			lags = append(lags, received.Sub(time.UnixMilli(body.PublishedAt)))
		}
	}
	if err := <-published; err != nil {
		t.Fatalf("publish the load and its final barriers: %v", err)
	}
	if len(lags) != frames {
		t.Errorf("received %d output frames, want %d", len(lags), frames)
	}
	samples := scrape(t, registry)
	metric := func(suffix string) int {
		t.Helper()
		for line := range strings.SplitSeq(samples, "\n") {
			if value, ok := strings.CutPrefix(line, agentFrameRelaySeconds+suffix+" "); ok {
				count, err := strconv.Atoi(value)
				if err != nil {
					t.Fatalf("read relay metric %s: %v", line, err)
				}
				return count
			}
		}
		t.Fatalf("relay metric %s%s is missing:\n%s", agentFrameRelaySeconds, suffix, samples)
		return 0
	}
	count, within := metric("_count"), metric(`_bucket{le="1"}`)
	if count != frames {
		t.Errorf("the relay metric counted %d output frames, want %d", count, frames)
	}
	if want := (frames*99 + 99) / 100; within < want {
		t.Errorf("the relay metric has %d of %d frames at most 1s, want at least %d for p99 <= 1s", within, frames, want)
	}
	if len(lags) == 0 {
		t.Fatal("the views received no output frames")
	}
	slices.Sort(lags)
	p99 := lags[(len(lags)*99+99)/100-1]
	t.Logf("%d frames in %s across %d views: publish-to-receipt p99=%s max=%s metric count=%d <=1s=%d", len(lags), time.Since(started), views, p99, lags[len(lags)-1], count, within)
	if p99 > time.Second {
		t.Errorf("publish-to-frame p99 = %s, want at most 1s", p99)
	}
}

type heldAgentLoadSource struct {
	agentstream.Source
	hold   time.Duration
	drop   int
	buffer int
}

func (s *heldAgentLoadSource) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	type pendingFrame struct {
		frame agentstream.Frame
		due   time.Time
	}
	ctx, cancel := context.WithCancel(context.Background())
	pending := make(chan pendingFrame, s.buffer)
	unsubscribe, err := s.Source.Subscribe(sessionID, func(frame agentstream.Frame) {
		if s.drop > 0 {
			var body struct {
				Ordinal int `json:"ordinal"`
			}
			if json.Unmarshal(frame, &body) == nil && body.Ordinal == s.drop {
				return
			}
		}
		item := pendingFrame{frame: frame, due: time.Now().Add(s.hold)}
		select {
		case <-ctx.Done():
		case pending <- item:
		}
	})
	if err != nil {
		cancel()
		return nil, err
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-ctx.Done():
				return
			case item := <-pending:
				timer := time.NewTimer(time.Until(item.due))
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				deliver(item.frame)
			}
		}
	}()
	return func() {
		cancel()
		unsubscribe()
		<-ended
	}, nil
}
