package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	// jszKillDiagEnv gates the diagnostic and gives its population; CI sets no such variable.
	jszKillDiagEnv = "ENVOY_JSZ_KILL_DIAG_CONSUMERS"
	// jszKillEverySecondEnv, when set, begins a round of reads every second even while the last
	// round still runs. By default a round begins at the first whole second after the last one
	// ended, so no survivor serves two reads at once.
	jszKillEverySecondEnv = "ENVOY_JSZ_KILL_DIAG_EVERY_SECOND"
	// jszKillGuard is the whole run's hang guard, inside the -timeout=10m it runs under, so the
	// test fails naming its phase rather than panicking.
	jszKillGuard = 9*time.Minute + 30*time.Second
	// jszKillPageLimit is the harness's /jsz page limit (envoyload.StepCollector's default).
	jszKillPageLimit = 1024
	// After the kill, rounds of reads begin from second 0 through second jszKillMinWatch, and on
	// until every consumer has a leader, up to second jszKillMaxWatch.
	jszKillMinWatch   = 60
	jszKillMaxWatch   = 240
	jszKillControlFor = 10
	// jszKillPublishEvery is the steady publish rate onto the idle sessions' subjects, 50 a second.
	jszKillPublishEvery = 20 * time.Millisecond
	jszKillRSSLimit     = 5 << 30
	// jszKillAcked sessions get two frames delivered and the first acked, so their delivered, ack
	// floor and ack-pending fields carry values; jszKillWaiting sessions get one frame delivered and
	// acked and then hold a pull request waiting, as a live relay's consumer does.
	jszKillAcked   = 60
	jszKillWaiting = 60
	// jszKillFirstSnapshot is the second after the kill whose follower answers stand for the
	// outage's start: earlier than any Raft election timeout (nats-server's 4 s minimum).
	jszKillFirstSnapshot = 2
)

// jszKillKeptFields are the fields of jetstream.ConsumerInfo, what the consumer sample keeps of each
// consumer, that its encoding always carries, and cluster, which a replicated consumer's carries.
var jszKillKeptFields = []string{"stream_name", "name", "created", "config", "delivered", "ack_floor",
	"num_ack_pending", "num_redelivered", "num_waiting", "num_pending", "ts", "cluster"}

func jszKillLog(t *testing.T, kind string, facts any) {
	t.Helper()
	b, err := json.Marshal(facts)
	if err != nil {
		t.Fatalf("encode %s: %v", kind, err)
	}
	t.Logf("DIAG %s %s", kind, b)
}

func jszKillMs(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

type jszKillMember struct {
	Name string
	Base string
}

// jszKillRead is one paged /jsz read of one server, as the harness's step collector pages it.
type jszKillRead struct {
	Phase    string  `json:"phase"`
	Server   string  `json:"server"`
	Second   int     `json:"second"`
	StartMs  float64 `json:"start_ms"`
	TookMs   float64 `json:"took_ms"`
	Pages    int     `json:"pages"`
	Answered bool    `json:"answered"`
	Err      string  `json:"error,omitempty"`
	Named    int     `json:"named"`
	// Led counts the consumers whose cluster.leader is neither empty nor the killed member.
	Led          int    `json:"led"`
	Lacking      int    `json:"lacking_fields"`
	MetaLeader   string `json:"meta_leader"`
	StreamLeader string `json:"stream_leader"`

	leaders map[string]string
	entries map[string]json.RawMessage
}

type jszKillPage struct {
	ServerID string    `json:"server_id"`
	Now      time.Time `json:"now"`
	Total    int       `json:"total"`
	Meta     *struct {
		Leader string `json:"leader"`
	} `json:"meta_cluster"`
	Accounts []struct {
		Streams []struct {
			Name    string `json:"name"`
			Cluster *struct {
				Leader string `json:"leader"`
			} `json:"cluster"`
			Consumers []json.RawMessage `json:"consumer_detail"`
		} `json:"stream_detail"`
	} `json:"account_details"`
}

func jszKillGet(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode/100 != 2 {
		return nil, fmt.Errorf("HTTP %d: %s", response.StatusCode, bytes.TrimSpace(body))
	}
	return body, nil
}

// jszKillReadServer reads member's /jsz from offset 0, each next offset past the accounts read so
// far, through the page that holds no account, all within RequestTimeout, the bound of one
// consumer sample: the loop of envoyload.CollectJszPages, which this package cannot import. The
// time is the pages' fetch and decode, as the harness times its read; reading each consumer's
// entry comes after. excluded is a leader name that counts as no leader, the killed member's.
func jszKillReadServer(ctx context.Context, client *http.Client, member jszKillMember, phase, excluded string, second int, origin time.Time, keep bool) *jszKillRead {
	r := &jszKillRead{Phase: phase, Server: member.Name, Second: second, leaders: map[string]string{}}
	if keep {
		r.entries = map[string]json.RawMessage{}
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	start := time.Now()
	r.StartMs = jszKillMs(start.Sub(origin))
	var entries []json.RawMessage
	err := func() error {
		for offset := 0; ; {
			raw, err := jszKillGet(ctx, client, fmt.Sprintf("%s/jsz?accounts=true&streams=true&consumers=true&config=true&limit=%d&offset=%d",
				strings.TrimRight(member.Base, "/"), jszKillPageLimit, offset))
			if err != nil {
				return fmt.Errorf("page at offset %d: %w", offset, err)
			}
			r.Pages++
			var page jszKillPage
			if err := json.Unmarshal(raw, &page); err != nil {
				return fmt.Errorf("page at offset %d: %w", offset, err)
			}
			if page.ServerID == "" || page.Now.IsZero() {
				return fmt.Errorf("page at offset %d names no server_id or now", offset)
			}
			if r.Pages == 1 && page.Meta != nil {
				r.MetaLeader = page.Meta.Leader
			}
			if len(page.Accounts) == 0 {
				return nil
			}
			for _, account := range page.Accounts {
				for _, stream := range account.Streams {
					if stream.Name != Stream {
						continue
					}
					if stream.Cluster != nil {
						r.StreamLeader = stream.Cluster.Leader
					}
					entries = append(entries, stream.Consumers...)
				}
			}
			offset += len(page.Accounts)
			if offset > page.Total {
				return fmt.Errorf("%d accounts read of a total of %d: the server ignores offset", offset, page.Total)
			}
		}
	}()
	took := time.Since(start)
	r.TookMs = jszKillMs(took)
	var takeErr error
	for _, entry := range entries {
		if takeErr == nil {
			takeErr = r.take(entry, excluded)
		}
	}
	err = errors.Join(err, takeErr)
	switch {
	case err != nil:
		r.Err = err.Error()
	case took >= RequestTimeout:
		r.Err = "answered past the ten-second bound"
	default:
		r.Answered = true
	}
	r.Named = len(r.leaders)
	return r
}

func (r *jszKillRead) take(entry json.RawMessage, excluded string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entry, &fields); err != nil {
		return fmt.Errorf("a consumer_detail entry: %w", err)
	}
	var name string
	if err := json.Unmarshal(fields["name"], &name); err != nil || name == "" {
		return fmt.Errorf("a consumer_detail entry names no consumer: %s", entry)
	}
	var cluster struct {
		Leader string `json:"leader"`
	}
	if raw, ok := fields["cluster"]; ok {
		if err := json.Unmarshal(raw, &cluster); err != nil {
			return fmt.Errorf("consumer %s's cluster: %w", name, err)
		}
	}
	for _, key := range jszKillKeptFields {
		if _, ok := fields[key]; !ok {
			r.Lacking++
			break
		}
	}
	r.leaders[name] = cluster.Leader
	if cluster.Leader != "" && cluster.Leader != excluded {
		r.Led++
	}
	if r.entries != nil {
		r.entries[name] = entry
	}
	return nil
}

// jszKillTick is one round of reads, one of each server, begun together at a whole second.
type jszKillTick struct {
	Phase  string `json:"phase"`
	Second int    `json:"second"`
	// Together is whether the reads that answered within the bound name every consumer between
	// them, and Each whether every read answered and named every consumer.
	Together bool `json:"together_complete"`
	Each     bool `json:"each_complete"`
	// AllLed is whether every read answered and, for every consumer, they all name the same leader,
	// neither empty nor the killed member.
	AllLed       bool     `json:"all_led"`
	Missing      int      `json:"missing_together"`
	MissingNames []string `json:"missing_example,omitempty"`
	Unled        int      `json:"without_agreed_leader"`

	reads []*jszKillRead
}

type jszKillDiag struct {
	client     *http.Client
	population []string
}

func (d *jszKillDiag) tick(ctx context.Context, phase string, second int, members []jszKillMember, excluded string, origin time.Time, keep bool) *jszKillTick {
	tk := &jszKillTick{Phase: phase, Second: second, reads: make([]*jszKillRead, len(members))}
	var reads sync.WaitGroup
	for i, member := range members {
		reads.Go(func() { tk.reads[i] = jszKillReadServer(ctx, d.client, member, phase, excluded, second, origin, keep) })
	}
	reads.Wait()
	tk.Together, tk.Each, tk.AllLed = true, true, true
	for _, name := range d.population {
		named, led, leader := false, true, ""
		for i, r := range tk.reads {
			l, ok := r.leaders[name]
			named = named || (ok && r.Answered)
			if !ok || !r.Answered {
				tk.Each = false
				led = false
				continue
			}
			if l == "" || l == excluded || (i > 0 && l != leader) {
				led = false
			}
			if i == 0 {
				leader = l
			}
		}
		if !named {
			tk.Together = false
			tk.Missing++
			if len(tk.MissingNames) < 5 {
				tk.MissingNames = append(tk.MissingNames, name)
			}
		}
		if !led {
			tk.AllLed = false
			tk.Unled++
		}
	}
	return tk
}

// jszKillListed is every page of CONSUMER.LIST and a CONSUMER.INFO of each name a page answered
// missing or offline: the read the consumer sample makes, whose infos it keeps.
type jszKillListed struct {
	Pages      int               `json:"pages"`
	TookMs     float64           `json:"took_ms"`
	Total      int               `json:"total"`
	Infos      int               `json:"infos"`
	Missing    []string          `json:"missing,omitempty"`
	Offline    map[string]string `json:"offline,omitempty"`
	Direct     int               `json:"direct_reads"`
	Leaderless int               `json:"infos_without_leader"`

	infos map[string]json.RawMessage
}

func jszKillName(raw json.RawMessage) string {
	var named struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &named)
	return named.Name
}

func jszKillLeaderOf(raw json.RawMessage) string {
	var info struct {
		Cluster *struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
	}
	if json.Unmarshal(raw, &info) != nil || info.Cluster == nil {
		return ""
	}
	return info.Cluster.Leader
}

func jszKillListConsumers(ctx context.Context, conn *nats.Conn) (*jszKillListed, error) {
	l := &jszKillListed{infos: map[string]json.RawMessage{}, Offline: map[string]string{}}
	start := time.Now()
	defer func() { l.TookMs = jszKillMs(time.Since(start)) }()
	for offset := 0; ; offset += natsserver.JSApiListLimit {
		request, cancel := context.WithTimeout(ctx, RequestTimeout)
		msg, err := conn.RequestWithContext(request, consumerListSubject, fmt.Appendf(nil, `{"offset":%d}`, offset))
		cancel()
		if err != nil {
			return l, fmt.Errorf("CONSUMER.LIST offset %d: %w", offset, err)
		}
		var page struct {
			Total     int                 `json:"total"`
			Consumers []json.RawMessage   `json:"consumers"`
			Missing   []string            `json:"missing"`
			Offline   map[string]string   `json:"offline"`
			Error     *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &page); err != nil {
			return l, fmt.Errorf("CONSUMER.LIST offset %d: %w", offset, err)
		}
		if page.Error != nil {
			return l, fmt.Errorf("CONSUMER.LIST offset %d: %w", offset, page.Error)
		}
		l.Pages++
		l.Total = page.Total
		for _, raw := range page.Consumers {
			if name := jszKillName(raw); name != "" && !slices.Contains(page.Missing, name) && page.Offline[name] == "" {
				l.infos[name] = raw
			}
		}
		l.Missing = append(l.Missing, page.Missing...)
		maps.Copy(l.Offline, page.Offline)
		if offset+natsserver.JSApiListLimit >= page.Total {
			break
		}
	}
	for _, name := range slices.Concat(l.Missing, slices.Collect(maps.Keys(l.Offline))) {
		request, cancel := context.WithTimeout(ctx, RequestTimeout)
		msg, err := conn.RequestWithContext(request, consumerAPI("INFO", name), nil)
		cancel()
		if err != nil {
			return l, fmt.Errorf("CONSUMER.INFO %s: %w", name, err)
		}
		var answer struct {
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			return l, fmt.Errorf("CONSUMER.INFO %s: %w", name, err)
		}
		if answer.Error != nil {
			return l, fmt.Errorf("CONSUMER.INFO %s: %w", name, answer.Error)
		}
		l.infos[name] = msg.Data
		l.Direct++
	}
	l.Infos = len(l.infos)
	for _, raw := range l.infos {
		if jszKillLeaderOf(raw) == "" {
			l.Leaderless++
		}
	}
	return l, nil
}

// jszKillFlat is a consumer's info as the sample keeps it, decoded into jetstream.ConsumerInfo and
// encoded again, flattened to one value per leaf. A peer of cluster.replicas is keyed by its name,
// since each server lists the members of the group other than the leader it knows.
func jszKillFlat(raw json.RawMessage) (map[string]any, error) {
	var info jetstream.ConsumerInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	kept, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(kept))
	decoder.UseNumber()
	var tree map[string]any
	if err := decoder.Decode(&tree); err != nil {
		return nil, err
	}
	flat := map[string]any{}
	jszKillFlatten("", tree, flat)
	return flat, nil
}

func jszKillFlatten(path string, value any, flat map[string]any) {
	join := func(key string) string {
		if path == "" {
			return key
		}
		return path + "." + key
	}
	switch value := value.(type) {
	case map[string]any:
		if len(value) == 0 {
			flat[path] = "{}"
		}
		for key, child := range value {
			jszKillFlatten(join(key), child, flat)
		}
	case []any:
		if len(value) == 0 {
			flat[path] = "[]"
		}
		for i, child := range value {
			key := fmt.Sprintf("%s[%d]", path, i)
			if peer, ok := child.(map[string]any); ok && path == "cluster.replicas" {
				key = fmt.Sprintf("%s[%v]", path, peer["name"])
			}
			jszKillFlatten(key, child, flat)
		}
	default:
		flat[path] = value
	}
}

// jszKillClass sorts a path into the values that move with time or pull activity, the group's
// cluster view, and the rest, which no outage should change.
func jszKillClass(path string) string {
	switch {
	case strings.HasPrefix(path, "delivered."), strings.HasPrefix(path, "ack_floor."), strings.HasPrefix(path, "num_"), path == "ts":
		return "moving"
	case strings.HasPrefix(path, "cluster."):
		return "cluster"
	}
	return "static"
}

// jszKillDiff is leader minus follower, in the unit of the value: a count, or milliseconds for a
// time; false where either is not a number or a time.
func jszKillDiff(leader, follower any) (float64, bool) {
	ln, lok := leader.(json.Number)
	fn, fok := follower.(json.Number)
	if lok && fok {
		l, lerr := ln.Float64()
		f, ferr := fn.Float64()
		return l - f, lerr == nil && ferr == nil
	}
	ls, lok := leader.(string)
	fs, fok := follower.(string)
	if !lok || !fok {
		return 0, false
	}
	lt, lerr := time.Parse(time.RFC3339Nano, ls)
	ft, ferr := time.Parse(time.RFC3339Nano, fs)
	return jszKillMs(lt.Sub(ft)), lerr == nil && ferr == nil
}

// jszKillRange is the least and greatest of the counts a field gave where follower and leader
// differed; it stays empty for a field that is no count.
type jszKillRange struct {
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
}

func (r *jszKillRange) add(value any) {
	n, ok := value.(json.Number)
	if !ok {
		return
	}
	v, err := n.Float64()
	if err != nil {
		return
	}
	if r.Min == nil || v < *r.Min {
		r.Min = &v
	}
	if r.Max == nil || v > *r.Max {
		r.Max = &v
	}
}

type jszKillFieldStat struct {
	Path     string         `json:"path"`
	Class    string         `json:"class"`
	Compared int            `json:"compared"`
	Lacks    int            `json:"follower_lacks"`
	Extra    int            `json:"follower_only"`
	Differs  int            `json:"differs"`
	DiffMin  *float64       `json:"leader_minus_follower_min,omitempty"`
	DiffMax  *float64       `json:"leader_minus_follower_max,omitempty"`
	Follower jszKillRange   `json:"follower_values_where_differing"`
	Leader   jszKillRange   `json:"leader_values_where_differing"`
	ByGroup  map[string]int `json:"not_equal_by_group,omitempty"`
	Examples []string       `json:"examples,omitempty"`
}

func (s *jszKillFieldStat) differ(group, example string) {
	if s.ByGroup == nil {
		s.ByGroup = map[string]int{}
	}
	s.ByGroup[group]++
	if len(s.Examples) < 3 {
		s.Examples = append(s.Examples, example)
	}
}

type jszKillComparison struct {
	Phase        string   `json:"phase"`
	Consumers    int      `json:"consumers"`
	Compared     int      `json:"compared"`
	NoSnapshot   int      `json:"named_by_no_follower_snapshot"`
	FromServer   []string `json:"follower_snapshots_from"`
	PathsEqual   []string `json:"paths_equal_everywhere"`
	StaticUnlike []string `json:"static_paths_lacking_or_differing"`
	stats        []*jszKillFieldStat
}

// jszKillCompare compares, for each consumer of leaders (each info as its leader answered it), the
// snapshot of the member that is not its leader, a follower, field by field as the sample keeps
// them. groupOf names the consumer's group for the breakdown.
func jszKillCompare(t *testing.T, phase string, snapshots map[string]map[string]json.RawMessage, leaders map[string]json.RawMessage, members []string, groupOf func(string) string) jszKillComparison {
	t.Helper()
	c := jszKillComparison{Phase: phase, Consumers: len(leaders), FromServer: slices.Sorted(maps.Keys(snapshots))}
	stats := map[string]*jszKillFieldStat{}
	stat := func(path string) *jszKillFieldStat {
		s := stats[path]
		if s == nil {
			s = &jszKillFieldStat{Path: path, Class: jszKillClass(path)}
			stats[path] = s
		}
		return s
	}
	for _, name := range slices.Sorted(maps.Keys(leaders)) {
		leader := jszKillLeaderOf(leaders[name])
		follower := ""
		for _, member := range members {
			if member != leader && snapshots[member][name] != nil {
				follower = member
				break
			}
		}
		if follower == "" {
			c.NoSnapshot++
			continue
		}
		l, err := jszKillFlat(leaders[name])
		if err != nil {
			t.Fatalf("%s: decode the leader's info of %s: %v", phase, name, err)
		}
		f, err := jszKillFlat(snapshots[follower][name])
		if err != nil {
			t.Fatalf("%s: decode %s's /jsz entry of %s: %v", phase, follower, name, err)
		}
		c.Compared++
		group := groupOf(name)
		for path, lv := range l {
			s := stat(path)
			s.Compared++
			fv, ok := f[path]
			if !ok {
				s.Lacks++
				s.differ(group, fmt.Sprintf("%s: %s lacks it, leader %s gives %v", name, follower, leader, lv))
				continue
			}
			if fmt.Sprint(fv) == fmt.Sprint(lv) {
				continue
			}
			s.Differs++
			s.Follower.add(fv)
			s.Leader.add(lv)
			if d, ok := jszKillDiff(lv, fv); ok {
				if s.DiffMin == nil || d < *s.DiffMin {
					s.DiffMin = &d
				}
				if s.DiffMax == nil || d > *s.DiffMax {
					s.DiffMax = &d
				}
			}
			s.differ(group, fmt.Sprintf("%s: %s gives %v, leader %s gives %v", name, follower, fv, leader, lv))
		}
		for path, fv := range f {
			if _, ok := l[path]; !ok {
				s := stat(path)
				s.Extra++
				s.differ(group, fmt.Sprintf("%s: only %s gives it, %v", name, follower, fv))
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(stats)) {
		s := stats[path]
		if s.Lacks == 0 && s.Extra == 0 && s.Differs == 0 {
			c.PathsEqual = append(c.PathsEqual, path)
			continue
		}
		if s.Class == "static" {
			c.StaticUnlike = append(c.StaticUnlike, path)
		}
		c.stats = append(c.stats, s)
	}
	return c
}

func (c jszKillComparison) log(t *testing.T) {
	t.Helper()
	jszKillLog(t, "field-summary", c)
	for _, s := range c.stats {
		jszKillLog(t, "field", map[string]any{"phase": c.Phase, "stat": s})
	}
}

type jszKillPublish struct {
	At  time.Time
	Err string
}

// jszKillPublishSteadily publishes onto subjects in turn every jszKillPublishEvery until the func it
// returns runs, which answers each publish's start and error.
func jszKillPublishSteadily(ctx context.Context, js jetstream.JetStream, subjects []string) func() []jszKillPublish {
	done, finished := make(chan struct{}), make(chan []jszKillPublish, 1)
	go func() {
		var out []jszKillPublish
		defer func() { finished <- out }()
		ticker := time.NewTicker(jszKillPublishEvery)
		defer ticker.Stop()
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			publish, cancel := context.WithTimeout(ctx, 2*time.Second)
			at := time.Now()
			_, err := js.Publish(publish, subjects[i%len(subjects)], []byte("jsz kill diagnostic"))
			cancel()
			p := jszKillPublish{At: at}
			if err != nil {
				p.Err = err.Error()
			}
			out = append(out, p)
		}
	}()
	return sync.OnceValue(func() []jszKillPublish {
		close(done)
		return <-finished
	})
}

// jszKillDeliver stores messages frames for session and has its consumer deliver each, acking
// the first acks of them.
func jszKillDeliver(ctx context.Context, js jetstream.JetStream, conn *nats.Conn, session string, messages, acks int) error {
	for i := range messages {
		if _, err := js.Publish(ctx, contracts.LegacyAgentSubject(session), fmt.Appendf(nil, "frame %d of %s", i, session)); err != nil {
			return fmt.Errorf("publish for %s: %w", session, err)
		}
	}
	name, _ := SessionConsumerName(session)
	for i := range messages {
		request, cancel := context.WithTimeout(ctx, RequestTimeout)
		msg, err := conn.RequestWithContext(request, consumerAPI("MSG.NEXT", name), []byte(`{"batch":1,"expires":5000000000}`))
		cancel()
		if err != nil {
			return fmt.Errorf("pull %s: %w", name, err)
		}
		if status := msg.Header.Get("Status"); status != "" || !strings.HasPrefix(msg.Reply, "$JS.ACK.") {
			return fmt.Errorf("pull %s answered status %q, reply %q, want a frame", name, status, msg.Reply)
		}
		if i >= acks {
			continue
		}
		request, cancel = context.WithTimeout(ctx, RequestTimeout)
		_, err = conn.RequestWithContext(request, msg.Reply, []byte("+ACK"))
		cancel()
		if err != nil {
			return fmt.Errorf("ack %s's frame: %w", name, err)
		}
	}
	return nil
}

// jszKillNATSServer is member's running nats-server, which testnats keeps unexported
// (Server.srv): only the server itself can stop its Raft groups, which a kill needs.
func jszKillNATSServer(t *testing.T, member *testnats.Server) *natsserver.Server {
	t.Helper()
	field := reflect.ValueOf(member).Elem().FieldByName("srv")
	if !field.IsValid() || field.Type() != reflect.TypeFor[*natsserver.Server]() {
		t.Fatalf("testnats.Server holds no srv *natsserver.Server to stop %s's Raft groups through", member.Name())
	}
	srv := *(**natsserver.Server)(unsafe.Pointer(field.UnsafeAddr()))
	if srv == nil {
		t.Fatalf("%s is not running", member.Name())
	}
	return srv
}

// jszKillRaftNodes is every Raft group srv runs, the meta group's, the stream's and each
// consumer's (nats-server v2.15.1 Server.raftNodes under rnMu).
func jszKillRaftNodes(t *testing.T, srv *natsserver.Server) []natsserver.RaftNode {
	t.Helper()
	v := reflect.ValueOf(srv).Elem()
	mu, nodes := v.FieldByName("rnMu"), v.FieldByName("raftNodes")
	if !mu.IsValid() || mu.Type() != reflect.TypeFor[sync.RWMutex]() || !nodes.IsValid() || nodes.Type() != reflect.TypeFor[map[string]natsserver.RaftNode]() {
		t.Fatalf("nats-server %s's Server holds no rnMu and raftNodes to stop its Raft groups through", natsserver.VERSION)
	}
	lock := (*sync.RWMutex)(unsafe.Pointer(mu.UnsafeAddr()))
	lock.RLock()
	defer lock.RUnlock()
	return slices.Collect(maps.Values(*(*map[string]natsserver.RaftNode)(unsafe.Pointer(nodes.UnsafeAddr()))))
}

func jszKillRSS() int64 {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return kb << 10
		}
	}
	return 0
}

// jszKillWatchMemory ends ctx once the test process holds more than jszKillRSSLimit, so a population
// too large for a shared machine stops the run, and answers the peak it read.
func jszKillWatchMemory(ctx context.Context, cancel context.CancelCauseFunc) func() int64 {
	var peak atomic.Int64
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			rss := jszKillRSS()
			if rss > peak.Load() {
				peak.Store(rss)
			}
			if rss > jszKillRSSLimit {
				cancel(fmt.Errorf("the test process holds %d MiB, past the %d MiB this diagnostic allows itself", rss>>20, jszKillRSSLimit>>20))
				return
			}
		}
	}()
	return peak.Load
}

type jszKillLeaderElected struct {
	Consumer string    `json:"consumer,omitempty"`
	Leader   string    `json:"leader"`
	At       time.Time `json:"at"`
}

// The diagnostic of whether the two surviving members of a three-server cluster name every
// session consumer in their own /jsz, paged as the load harness pages it, while a killed member's
// meta, stream and consumer leaderships are elected again. It runs only by hand, with
// ENVOY_JSZ_KILL_DIAG_CONSUMERS set to the population (and ENVOY_JSZ_KILL_DIAG_EVERY_SECOND set
// for rounds that overlap), and logs DIAG lines; it fails only where a control does not hold.
//
// The kill stops every Raft group of the member that holds both the meta and the stream leadership,
// and then shuts the member down. A plain shutdown first hands each group it leads to a follower
// (nats-server's Server.Shutdown, stepdownRaftNodes, an EntryLeaderTransfer), which a killed
// process never sends; a stopped group sends nothing, so the survivors elect each leader only once
// its election timeout passes, as they did after the process kill this diagnostic stands in for.
func TestJszOfTheSurvivorsOfAServerKill(t *testing.T) {
	// Not parallel: it times each /jsz read against RequestTimeout on a cluster of its own whose thousands of replicated consumers elect leaders after a kill, which tests running beside it would slow.
	setting := os.Getenv(jszKillDiagEnv)
	if setting == "" {
		t.Skip(jszKillDiagEnv + " gives no consumer count: this diagnostic runs only by hand")
	}
	population, err := strconv.Atoi(setting)
	if err != nil || population <= jszKillAcked+jszKillWaiting {
		t.Fatalf("%s=%q: want a consumer count above %d", jszKillDiagEnv, setting, jszKillAcked+jszKillWaiting)
	}
	everySecond := os.Getenv(jszKillEverySecondEnv) != ""
	guard, stopGuard := context.WithTimeout(context.Background(), jszKillGuard)
	defer stopGuard()
	ctx, cancel := context.WithCancelCause(guard)
	defer cancel(nil)
	peakRSS := jszKillWatchMemory(ctx, cancel)
	alive := func(phase string) {
		t.Helper()
		if ctx.Err() != nil {
			t.Fatalf("%s: %v (peak RSS %d MiB)", phase, context.Cause(ctx), peakRSS()>>20)
		}
	}
	began := time.Now()

	cluster := testnats.StartCluster(t, 3)
	startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	setup := testnats.Connect(t, cluster.URL())
	t.Cleanup(setup.Close)
	legacy, err := setup.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if info := testnats.AwaitSettledStream(t, legacy, Stream); info.Config.Replicas != 3 {
		t.Fatalf("the stream holds %d copies, want 3", info.Config.Replicas)
	}
	killed := cluster.MetaLeader()
	if killed < 0 {
		t.Fatal("no member leads the meta group")
	}
	cluster.MoveStreamLeader(t, Stream, killed)
	killedName := cluster.Name(killed)
	var survivors []jszKillMember
	var survivorURLs, survivorNames []string
	var all []jszKillMember
	for i, server := range cluster.Servers {
		member := jszKillMember{Name: server.Name(), Base: server.MonitorURL()}
		all = append(all, member)
		if i != killed {
			survivors = append(survivors, member)
			survivorURLs = append(survivorURLs, server.URL())
			survivorNames = append(survivorNames, member.Name)
		}
	}
	work := testnats.Connect(t, strings.Join(survivorURLs, ","))
	t.Cleanup(work.Close)
	js, err := jetstream.New(work)
	if err != nil {
		t.Fatalf("open JetStream on the survivors: %v", err)
	}

	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	sessions := make([]string, population)
	names := make([]string, population)
	group := map[string]string{}
	for i := range sessions {
		sessions[i] = fmt.Sprintf("jszkill-%05d", i)
		names[i] = fixedName(t, sessions[i])
		switch {
		case i < jszKillAcked:
			group[names[i]] = "acked-and-unacked"
		case i < jszKillAcked+jszKillWaiting:
			group[names[i]] = "waiting-pull"
		default:
			group[names[i]] = "idle"
		}
	}
	creating := time.Now()
	queue := make(chan string)
	failed := make(chan error, 1)
	var created atomic.Int64
	var creators sync.WaitGroup
	for range 8 {
		creators.Go(func() {
			for session := range queue {
				if _, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
					select {
					case failed <- fmt.Errorf("ensure %s: %w", session, err):
					default:
					}
					continue
				}
				if n := created.Add(1); n%250 == 0 {
					t.Logf("DIAG progress {\"created\":%d,\"elapsed_ms\":%.0f,\"rss_mib\":%d}", n, jszKillMs(time.Since(creating)), jszKillRSS()>>20)
				}
			}
		})
	}
	for _, session := range sessions {
		select {
		case queue <- session:
		case <-ctx.Done():
		}
	}
	close(queue)
	creators.Wait()
	alive("create the session consumers")
	select {
	case err := <-failed:
		t.Fatal(err)
	default:
	}
	info, err := consumers.Info(ctx, sessions[0])
	if err != nil {
		t.Fatalf("info of %s: %v", sessions[0], err)
	}
	if info.Cluster == nil || len(info.Cluster.Replicas) != 2 {
		t.Fatalf("consumer %s's cluster is %+v, want three copies", info.Name, info.Cluster)
	}
	jszKillLog(t, "population", map[string]any{"consumers": population, "create_ms": jszKillMs(time.Since(creating)), "rss_mib": jszKillRSS() >> 20,
		"config": info.Config, "groups": map[string]int{"acked-and-unacked": jszKillAcked, "waiting-pull": jszKillWaiting, "idle": population - jszKillAcked - jszKillWaiting}})

	for i, session := range sessions[:jszKillAcked+jszKillWaiting] {
		messages, acks := 2, 1
		if i >= jszKillAcked {
			messages = 1
		}
		if err := jszKillDeliver(ctx, js, work, session, messages, acks); err != nil {
			t.Fatal(err)
		}
	}
	waiting, err := work.SubscribeSync("_INBOX.jszkill.waiting.>")
	if err != nil {
		t.Fatalf("subscribe the waiting pulls' inbox: %v", err)
	}
	t.Cleanup(func() { _ = waiting.Unsubscribe() })
	for i, name := range names[jszKillAcked : jszKillAcked+jszKillWaiting] {
		if err := work.PublishRequest(consumerAPI("MSG.NEXT", name), fmt.Sprintf("_INBOX.jszkill.waiting.%d", i), []byte(`{"batch":1,"expires":600000000000}`)); err != nil {
			t.Fatalf("send %s's waiting pull: %v", name, err)
		}
	}
	if err := work.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the waiting pulls: %v", err)
	}

	var advisoriesMu sync.Mutex
	var consumerElected, streamElected []jszKillLeaderElected
	consumerAdvisories, err := work.Subscribe(natsserver.JSAdvisoryConsumerLeaderElectedPre+"."+Stream+".>", func(m *nats.Msg) {
		var adv natsserver.JSConsumerLeaderElectedAdvisory
		_ = json.Unmarshal(m.Data, &adv)
		advisoriesMu.Lock()
		consumerElected = append(consumerElected, jszKillLeaderElected{Consumer: adv.Consumer, Leader: adv.Leader, At: adv.Time})
		advisoriesMu.Unlock()
	})
	if err != nil {
		t.Fatalf("subscribe the consumer leader advisories: %v", err)
	}
	t.Cleanup(func() { _ = consumerAdvisories.Unsubscribe() })
	streamAdvisories, err := work.Subscribe(natsserver.JSAdvisoryStreamLeaderElectedPre+"."+Stream, func(m *nats.Msg) {
		var adv natsserver.JSStreamLeaderElectedAdvisory
		_ = json.Unmarshal(m.Data, &adv)
		advisoriesMu.Lock()
		streamElected = append(streamElected, jszKillLeaderElected{Leader: adv.Leader, At: adv.Time})
		advisoriesMu.Unlock()
	})
	if err != nil {
		t.Fatalf("subscribe the stream leader advisories: %v", err)
	}
	t.Cleanup(func() { _ = streamAdvisories.Unsubscribe() })

	var idle []string
	for _, session := range sessions[jszKillAcked+jszKillWaiting:] {
		idle = append(idle, contracts.LegacyAgentSubject(session))
	}
	stopPublishing := jszKillPublishSteadily(ctx, js, idle)
	defer stopPublishing()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	d := &jszKillDiag{client: &http.Client{Transport: transport}, population: names}

	// The consumers just made and pulled can still be electing; the control and the record of who
	// led what before the kill start once all three members agree on every consumer's leader.
	settling := time.Now()
	for attempt := 0; ; attempt++ {
		alive("every consumer's leader to settle before the control")
		if d.tick(ctx, "settle", attempt, all, "", settling, false).AllLed {
			jszKillLog(t, "settled", map[string]any{"after_ms": jszKillMs(time.Since(settling)), "reads_of_each_member": attempt + 1})
			break
		}
		time.Sleep(500 * time.Millisecond)
	}

	controlBegan := time.Now()
	var lastControl *jszKillTick
	controlHolds := true
	for second := range jszKillControlFor {
		if wait := time.Until(controlBegan.Add(time.Duration(second) * time.Second)); wait > 0 {
			time.Sleep(wait)
		}
		alive("the control reads")
		tk := d.tick(ctx, "control", second, all, "", controlBegan, second == jszKillControlFor-1)
		for _, r := range tk.reads {
			jszKillLog(t, "read", r)
			if !r.Answered || r.Named != population || r.Lacking != 0 {
				controlHolds = false
				t.Errorf("control read of %s at second %d: answered %v (%s) in %.1f ms, named %d, lacking fields %d; want all %d named with every kept field",
					r.Server, second, r.Answered, r.Err, r.TookMs, r.Named, r.Lacking, population)
			}
		}
		jszKillLog(t, "tick", tk)
		lastControl = tk
	}
	controlList, err := jszKillListConsumers(ctx, work)
	if err != nil {
		t.Fatalf("the control's consumer list: %v", err)
	}
	jszKillLog(t, "list", map[string]any{"phase": "control", "list": controlList})
	leaderBefore := map[string]string{}
	maps.Copy(leaderBefore, lastControl.reads[killed].leaders)
	groupOf := func(name string) string {
		if leaderBefore[name] == killedName {
			return group[name] + "/led-by-killed"
		}
		return group[name] + "/led-by-survivor"
	}
	controlSnapshots := map[string]map[string]json.RawMessage{}
	for _, r := range lastControl.reads {
		controlSnapshots[r.Server] = r.entries
	}
	memberNames := []string{all[0].Name, all[1].Name, all[2].Name}
	jszKillCompare(t, "control", controlSnapshots, controlList.infos, memberNames, groupOf).log(t)
	pulled := map[string]map[string]int{}
	for name, raw := range controlList.infos {
		var info jetstream.ConsumerInfo
		if err := json.Unmarshal(raw, &info); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		g := group[name]
		if pulled[g] == nil {
			pulled[g] = map[string]int{}
		}
		pulled[g][fmt.Sprintf("delivered %d, ack floor %d, ack pending %d, waiting %d", info.Delivered.Consumer, info.AckFloor.Consumer, info.NumAckPending, info.NumWaiting)]++
	}
	ledByKilled := 0
	for _, leader := range leaderBefore {
		if leader == killedName {
			ledByKilled++
		}
	}

	stream, err := js.Stream(ctx, Stream)
	if err != nil {
		t.Fatalf("stream info before the kill: %v", err)
	}
	if meta, leader := cluster.MetaLeader(), stream.CachedInfo().Cluster.Leader; meta != killed || leader != killedName {
		t.Fatalf("before the kill the meta leader is member %d and the stream leader %q, want both %s", meta, leader, killedName)
	}
	jszKillLog(t, "before-kill", map[string]any{"server_version": work.ConnectedServerVersion(), "killed": killedName, "survivors": survivorNames,
		"consumers_led_by_killed": ledByKilled, "group_states": pulled, "setup_ms": jszKillMs(time.Since(began)), "rss_mib": jszKillRSS() >> 20,
		"rounds_every_second_while_running": everySecond})

	logFrom := map[string]int{}
	for _, i := range []int{0, 1, 2} {
		if i != killed {
			logFrom[cluster.Name(i)] = len(cluster.Servers[i].Log())
		}
	}
	srv := jszKillNATSServer(t, cluster.Servers[killed])
	nodes := jszKillRaftNodes(t, srv)
	killAt := time.Now()
	for _, node := range nodes {
		node.Stop()
	}
	stopped := make(chan time.Time, 1)
	go func() {
		cluster.Servers[killed].Stop(t)
		stopped <- time.Now()
	}()
	metaElected := make(chan jszKillLeaderElected, 1)
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if i := cluster.MetaLeader(); i >= 0 && i != killed {
				metaElected <- jszKillLeaderElected{Leader: cluster.Name(i), At: time.Now()}
				return
			}
		}
	}()

	results := make(chan *jszKillTick, 512)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	launched, inflight, allLedAt := 0, 0, -1
	var order []int
	launch := func(second int) {
		launched++
		inflight++
		order = append(order, second)
		go func() { results <- d.tick(ctx, "kill", second, survivors, killedName, killAt, true) }()
	}
	pending := map[int]*jszKillTick{}
	var ticks []*jszKillTick
	first, last := map[string]map[string]json.RawMessage{}, map[string]map[string]json.RawMessage{}
	firstAt, lastAt := map[string]int{}, map[string]int{}
	var metaSeenAt, streamSeenAt *jszKillRead
	launch(0)
	launching := true
	for launching || inflight > 0 {
		select {
		case at := <-ticker.C:
			if !launching || (!everySecond && inflight > 0) {
				continue
			}
			second := int(at.Sub(killAt).Round(time.Second) / time.Second)
			if (allLedAt >= 0 && second > jszKillMinWatch) || second > jszKillMaxWatch {
				launching = false
				continue
			}
			launch(second)
		case tk := <-results:
			inflight--
			pending[tk.Second] = tk
			for len(order) > 0 && pending[order[0]] != nil {
				tk := pending[order[0]]
				delete(pending, order[0])
				order = order[1:]
				ticks = append(ticks, tk)
				outage := allLedAt < 0 && !tk.AllLed
				for _, r := range tk.reads {
					jszKillLog(t, "read", r)
					if r.Answered && metaSeenAt == nil && r.MetaLeader != "" && r.MetaLeader != killedName {
						metaSeenAt = r
					}
					if r.Answered && streamSeenAt == nil && r.StreamLeader != "" && r.StreamLeader != killedName {
						streamSeenAt = r
					}
					if !outage || !r.Answered {
						continue
					}
					if first[r.Server] == nil && r.Second >= jszKillFirstSnapshot {
						first[r.Server], firstAt[r.Server] = r.entries, r.Second
					}
					last[r.Server], lastAt[r.Server] = r.entries, r.Second
				}
				for _, r := range tk.reads {
					r.entries = nil
				}
				if tk.AllLed && allLedAt < 0 {
					allLedAt = tk.Second
				}
				jszKillLog(t, "tick", tk)
			}
		case <-ctx.Done():
			alive(fmt.Sprintf("the reads after the kill, %d launched", launched))
		}
	}
	watched := time.Since(killAt)
	publishes := stopPublishing()

	var killedStoppedMs any = "not within the guard"
	select {
	case at := <-stopped:
		killedStoppedMs = jszKillMs(at.Sub(killAt))
	case <-ctx.Done():
	}
	var meta any = "none within the guard"
	select {
	case m := <-metaElected:
		meta = map[string]any{"leader": m.Leader, "after_kill_ms": jszKillMs(m.At.Sub(killAt))}
	default:
	}

	recovered, err := jszKillListConsumers(ctx, work)
	if err != nil {
		t.Fatalf("the consumer list after recovery: %v", err)
	}
	jszKillLog(t, "list", map[string]any{"phase": "after-recovery", "list": recovered})

	seconds := func(at map[string]int) string {
		var parts []string
		for _, server := range slices.Sorted(maps.Keys(at)) {
			parts = append(parts, fmt.Sprintf("%s second %d", server, at[server]))
		}
		return strings.Join(parts, ", ")
	}
	firstCompare := jszKillCompare(t, "outage-first ("+seconds(firstAt)+")", first, recovered.infos, survivorNames, groupOf)
	firstCompare.log(t)
	lastCompare := jszKillCompare(t, "outage-last ("+seconds(lastAt)+")", last, recovered.infos, survivorNames, groupOf)
	lastCompare.log(t)

	advisoriesMu.Lock()
	var elected []jszKillLeaderElected
	for _, adv := range consumerElected {
		if adv.At.After(killAt) {
			elected = append(elected, adv)
		}
	}
	var streamAfter []jszKillLeaderElected
	for _, adv := range streamElected {
		if adv.At.After(killAt) {
			streamAfter = append(streamAfter, adv)
		}
	}
	advisoriesMu.Unlock()
	electedBySecond := map[int]int{}
	reelected := map[string]bool{}
	var lastElected time.Time
	for _, adv := range elected {
		electedBySecond[int(adv.At.Sub(killAt)/time.Second)]++
		reelected[adv.Consumer] = true
		if adv.At.After(lastElected) {
			lastElected = adv.At
		}
	}
	reelectedNotLedByKilled := 0
	for name := range reelected {
		if leaderBefore[name] != killedName {
			reelectedNotLedByKilled++
		}
	}
	leaders := map[string]any{
		"meta_leader_polled":                  meta,
		"killed_member_shut_down_after_ms":    killedStoppedMs,
		"consumers_led_by_killed":             ledByKilled,
		"consumer_leader_elected_advisories":  len(elected),
		"consumers_elected_again":             len(reelected),
		"elected_again_not_led_by_killed":     reelectedNotLedByKilled,
		"consumer_leaders_elected_per_second": electedBySecond,
		"all_led_first_second":                allLedAt,
		"watched_ms":                          jszKillMs(watched),
		"stream_leader_elected_advisories":    streamAfter,
	}
	if !lastElected.IsZero() {
		leaders["last_consumer_leader_elected_after_kill_ms"] = jszKillMs(lastElected.Sub(killAt))
	}
	for _, adv := range streamAfter {
		leaders["stream_leader_elected_after_kill_ms"] = jszKillMs(adv.At.Sub(killAt))
		break
	}
	if metaSeenAt != nil {
		leaders["meta_leader_first_named_by_jsz"] = map[string]any{"server": metaSeenAt.Server, "second": metaSeenAt.Second, "leader": metaSeenAt.MetaLeader}
	}
	if streamSeenAt != nil {
		leaders["stream_leader_first_named_by_jsz"] = map[string]any{"server": streamSeenAt.Server, "second": streamSeenAt.Second, "leader": streamSeenAt.StreamLeader}
	}
	jszKillLog(t, "leaders", leaders)

	type publishSecond struct {
		Second int    `json:"second"`
		Stored int    `json:"stored"`
		Failed int    `json:"failed"`
		Error  string `json:"first_error,omitempty"`
	}
	bySecond := map[int]*publishSecond{}
	var firstStored, lastStoredBefore time.Time
	for _, p := range publishes {
		if p.At.Before(killAt) {
			if p.Err == "" {
				lastStoredBefore = p.At
			}
			continue
		}
		second := int(p.At.Sub(killAt) / time.Second)
		s := bySecond[second]
		if s == nil {
			s = &publishSecond{Second: second}
			bySecond[second] = s
		}
		if p.Err != "" {
			s.Failed++
			if s.Error == "" {
				s.Error = p.Err
			}
			continue
		}
		s.Stored++
		if firstStored.IsZero() && second > 0 {
			firstStored = p.At
		}
	}
	var publishSeconds []*publishSecond
	for _, second := range slices.Sorted(maps.Keys(bySecond)) {
		publishSeconds = append(publishSeconds, bySecond[second])
	}
	publishFacts := map[string]any{"publishes": len(publishes), "after_kill": publishSeconds}
	if !lastStoredBefore.IsZero() {
		publishFacts["last_stored_before_kill_ms"] = jszKillMs(lastStoredBefore.Sub(killAt))
	}
	if !firstStored.IsZero() {
		publishFacts["first_stored_after_first_second_ms"] = jszKillMs(firstStored.Sub(killAt))
	}
	jszKillLog(t, "publishes", publishFacts)

	for _, name := range survivorNames {
		text := cluster.Servers[cluster.Member(name)].Log()[logFrom[name]:]
		counts := map[string]int{}
		shown := 0
		for line := range strings.SplitSeq(text, "\n") {
			level, _, _ := strings.Cut(line, " ")
			if level != "[WRN]" && level != "[ERR]" {
				continue
			}
			counts[level]++
			if shown < 40 {
				shown++
				jszKillLog(t, "server-log", map[string]any{"server": name, "line": line})
			}
		}
		jszKillLog(t, "server-log-counts", map[string]any{"server": name, "counts": counts})
	}

	var unanswered []map[string]any
	var notTogether, notEach []int
	maxTook, lacking := 0.0, 0
	for _, tk := range ticks {
		if !tk.Together {
			notTogether = append(notTogether, tk.Second)
		}
		if !tk.Each {
			notEach = append(notEach, tk.Second)
		}
		for _, r := range tk.reads {
			maxTook = max(maxTook, r.TookMs)
			if r.Lacking > 0 {
				lacking++
			}
			if !r.Answered {
				unanswered = append(unanswered, map[string]any{"server": r.Server, "second": r.Second, "took_ms": r.TookMs, "error": r.Err})
			}
		}
	}
	jszKillLog(t, "verdict", map[string]any{
		"control_holds":                 controlHolds,
		"ticks":                         len(ticks),
		"reads":                         2 * len(ticks),
		"reads_unanswered":              unanswered,
		"read_max_took_ms":              maxTook,
		"seconds_not_together_complete": notTogether,
		"seconds_not_each_complete":     notEach,
		"reads_with_an_entry_lacking_a_kept_field": lacking,
		"outage_first_static_paths_unlike":         firstCompare.StaticUnlike,
		"outage_last_static_paths_unlike":          lastCompare.StaticUnlike,
		"recovered_infos":                          recovered.Infos,
		"recovered_infos_without_leader":           recovered.Leaderless,
		"peak_rss_mib":                             peakRSS() >> 20,
	})
	if recovered.Infos != population || recovered.Leaderless != 0 {
		t.Errorf("after recovery the consumer list holds %d infos, %d without a leader; want all %d led", recovered.Infos, recovered.Leaderless, population)
	}
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		t.Errorf("the run reached its guard of %s", jszKillGuard)
	}
}
