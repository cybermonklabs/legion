//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type FollowersRead struct {
	Topic             string `json:"topic"`
	Started, Answered time.Time
	Pages             int                                    `json:"pages"`
	Followers         []listenerwire.CatchupDispatchFollower `json:"followers"`
	Error             string                                 `json:"error,omitempty"`
}

type FollowersWindow struct {
	Contexts                                     int             `json:"contexts"`
	RunSeconds                                   int             `json:"run_seconds"`
	Reads                                        []FollowersRead `json:"reads"`
	Measure                                      Measure         `json:"measure"`
	Over500ms                                    int             `json:"over_500ms"`
	CPUStart, CPUEnd, BaselineStart, BaselineEnd Edge
	LeaderCPUSeconds                             float64  `json:"leader_cpu_seconds"`
	BaselineCPUSeconds                           float64  `json:"baseline_cpu_seconds"`
	NetCPUSeconds                                float64  `json:"net_cpu_seconds"`
	Windows                                      []Second `json:"windows"`
}

func TestCatchupLoadFollows(t *testing.T) {
	contexts := 10000
	if explicitlySet("catchupload.contexts") {
		contexts = *contextsFlag
	}
	if contexts < 711 {
		t.Fatal("the followers fixture needs at least 711 contexts")
	}
	seconds := *secondsFlag
	if seconds < 1 {
		t.Fatal("followers measured seconds must be positive")
	}
	var windows []FollowersWindow
	for _, scale := range []int{1, 10} {
		t.Run(fmt.Sprintf("contexts-%d", contexts*scale), func(t *testing.T) {
			windows = append(windows, runFollowers(t, contexts*scale, seconds))
		})
	}
	if len(windows) != 2 {
		t.Fatal("both followers scales did not finish")
	}
	if !explicitlySet("catchupload.contexts") {
		for _, window := range windows {
			if window.Over500ms > 2 {
				t.Errorf("%d contexts: %d of %d followers reads exceed 500ms, want at most 2", window.Contexts, window.Over500ms, len(window.Reads))
			}
			if window.Measure.P95Seconds > .2 {
				t.Errorf("%d contexts followers p95 %.6fs exceeds 200ms", window.Contexts, window.Measure.P95Seconds)
			}
		}
		if windows[1].Measure.P99Seconds > windows[0].Measure.P99Seconds*1.5 {
			t.Errorf("followers p99 grows from %.6fs to %.6fs, above 1.5x", windows[0].Measure.P99Seconds, windows[1].Measure.P99Seconds)
		}
		if windows[1].NetCPUSeconds > windows[0].NetCPUSeconds*1.5 {
			t.Errorf("followers leader CPU above baseline grows from %.6fs to %.6fs, above 1.5x", windows[0].NetCPUSeconds, windows[1].NetCPUSeconds)
		}
	}
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	file := must(os.Create(filepath.Join(dir, artifactName(t.Name()))))
	encodeErr := json.NewEncoder(file).Encode(windows)
	closeErr := file.Close()
	if encodeErr != nil || closeErr != nil {
		t.Fatalf("write followers artifact: %v; %v", encodeErr, closeErr)
	}
}

func runFollowers(t *testing.T, contexts, seconds int) FollowersWindow {
	t.Helper()
	sessions := make([]string, contexts)
	for i := range contexts {
		sessions[i] = fmt.Sprintf("ses_follows_%06d", i)
		if i >= 111 && i < 711 {
			sessions[i] += strings.Repeat("x", native.NativeSessionIDMaxBytes-len(sessions[i]))
		}
	}
	l := newLoad(t, Run{Name: t.Name(), Replicas: 1, Duration: time.Duration(seconds) * time.Second}, options{holdCollection: true, sessionIDs: sessions})
	dispatch := l.cluster.Connect(t, 0, l.cluster.Dispatch(t, "load"), natsgo.Name(t.Name()+"-dispatch"))
	expected := make(map[string][]string)
	topics := make([]string, 38)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.follows%02d", i)
	}
	for i := range contexts {
		sid := sessions[i]
		projects := []string{"INFRA"}
		topic := fmt.Sprintf("notifications.team.other%06d.>", i)
		if i < 111 {
			topic = topics[i/3] + ".>"
			expected[topics[i/3]] = append(expected[topics[i/3]], sid)
		} else if i < 711 {
			topic = topics[37] + ".>"
			expected[topics[37]] = append(expected[topics[37]], sid)
		}
		cid := must(native.ContextID(sid, "person", false, projects))
		connection := l.cluster.Connect(t, 0, l.cluster.Session(t, sid, cid), natsgo.Name(t.Name()+"-registration"))
		c := &client{sid: sid, cid: cid, conn: connection, projects: projects}
		if err := c.register(testnats.Context(t), []string{topic}); err != nil {
			t.Fatalf("register followers context %d: %v", i, err)
		}
		connection.Close()
	}
	for topic := range expected {
		slices.Sort(expected[topic])
	}
	l.awaitSlots(t)
	requestSubject := must(listenerwire.CatchupDispatchFollowsSubject("load"))
	read := func(ctx context.Context, topic string) FollowersRead {
		result := FollowersRead{Topic: topic, Started: time.Now()}
		cursor := ""
		for {
			request := listenerwire.CatchupDispatchFollowsRequest{RequestID: randomID(), Forms: contracts.TopicForms(topic), Cursor: cursor}
			body, err := listenerwire.EncodeCatchup(request)
			if err != nil {
				result.Error = err.Error()
				break
			}
			message, err := dispatch.RequestWithContext(ctx, requestSubject, body)
			if err != nil {
				result.Error = err.Error()
				break
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchFollowsAnswer](message.Data)
			if err != nil || answer.Refusal != nil || answer.Result == nil {
				result.Error = fmt.Sprintf("followers answer %s: %v", message.Data, err)
				break
			}
			result.Pages++
			result.Followers = append(result.Followers, answer.Result.Followers...)
			if answer.Result.Cursor == "" {
				break
			}
			if answer.Result.Cursor <= cursor {
				result.Error = "followers cursor did not advance"
				break
			}
			cursor = answer.Result.Cursor
		}
		result.Answered = time.Now()
		return result
	}
	ctx := testnats.Context(t)
	for range 5 {
		start := time.Now()
		for i, topic := range topics {
			read(ctx, topic)
			waitUntil(ctx, start.Add(time.Duration(i+1)*time.Second/38))
		}
	}
	window := FollowersWindow{Contexts: contexts, RunSeconds: seconds}
	window.CPUStart = must(l.sample(ctx))
	start := time.Now()
	l.mu.Lock()
	l.Report.Started = start
	l.recording = true
	l.mu.Unlock()
	var mu sync.Mutex
	var readers sync.WaitGroup
	previous := window.CPUStart
	for second := range seconds {
		for i, topic := range topics {
			waitUntil(ctx, start.Add(time.Duration(second)*time.Second+time.Duration(i)*time.Second/38))
			readers.Add(1)
			go func() {
				defer readers.Done()
				answer := read(ctx, topic)
				mu.Lock()
				window.Reads = append(window.Reads, answer)
				mu.Unlock()
			}()
		}
		waitUntil(ctx, start.Add(time.Duration(second+1)*time.Second))
		edge := must(l.sample(ctx))
		window.Windows = append(window.Windows, Second{Index: second, Start: previous, End: edge})
		previous = edge
	}
	readers.Wait()
	window.CPUEnd = must(l.sample(ctx))
	window.LeaderCPUSeconds = leaderCPU(t, window.Windows)
	window.BaselineStart = must(l.sample(ctx))
	baselineStart := time.Now()
	previous = window.BaselineStart
	var baseline []Second
	for second := range 60 {
		waitUntil(ctx, baselineStart.Add(time.Duration(second+1)*time.Second))
		edge := must(l.sample(ctx))
		baseline = append(baseline, Second{Index: second, Start: previous, End: edge})
		previous = edge
	}
	window.BaselineEnd = previous
	window.BaselineCPUSeconds = leaderCPU(t, baseline)
	window.NetCPUSeconds = window.LeaderCPUSeconds - window.BaselineCPUSeconds*float64(seconds)/60
	var observations []Request
	for _, answer := range window.Reads {
		if answer.Error != "" {
			t.Error(answer.Error)
		}
		got := make([]string, len(answer.Followers))
		for i, follower := range answer.Followers {
			got[i] = follower.SessionID
			if !follower.Removable || follower.More != 0 || !slices.Equal(follower.Topics, []string{answer.Topic + ".>"}) {
				t.Errorf("topic %s follower metadata %+v", answer.Topic, follower)
			}
		}
		if !slices.Equal(got, expected[answer.Topic]) {
			t.Errorf("topic %s returned %d followers, want %d in exact sid order", answer.Topic, len(got), len(expected[answer.Topic]))
		}
		wantPages := 1
		if answer.Topic == topics[37] {
			wantPages = 3
		}
		if answer.Pages != wantPages {
			t.Errorf("topic %s answered in %d pages, want %d", answer.Topic, answer.Pages, wantPages)
		}
		latency := answer.Answered.Sub(answer.Started).Seconds()
		if latency > .5 {
			window.Over500ms++
		}
		observations = append(observations, Request{LatencySeconds: latency})
	}
	if len(window.Reads) != seconds*38 {
		t.Errorf("followers reads = %d, want %d", len(window.Reads), seconds*38)
	}
	window.Measure = measure(observations, nil)
	return window
}

func leaderCPU(t *testing.T, windows []Second) float64 {
	t.Helper()
	total := 0.0
	for _, window := range windows {
		leader := window.Start.Leaders["KV_"+native.ContextRecordsBucket]
		if leader == "" || window.End.Leaders["KV_"+native.ContextRecordsBucket] != leader {
			t.Fatalf("followers window %d changed leader: %v -> %v", window.Index, window.Start.Leaders, window.End.Leaders)
		}
		delta := window.End.CPU[leader] - window.Start.CPU[leader]
		if delta < 0 || math.IsNaN(delta) {
			t.Fatalf("leader %s CPU moved backwards or is not a number", leader)
		}
		total += delta
	}
	return total
}
