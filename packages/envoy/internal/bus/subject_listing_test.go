package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// listingRig is one stream of the in-process cluster, its keys written and deleted by writer, and a
// client whose every request crosses proxy, where the test rewrites the stream's STREAM.INFO
// answers.
type listingRig struct {
	stream string
	writer nats.JetStreamContext
	proxy  *testnats.Proxy
	client *Client
}

// startListingRig makes stream, three copies under listing.<stream>.>, holding one message on each
// of keys, and a client on member 0 through a proxy.
func startListingRig(t *testing.T, cluster *testnats.Cluster, stream string, keys ...string) *listingRig {
	t.Helper()
	cluster.CreateStream(t, nats.StreamConfig{Name: stream, Subjects: []string{"listing." + stream + ".>"}, Storage: nats.FileStorage, Replicas: 3})
	writer := cluster.MemberJetStream(t, 0)
	testnats.AwaitSettledStream(t, writer, stream)
	r := &listingRig{stream: stream, writer: writer, proxy: testnats.StartProxy(t, cluster.Servers[0].URL())}
	for _, key := range keys {
		r.put(t, key)
	}
	conn := testnats.Connect(t, r.proxy.URL())
	t.Cleanup(conn.Close)
	r.client = &Client{Conn: conn}
	return r
}

func (r *listingRig) subject(key string) string { return "listing." + r.stream + "." + key }

func (r *listingRig) filter() string { return "listing." + r.stream + ".>" }

// put stores one message on key and answers its sequence.
func (r *listingRig) put(t *testing.T, key string) uint64 {
	t.Helper()
	ack, err := r.writer.Publish(r.subject(key), []byte(key))
	if err != nil {
		t.Fatalf("store %s: %v", key, err)
	}
	return ack.Sequence
}

// infoAnswer is one STREAM.INFO answer as the proxy passes it, decoded so a rewrite can change its
// paging, its state and its cluster.
type infoAnswer map[string]any

func decodeInfo(t *testing.T, data []byte) infoAnswer {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var answer infoAnswer
	if err := decoder.Decode(&answer); err != nil {
		t.Errorf("decode a STREAM.INFO answer: %v", err)
	}
	return answer
}

func (a infoAnswer) encode(t *testing.T) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any(a))
	if err != nil {
		t.Errorf("encode a STREAM.INFO answer: %v", err)
	}
	return data
}

func (a infoAnswer) state() map[string]any {
	state, _ := a["state"].(map[string]any)
	return state
}

// subjects are the answer's subjects under its filter, sorted, none for a read with no filter.
func (a infoAnswer) subjects() []string {
	listed, _ := a.state()["subjects"].(map[string]any)
	return slices.Sorted(maps.Keys(listed))
}

func (a infoAnswer) number(t *testing.T, of map[string]any, name string) uint64 {
	t.Helper()
	n, err := strconv.ParseUint(string(of[name].(json.Number)), 10, 64)
	if err != nil {
		t.Errorf("read %s of a STREAM.INFO answer: %v", name, err)
	}
	return n
}

// keep leaves only keep of the answer's subjects listed.
func (a infoAnswer) keep(keep ...string) {
	listed := a.state()["subjects"].(map[string]any)
	for subject := range listed {
		if !slices.Contains(keep, subject) {
			delete(listed, subject)
		}
	}
}

// pages rewrites the STREAM.INFO answers of one rig's listings. A filtered answer at offset 0 opens
// a round. With split, it keeps the first two subjects of such an answer, its total untouched, so
// the listing pages, as a server pages 100,000 subjects; between, run as round's first page
// passes, is a write between that page and the next; first rewrites that page and closing the
// round's closing read, the one with no filter.
type pages struct {
	t       *testing.T
	split   bool
	between func(round int)
	first   func(round int, answer infoAnswer)
	closing func(round int, answer infoAnswer)

	mu              sync.Mutex
	rounds, closers int
	filtered        []int
}

func (p *pages) rewrite(answer testnats.Answer) testnats.Answer {
	info := decodeInfo(p.t, answer.Data)
	if info.state() == nil {
		return answer
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(info.subjects()) == 0 {
		p.closers++
		if p.closing != nil {
			p.closing(p.closers, info)
		}
		answer.Data = info.encode(p.t)
		return answer
	}
	if info.number(p.t, info, "offset") != 0 {
		p.filtered[len(p.filtered)-1]++
		return answer
	}
	p.rounds++
	p.filtered = append(p.filtered, 1)
	if subjects := info.subjects(); p.split && len(subjects) > 2 {
		info.keep(subjects[:2]...)
	}
	if p.first != nil {
		p.first(p.rounds, info)
	}
	if p.between != nil {
		p.between(p.rounds)
	}
	answer.Data = info.encode(p.t)
	return answer
}

// counts are the rounds opened, the closing reads and each round's filtered pages so far.
func (p *pages) counts() (rounds, closers int, filtered []int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rounds, p.closers, slices.Clone(p.filtered)
}

// moveMessages adds one to the messages an answer's state counts, as a write between two reads
// moves the stream's pair.
func moveMessages(t *testing.T) func(int, infoAnswer) {
	return func(_ int, answer infoAnswer) {
		state := answer.state()
		state["messages"] = answer.number(t, state, "messages") + 1
	}
}

// A paged listing of a stream's subjects (ListSubjects) is accepted only where every page and the
// closing read with no filter, which comes after the last page, name one pair of the stream's last
// sequence and message count: a key created, or deleted by STREAM.MSG.DELETE, which leaves the last
// sequence as it was, between two pages makes it list again, and so does a closing read at another
// pair, even after a listing of one page; three rounds that find the pair moved answer
// ErrUnavailable, never a listing. A page from a copy that names a leader its replicas list, which
// counts no message for a key the leader holds, is refused and read again (CR33). Every listing the
// test accepts counts one message for each key the stream holds, at the stream's last sequence.
func TestAPagedListingAcceptsOnlyOneSequence(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	keys := []string{"k1", "k2", "k3"}
	for i, row := range []struct {
		name string
		// pages rewrites the row's answers on r.
		pages func(t *testing.T, r *listingRig) *pages
		want  []string
		// rounds and closers are the rounds the listing opens and the closing reads it makes; and
		// perRound, where set, the filtered pages each round reads.
		rounds, closers int
		perRound        []int
		unavailable     bool
	}{
		{
			name:  "two pages at one pair are accepted",
			pages: func(t *testing.T, _ *listingRig) *pages { return &pages{t: t, split: true} },
			want:  keys, rounds: 1, closers: 1, perRound: []int{2},
		},
		{
			name: "a key created between the pages lists again",
			pages: func(t *testing.T, r *listingRig) *pages {
				return &pages{t: t, split: true, between: func(round int) {
					if round == 1 {
						r.put(t, "k0")
					}
				}}
			},
			want: []string{"k0", "k1", "k2", "k3"}, rounds: 2, closers: 1,
		},
		{
			name: "a key deleted between the pages lists again",
			pages: func(t *testing.T, r *listingRig) *pages {
				return &pages{t: t, split: true, between: func(round int) {
					if round == 1 {
						if err := r.writer.DeleteMsg(r.stream, 1); err != nil {
							t.Errorf("delete k1's message: %v", err)
						}
					}
				}}
			},
			want: []string{"k2", "k3"}, rounds: 2, closers: 1,
		},
		{
			name: "a closing read at another pair lists again",
			pages: func(t *testing.T, _ *listingRig) *pages {
				move := moveMessages(t)
				return &pages{t: t, split: true, closing: func(n int, answer infoAnswer) {
					if n == 1 {
						move(n, answer)
					}
				}}
			},
			want: keys, rounds: 2, closers: 2, perRound: []int{2, 2},
		},
		{
			name: "three rounds at moved pairs answer unavailable",
			pages: func(t *testing.T, _ *listingRig) *pages {
				return &pages{t: t, split: true, closing: moveMessages(t)}
			},
			rounds: 3, closers: 3, unavailable: true,
		},
		{
			name: "a listing of one page needs its closing read too",
			pages: func(t *testing.T, _ *listingRig) *pages {
				move := moveMessages(t)
				return &pages{t: t, closing: func(n int, answer infoAnswer) {
					if n == 1 {
						move(n, answer)
					}
				}}
			},
			want: keys, rounds: 2, closers: 2, perRound: []int{1, 1},
		},
		{
			name: "a page from a copy that names a leader its replicas list is read again",
			pages: func(t *testing.T, r *listingRig) *pages {
				return &pages{t: t, first: func(round int, answer infoAnswer) {
					if round != 1 {
						return
					}
					cluster, _ := answer["cluster"].(map[string]any)
					replicas, _ := cluster["replicas"].([]any)
					cluster["replicas"] = append(replicas, map[string]any{"name": cluster["leader"], "current": true})
					answer.keep(r.subject("k2"), r.subject("k3"))
					answer["total"] = 2
				}}
			},
			want: keys, rounds: 2, closers: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			stream := "LISTING_" + strconv.Itoa(i)
			r := startListingRig(t, cluster, stream, keys...)
			pager := row.pages(t, r)
			r.proxy.RewriteAnswers("$JS.API.STREAM.INFO."+stream, "", pager.rewrite)
			listing, err := r.client.ListSubjects(testwait.Context(t), stream, r.filter())
			rounds, closers, filtered := pager.counts()
			if rounds != row.rounds || closers != row.closers || (row.perRound != nil && !slices.Equal(filtered, row.perRound)) {
				t.Errorf("the listing opened %d rounds of %v filtered pages and made %d closing reads, want %d rounds of %v and %d closing reads",
					rounds, filtered, closers, row.rounds, row.perRound, row.closers)
			}
			if row.unavailable {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("the listing answered %+v, %v; want ErrUnavailable", listing, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the listing failed: %v", err)
			}
			want := map[string]uint64{}
			for _, key := range row.want {
				want[r.subject(key)] = 1
			}
			info, err := r.writer.StreamInfo(stream)
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if !maps.Equal(listing.Subjects, want) || listing.Messages != uint64(len(want)) || listing.LastSeq != info.State.LastSeq {
				t.Errorf("the listing holds %v at last sequence %d with %d messages, want %v at %d with %d",
					listing.Subjects, listing.LastSeq, listing.Messages, want, info.State.LastSeq, len(want))
			}
		})
	}
}

// A listing of the partition's own keys (ListOwnKeys) takes no pair fence: its pages are accepted
// while other keys are written between them, as every partition commits to envoy_fanout about once
// a second, so long as each page's last sequence reaches minSeq; a page below minSeq, a copy behind
// the partition's own last write, is refused and read again, and pages that stay below it answer
// ErrUnavailable.
func TestAnOwnKeysListingTakesNoPairFence(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	keys := []string{"k1", "k2", "k3"}
	lower := func(below uint64) func(int, infoAnswer) {
		return func(_ int, answer infoAnswer) {
			answer.state()["last_seq"] = below
		}
	}
	for i, row := range []struct {
		name        string
		pages       func(t *testing.T, r *listingRig, minSeq uint64) *pages
		want        []string
		rounds      int
		unavailable bool
	}{
		{
			name: "pages are accepted while other keys are written between them",
			pages: func(t *testing.T, r *listingRig, _ uint64) *pages {
				return &pages{t: t, split: true, between: func(round int) {
					if round == 1 {
						r.put(t, "other")
					}
				}}
			},
			want: []string{"k1", "k2", "k3", "other"}, rounds: 1,
		},
		{
			name: "a page below minSeq is refused and read again",
			pages: func(t *testing.T, _ *listingRig, minSeq uint64) *pages {
				below := lower(minSeq - 1)
				return &pages{t: t, split: true, first: func(round int, answer infoAnswer) {
					if round == 1 {
						below(round, answer)
					}
				}}
			},
			want: keys, rounds: 2,
		},
		{
			name: "pages that stay below minSeq answer unavailable",
			pages: func(t *testing.T, _ *listingRig, minSeq uint64) *pages {
				return &pages{t: t, split: true, first: lower(minSeq - 1)}
			},
			rounds: 3, unavailable: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			stream := "OWNKEYS_" + strconv.Itoa(i)
			r := startListingRig(t, cluster, stream, keys...)
			minSeq := r.put(t, "k3")
			pager := row.pages(t, r, minSeq)
			r.proxy.RewriteAnswers("$JS.API.STREAM.INFO."+stream, "", pager.rewrite)
			listing, err := r.client.ListOwnKeys(testwait.Context(t), stream, r.filter(), minSeq)
			if rounds, closers, _ := pager.counts(); rounds != row.rounds || closers != 0 {
				t.Errorf("the listing opened %d rounds and made %d closing reads, want %d rounds and none", rounds, closers, row.rounds)
			}
			if row.unavailable {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatalf("the listing answered %+v, %v; want ErrUnavailable", listing, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the listing failed: %v", err)
			}
			if got := slices.Sorted(maps.Keys(listing.Subjects)); !slices.Equal(got, subjectsOf(r, row.want)) {
				t.Errorf("the listing holds %v, want %v", got, subjectsOf(r, row.want))
			}
		})
	}
}

func subjectsOf(r *listingRig, keys []string) []string {
	subjects := make([]string, len(keys))
	for i, key := range keys {
		subjects[i] = r.subject(key)
	}
	slices.Sort(subjects)
	return subjects
}
