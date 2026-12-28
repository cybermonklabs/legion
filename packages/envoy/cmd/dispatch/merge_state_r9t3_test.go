package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/mergestate"
)

// Phase 2 cases of the R9T rig: the mints the per-process freshness rule costs, counted on the real
// client, and a topic subscribed after its repository was added.

func (r *r9tRig) stepWith(reader *mergestate.Reader) {
	if r.elapsed()%mergestate.ScanInterval == 0 {
		if err := r.listener.Scan(); err != nil {
			r.t.Errorf("scan at %s: %v", r.elapsed(), err)
		}
	}
	r.passN.Add(1)
	reader.Pass(r.ctx)
	r.clock.Add(mergestate.PassInterval.Milliseconds())
}

func (r *r9tRig) runWith(reader *mergestate.Reader, d time.Duration) {
	for end := r.elapsed() + d; r.elapsed() < end; {
		r.stepWith(reader)
	}
}

func r9tAgent(agent string) func(r9tCall) bool {
	return func(c r9tCall) bool { return strings.Contains(c.Agent, agent) }
}

func r9tOwed(r *r9tRig, p mergestate.PullRequest) bool { return r9tBool(r.state(p), "owed") }

// r9tPhase owes p a read by a push, runs reader for 30 s, and counts agent's mints and queries.
type r9tPhaseCount struct {
	name           string
	mints, queries int
	read           bool
}

func (r *r9tRig) phase(reader *mergestate.Reader, agent string, p mergestate.PullRequest) r9tPhaseCount {
	before := r.w.mark()
	n, _ := strconv.Atoi(p.Number)
	r.observe(r9tSynchronize(p.Repo, n))
	r.runWith(reader, 30*time.Second)
	return r9tPhaseCount{
		name:    p.Repo + "#" + p.Number,
		mints:   r.w.count(r9tAnd(r9tKind("mint"), r9tAgent(agent), r9tAfter(before))),
		queries: r.w.count(r9tAnd(func(c r9tCall) bool { return c.Kind == "graphql" }, r9tAgent(agent), r9tAfter(before))),
		read:    !r9tOwed(r, p),
	}
}

func r9tPhases(counts []r9tPhaseCount) (string, []int) {
	var parts []string
	var mints []int
	for _, c := range counts {
		parts = append(parts, fmt.Sprintf("%s: mints=%d queries=%d read=%t", c.name, c.mints, c.queries, c.read))
		mints = append(mints, c.mints)
	}
	return strings.Join(parts, "; "), mints
}

// TestR9TCostAfterRestart counts the mints of a restarted Dispatch process: acme/site#1 and #2
// were woken by an unsuspend and read before the restart (install_seq 1, token_seq 1);
// acme/other#1 never was. After the restart each record is owed one read by a push, in turn.
func TestR9TCostAfterRestart(t *testing.T) {
	t.Parallel()
	site1 := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	site2 := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "2"}
	other := mergestate.PullRequest{Owner: "acme", Repo: "other", Number: "1"}
	for _, row := range []struct {
		name  string
		order []mergestate.PullRequest
		want  []int
	}{
		{"an unwoken record read first", []mergestate.PullRequest{other, site1, site2, site1}, []int{1, 1, 0, 0}},
		{"a woken record read first", []mergestate.PullRequest{site1, other, site2, site1}, []int{1, 0, 0, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/site": 0, "acme/other": 0}}})
			for _, p := range []mergestate.PullRequest{site1, site2, other} {
				r.subs.add(p, "s1")
			}
			r.run(time.Minute)
			for _, p := range []mergestate.PullRequest{site1, site2, other} {
				if s := r.state(p); s == nil || r9tBool(s, "owed") {
					t.Fatalf("UNKNOWN: the first read did not settle %s: %s", p.Repo+"#"+p.Number, r9tShow(s))
				}
			}
			r.w.suspend(7, true)
			r.observe(r9tSynchronize("site", 1))
			r.observe(r9tSynchronize("site", 2))
			r.run(3 * time.Minute)
			if !r9tOwed(r, site1) || !r9tOwed(r, site2) {
				t.Fatalf("UNKNOWN: during the suspension site#1 is %s and site#2 %s, want both owed", r9tShow(r.state(site1)), r9tShow(r.state(site2)))
			}
			r.w.suspend(7, false)
			r.observe(r9tInstallationEvent("unsuspend"))
			r.run(time.Minute)
			for _, p := range []mergestate.PullRequest{site1, site2} {
				s := r.state(p)
				if r9tBool(s, "owed") || s["install_seq"] != float64(1) || s["token_seq"] != float64(1) {
					t.Fatalf("UNKNOWN: after the unsuspend %s is %s, want read with install_seq 1 and token_seq 1", p.Repo+"#"+p.Number, r9tShow(s))
				}
			}
			r.reader = r.newReader("r9t-restart")
			restart := r.w.mark()
			r.run(time.Minute)
			idle := r.w.count(r9tAnd(r9tKind("mint"), r9tAgent("r9t-restart"), r9tAfter(restart)))
			var counts []r9tPhaseCount
			for _, p := range row.order {
				counts = append(counts, r.phase(r.reader, "r9t-restart", p))
			}
			shown, mints := r9tPhases(counts)
			total := r.w.count(r9tAnd(r9tKind("mint"), r9tAgent("r9t-restart"), r9tAfter(restart)))
			t.Logf("R9T C1 restart, %s: idle minute mints=%d | %s | total mints after the restart=%d", row.name, idle, shown, total)
			for _, c := range counts {
				if !c.read {
					t.Errorf("C1 (%s): %s was not read within 30 s of its push", row.name, c.name)
				}
			}
			if idle != 0 || fmt.Sprint(mints) != fmt.Sprint(row.want) {
				t.Errorf("C1 (%s): mints idle %d, per push %v; want 0 and %v", row.name, idle, mints, row.want)
			}
		})
	}
}

// TestR9TCostOtherProcessFirstSight counts the mints of a second Dispatch process B that runs while
// process A answers an unsuspend for acme/site#1 and resolves a topic an `added` woke. B's own
// token predates both events. B then reads each record after a push, in turn.
func TestR9TCostOtherProcessFirstSight(t *testing.T) {
	t.Parallel()
	r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/site": 0, "acme/other": 0}}})
	site1 := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	site2 := mergestate.PullRequest{Owner: "acme", Repo: "site", Number: "2"}
	other := mergestate.PullRequest{Owner: "acme", Repo: "other", Number: "1"}
	topic := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "9", TopicOnly: true}
	canonical := mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "9"}
	for _, p := range []mergestate.PullRequest{site1, site2, other} {
		r.subs.add(p, "s1")
	}
	r.run(time.Minute)
	b := r.newReader("r9t-b")
	r.observe(r9tSynchronize("other", 1))
	r.stepWith(b)
	if n := r.w.count(r9tAnd(r9tKind("mint"), r9tAgent("r9t-b"))); n != 1 || r9tOwed(r, other) {
		t.Fatalf("UNKNOWN: process B minted %d times and other#1 is %s, want 1 and read, so B caches a token before the events", n, r9tShow(r.state(other)))
	}
	r.w.suspend(7, true)
	r.observe(r9tSynchronize("site", 1))
	r.run(3 * time.Minute)
	if !r9tOwed(r, site1) {
		t.Fatalf("UNKNOWN: during the suspension site#1 is %s, want owed", r9tShow(r.state(site1)))
	}
	r.w.suspend(7, false)
	unsuspend := r.w.mark()
	r.observe(r9tInstallationEvent("unsuspend"))
	r.step()
	if s := r.state(site1); r9tBool(s, "owed") || s["install_seq"] != float64(1) || r.w.count(r9tAnd(r9tKind("mint"), r9tAgent("r9t-a"), r9tAfter(unsuspend))) != 1 {
		t.Fatalf("UNKNOWN: A's pass after the unsuspend left site#1 %s, want read with install_seq 1 on one mint of A", r9tShow(s))
	}
	before := r.w.mark()
	r.runWith(b, time.Minute)
	idle := r.w.count(r9tAnd(r9tKind("mint"), r9tAgent("r9t-b"), r9tAfter(before)))
	var counts []r9tPhaseCount
	for _, p := range []mergestate.PullRequest{site2, site1, site1, other} {
		counts = append(counts, r.phase(b, "r9t-b", p))
	}
	r.subs.add(topic, "s1")
	before = r.w.mark()
	r.runWith(b, time.Minute)
	topicMints := r.w.count(r9tAnd(r9tKind("mint"), r9tAgent("r9t-b"), r9tAfter(before)))
	topicListings := r.w.count(r9tAnd(r9tKind("listing"), r9tAgent("r9t-b"), r9tAfter(before)))
	if s := r.state(topic); s == nil || r9tBool(s, "resolved") {
		t.Fatalf("UNKNOWN: before the add the topic is %s, want unresolved", r9tShow(s))
	}
	added := r.w.add(7, "acme/newrepo")
	r.observe(r9tAdded("newrepo"))
	r.step()
	if s := r.state(canonical); !r9tBool(r.state(topic), "resolved") || !r9tBool(s, "owed") {
		t.Fatalf("UNKNOWN: A's pass after the add left the topic %s and the canonical record %s, want resolved and owed", r9tShow(r.state(topic)), r9tShow(s))
	}
	before = r.w.mark()
	r.runWith(b, 30*time.Second)
	canonicalCount := r9tPhaseCount{name: "newrepo#9 (written by A's resolution)",
		mints:   r.w.count(r9tAnd(r9tKind("mint"), r9tAgent("r9t-b"), r9tAfter(before))),
		queries: r.w.count(r9tAnd(func(c r9tCall) bool { return c.Kind == "graphql" }, r9tAgent("r9t-b"), r9tAfter(before))),
		read:    !r9tOwed(r, canonical)}
	preAdd := r.w.count(r9tAnd(func(c r9tCall) bool { return c.Kind == "graphql" && c.Repo == "acme/newrepo" }, r9tAfter(added), r9tMintedBefore(added)))
	counts = append(counts, canonicalCount)
	shown, mints := r9tPhases(counts)
	t.Logf("R9T C2 other process: B idle minute after A's wake mints=%d | %s | B's new topic before the add: mints=%d listings=%d | queries of newrepo#9 on a pre-add token=%d | canonical=%s",
		idle, shown, topicMints, topicListings, preAdd, r9tShow(r.state(canonical)))
	for _, c := range counts {
		if !c.read {
			t.Errorf("C2: %s was not read within 30 s", c.name)
		}
	}
	if want := []int{0, 1, 0, 0, 1}; idle != 0 || topicMints != 0 || preAdd != 0 || fmt.Sprint(mints) != fmt.Sprint(want) {
		t.Errorf("C2: B's mints idle %d, per read %v, for its new topic %d, pre-add queries %d; want 0, %v, 0, 0", idle, mints, want, topicMints, preAdd)
	}
}

// TestR9TSubscribedAfterItsRepositoryIsAdded: a Dispatch process whose token was minted before
// acme/newrepo was added to the installation gets a subscription to a pull request of acme/newrepo
// after the `added` event, which no record was pending for. The canonical row is the control: its
// NOT_FOUND makes the adapter look the installation up and read fresh.
func TestR9TSubscribedAfterItsRepositoryIsAdded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pull mergestate.PullRequest
		kind string
	}{
		{"topic", mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "3", TopicOnly: true}, "listing"},
		{"canonical", mergestate.PullRequest{Owner: "acme", Repo: "newrepo", Number: "4"}, "graphql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newR9tRig(t, map[int64]*r9tInstallation{7: {login: "acme", repos: map[string]int{"acme/other": 0}}})
			warm := mergestate.PullRequest{Owner: "acme", Repo: "other", Number: "1"}
			r.subs.add(warm, "s1")
			r.run(time.Minute)
			if n := r.w.count(r9tKind("mint")); n != 1 || r9tOwed(r, warm) {
				t.Fatalf("UNKNOWN: the process minted %d times and other#1 is %s, want 1 and read", n, r9tShow(r.state(warm)))
			}
			added := r.w.add(7, "acme/newrepo")
			r.observe(r9tAdded("newrepo"))
			r.subs.add(row.pull, "s1")
			start := r.elapsed()
			r.run(time.Hour)
			calls := r.w.pick(r9tAnd(func(c r9tCall) bool { return c.Kind == row.kind && c.Status/100 == 2 }, r9tAfter(added)))
			var at []string
			preAdd, postAdd := 0, 0
			for _, c := range calls {
				at = append(at, "+"+(c.At-start).String())
				if c.Minted < added {
					preAdd++
				} else {
					postAdd++
				}
			}
			s := r.state(row.pull)
			done := r9tBool(s, "resolved") || (!row.pull.TopicOnly && s != nil && !r9tBool(s, "owed"))
			t.Logf("R9T C3 %s subscribed after the add: in 1 h %d calls at %v (pre-add token %d, post-add token %d) mints=%d lookups=%d done=%t record=%s",
				row.name, len(calls), at, preAdd, postAdd, r.w.count(r9tAnd(r9tKind("mint"), r9tAfter(added))),
				r.w.count(func(c r9tCall) bool {
					return (c.Kind == "repo_installation" || c.Kind == "app_installation") && c.Seq >= added && c.Status != http.StatusUnauthorized
				}),
				done, r9tShow(s))
			if len(calls) == 0 {
				t.Fatalf("UNKNOWN: no %s call after the subscription", row.kind)
			}
			if !done && len(calls) < 2 {
				t.Errorf("C3 (%s): unread after 1 h, with %d call on a token minted before the add and no other; want a read with a token minted after the add, or a retry (main lists an unresolved topic every 10 min)",
					row.name, preAdd)
			}
		})
	}
}
