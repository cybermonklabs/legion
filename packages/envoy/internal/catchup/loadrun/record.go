//go:build catchupload

package loadrun

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type sample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

func scrape(ctx context.Context, target string) ([]sample, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("scrape %s: %s", target, response.Status)
	}
	return parseMetrics(response.Body)
}

func parseMetrics(reader io.Reader) ([]sample, error) {
	scanner := bufio.NewScanner(reader)
	var samples []sample
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, valueText, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("metric sample has no value: %q", line)
		}
		fields := strings.Fields(valueText)
		if len(fields) == 0 {
			return nil, fmt.Errorf("metric sample has no value: %q", line)
		}
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			return nil, err
		}
		point := sample{Name: name, Value: value, Labels: map[string]string{}}
		if at := strings.IndexByte(name, '{'); at >= 0 {
			point.Name = name[:at]
			labels := strings.TrimSuffix(name[at+1:], "}")
			for labels != "" {
				key, rest, ok := strings.Cut(labels, "=\"")
				if !ok {
					return nil, fmt.Errorf("invalid metric labels: %q", labels)
				}
				end := 0
				for end < len(rest) && (rest[end] != '"' || (end > 0 && rest[end-1] == '\\')) {
					end++
				}
				if end == len(rest) {
					return nil, fmt.Errorf("unterminated metric label: %q", labels)
				}
				text, err := strconv.Unquote("\"" + rest[:end] + "\"")
				if err != nil {
					return nil, err
				}
				point.Labels[key] = text
				labels = strings.TrimPrefix(rest[end+1:], ",")
			}
		}
		samples = append(samples, point)
	}
	return samples, scanner.Err()
}

func (l *Load) sample(ctx context.Context) (Edge, error) {
	edge := Edge{At: time.Now(), CPU: make(map[string]float64), Leaders: make(map[string]string), StorageBytes: make(map[string]uint64)}
	for _, member := range l.cluster.MemberProcessInfo() {
		metrics, err := scrape(ctx, member.MetricsURL)
		if err != nil {
			return edge, err
		}
		found := false
		for _, metric := range metrics {
			if metric.Name == "process_cpu_seconds_total" {
				edge.CPU[member.Name] = metric.Value
				found = true
			}
		}
		if !found {
			return edge, fmt.Errorf("member %s has no process_cpu_seconds_total", member.Name)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, member.MonitorURL+"/varz", nil)
		if err != nil {
			return edge, err
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return edge, err
		}
		var varz struct {
			JetStream struct {
				Stats struct {
					Store uint64 `json:"storage"`
				} `json:"stats"`
			} `json:"jetstream"`
		}
		decodeErr := json.NewDecoder(response.Body).Decode(&varz)
		_ = response.Body.Close()
		if decodeErr != nil || response.StatusCode != http.StatusOK {
			return edge, fmt.Errorf("member %s storage sample %s: %w", member.Name, response.Status, decodeErr)
		}
		edge.StorageBytes[member.Name] = varz.JetStream.Stats.Store
	}
	js, err := l.operator.JetStream(natsgo.MaxWait(5 * time.Second))
	if err != nil {
		return edge, err
	}
	for _, stream := range []string{"ENVOY_NOTIFICATIONS", native.MailboxStream, catchuptest.ContextRecordsStream} {
		info, err := js.StreamInfo(stream, natsgo.Context(ctx))
		if err != nil {
			return edge, err
		}
		if info.Cluster == nil || info.Cluster.Leader == "" {
			return edge, fmt.Errorf("stream %s has no leader", stream)
		}
		edge.Leaders[stream] = info.Cluster.Leader
	}
	l.mu.Lock()
	replicas := append([]*replica(nil), l.replicas...)
	l.mu.Unlock()
	for _, replica := range replicas {
		metrics, err := scrape(ctx, replica.http.URL+"/metrics")
		if err != nil {
			return edge, err
		}
		point := ReplicaSample{Replica: replica.id, At: time.Now(), Admitted: map[string]uint64{}, Refused: map[string]uint64{}, Unavailable: map[string]uint64{}}
		for _, metric := range metrics {
			switch metric.Name {
			case "envoy_catchup_slots_held":
				point.Slots = int(metric.Value)
			case "envoy_catchup_stored_reads_total":
				point.Admitted[metric.Labels["kind"]] += uint64(metric.Value)
			case "envoy_catchup_stored_read_refusals_total":
				point.Refused[metric.Labels["kind"]+":"+metric.Labels["reason"]] += uint64(metric.Value)
			case "envoy_catchup_unavailable_answers_total":
				point.Unavailable[metric.Labels["reason"]] += uint64(metric.Value)
			}
		}
		edge.Replicas = append(edge.Replicas, point)
	}
	return edge, nil
}

type apiRequests interface {
	RequestWithContext(context.Context, string, []byte) (*natsgo.Msg, error)
}

type guardRecorder struct {
	load *Load
	next apiRequests
}

type guardIdentity struct {
	ctx     context.Context
	subject string
}

func (r guardRecorder) RequestWithContext(ctx context.Context, subject string, body []byte) (*natsgo.Msg, error) {
	at := time.Now()
	answer, err := r.next.RequestWithContext(ctx, subject, body)
	parts := strings.Split(subject, ".")
	if len(parts) < 5 || (parts[3] != "INFO" && (parts[3] != "MSG" || len(parts) < 6 || parts[4] != "GET")) {
		return answer, err
	}
	stream, operation := parts[4], "STREAM.INFO"
	if parts[3] == "MSG" {
		stream, operation = parts[5], "STREAM.MSG.GET"
	}
	var request struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastBySubject  string `json:"last_by_subj"`
	}
	if len(body) > 0 {
		if decodeErr := json.Unmarshal(body, &request); decodeErr != nil {
			return answer, err
		}
	}
	call := StreamCall{At: at, Operation: operation, Stream: stream, Filter: request.SubjectsFilter, LastBySubject: request.LastBySubject, ResponseAt: time.Now()}
	if answer != nil {
		var response struct {
			State struct {
				Subjects map[string]uint64 `json:"subjects"`
			} `json:"state"`
		}
		if json.Unmarshal(answer.Data, &response) == nil {
			call.Listed = len(response.State.Subjects) > 0
		}
	}
	r.load.mu.Lock()
	if r.load.recording {
		keySubject := request.SubjectsFilter
		if keySubject == "" {
			keySubject = request.LastBySubject
		}
		if index, ok := r.load.guards[guardIdentity{ctx: ctx, subject: keySubject}]; ok {
			call.Guard = index + 1
			r.load.Report.Guards[index].Calls = append(r.load.Report.Guards[index].Calls, call)
		}
		r.load.Report.StreamCalls = append(r.load.Report.StreamCalls, call)
	}
	r.load.mu.Unlock()
	return answer, err
}

func unavailableDelta(start, end Edge) map[string]uint64 {
	before := map[int]map[string]uint64{}
	for _, replica := range start.Replicas {
		before[replica.Replica] = replica.Unavailable
	}
	counts := map[string]uint64{}
	for _, replica := range end.Replicas {
		for reason, total := range replica.Unavailable {
			previous := before[replica.Replica][reason]
			if total >= previous {
				counts[reason] += total - previous
			}
		}
	}
	return counts
}

func (l *Load) finish(t *testing.T) {
	t.Helper()
	requestsBySecond := make([][]Request, len(l.Report.Seconds))
	for _, request := range l.Report.Requests {
		if request.Second < 0 || request.Second >= len(l.Report.Seconds) {
			t.Errorf("request %s has out-of-window second %d", request.ID, request.Second)
			continue
		}
		second := &l.Report.Seconds[request.Second]
		requestsBySecond[request.Second] = append(requestsBySecond[request.Second], request)
		counts := second.Kinds[request.Kind]
		if counts.Reasons == nil {
			counts.Reasons = map[string]uint64{}
		}
		counts.Offered++
		if request.Outcome == "admitted" {
			counts.Admitted++
		} else {
			counts.Refused++
			if request.Outcome == "unavailable" {
				counts.Unavailable++
			}
			counts.Reasons[request.Refusal]++
		}
		second.Kinds[request.Kind] = counts
	}
	l.tokenMu.Lock()
	tokens := append([]tokenEvent(nil), l.tokens...)
	l.tokenMu.Unlock()
	for _, token := range tokens {
		offset := token.at.Sub(l.Report.Started)
		if offset < 0 || offset >= l.Report.measuredDuration() {
			continue
		}
		second := &l.Report.Seconds[int(offset/time.Second)]
		if second.ReplicaTokens == nil {
			second.ReplicaTokens = map[int]map[string]uint64{}
		}
		if second.ReplicaTokens[token.replica] == nil {
			second.ReplicaTokens[token.replica] = map[string]uint64{}
		}
		second.ReplicaTokens[token.replica][token.kind]++
		counts := second.Kinds[token.kind]
		counts.Tokens++
		second.Kinds[token.kind] = counts
	}
	for i := range l.Report.Seconds {
		second := &l.Report.Seconds[i]
		second.UnavailableReasons = unavailableDelta(second.Start, second.End)
		for _, replica := range second.End.Replicas {
			var before ReplicaSample
			for _, candidate := range second.Start.Replicas {
				if candidate.Replica == replica.Replica {
					before = candidate
				}
			}
			for labelled, total := range replica.Refused {
				kind, reason, _ := strings.Cut(labelled, ":")
				counts := second.Kinds[kind]
				if counts.ServiceRefusals == nil {
					counts.ServiceRefusals = map[string]uint64{}
				}
				counts.ServiceRefusals[reason] += total - before.Refused[labelled]
				second.Kinds[kind] = counts
			}
		}
		second.Latency = measure(requestsBySecond[i], second.UnavailableReasons)
		second.Receipts = second.Latency
		for reason, count := range second.UnavailableReasons {
			l.Report.Unavailable[reason] += count
		}
	}
	l.Report.Latency = measure(l.Report.Requests, l.Report.Unavailable)
	l.Report.Receipts = l.Report.Latency
	clear(l.pages)
	l.slotMu.Lock()
	l.Report.SlotChanges = append([]SlotChange(nil), l.slotChanges...)
	l.slotMu.Unlock()
}
