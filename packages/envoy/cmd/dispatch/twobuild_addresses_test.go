//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	addressSavers     = 6
	longestAddressing = 3 * time.Second
)

type addressWorld struct {
	builds    *twoBuilds
	issues    []string
	addresses []string
	servers   atomic.Pointer[[]*dispatchProcess]
	saves     atomic.Int64
	mu        sync.Mutex
	longest   time.Duration
	failures  []string
}

// TestEachAddressStaysWithOneIssueWhileTwoBuildsServe: the previous build saves addresses of four issues all the time, while the
// migrations run and then beside the current build. Each save succeeds or is refused because another issue has the address. At the
// end both builds give the addresses of the last save of each issue.
func TestEachAddressStaysWithOneIssueWhileTwoBuildsServe(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	world := &addressWorld{builds: builds, addresses: []string{"https://github.com/acme/widgets/pull/7", "https://github.com/acme/widgets/issues/8"}}
	project := uniqueProjectKey(t, "ADR")
	previous.createProject(t, project, "Issues and their addresses")
	for range 4 {
		issue, _ := previous.createIssueIn(t, project, "An issue with addresses", "The quick brown fox jumps.\n")
		world.issues = append(world.issues, issue)
		world.addresses = append(world.addresses, "https://tracker.example/"+issue)
	}
	world.servers.Store(&[]*dispatchProcess{previous})
	ctx, stopSaves := context.WithCancel(testwait.Context(t))
	var saving sync.WaitGroup
	t.Cleanup(func() { stopSaves(); saving.Wait() })
	for range addressSavers {
		saving.Go(func() { world.save(ctx) })
	}
	world.awaitSaves(t, "the previous build alone")
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, nil)
	world.servers.Store(&[]*dispatchProcess{previous, current})
	world.awaitSaves(t, "both builds")
	stopSaves()
	saving.Wait()
	if world.longest > longestAddressing {
		t.Errorf("the longest save took %s, want at most %s", world.longest, longestAddressing)
	}
	if len(world.failures) > 0 {
		t.Fatalf("%d saves failed:\n%s", len(world.failures), strings.Join(world.failures[:min(len(world.failures), 10)], "\n"))
	}
	if faults := queryRows(t, builds, "compare the links with the saves", addressFaults); len(faults) > 0 {
		t.Errorf("%d faults:\n%s", len(faults), strings.Join(faults[:min(len(faults), 10)], "\n"))
	}
	held := world.requireSameAddresses(t, previous, current)

	for round := range 20 {
		address := fmt.Sprintf("https://tracker.example/new/%d", round)
		answers := make([]int, 2)
		var racing sync.WaitGroup
		for at, server := range []*dispatchProcess{previous, current} {
			racing.Go(func() {
				status, err := world.trySave(server, world.issues[(round+at)%len(world.issues)], address)
				if err != nil {
					t.Error(err)
				}
				answers[at] = status
			})
		}
		racing.Wait()
		if slices.Sort(answers); !slices.Equal(answers, []int{http.StatusOK, http.StatusConflict}) {
			t.Errorf("the saves of %s by both builds answer %v, want one success and one refusal", address, answers)
		}
	}
	held = world.requireSameAddresses(t, previous, current)
	stop(t, current)
	for issue, want := range held {
		if alone := world.addressesOf(t, previous, issue); !slices.Equal(alone, want) {
			t.Errorf("once the %s has stopped, the %s gives %s the addresses %v, want %v", builds.currentName(), builds.previousName(), issue, alone, want)
		}
	}
}

func (w *addressWorld) save(ctx context.Context) {
	for ctx.Err() == nil {
		servers := *w.servers.Load()
		picked := rand.Perm(len(w.addresses))[:rand.N(4)]
		addresses := make([]string, len(picked))
		for at, index := range picked {
			addresses[at] = w.addresses[index]
		}
		began := testwait.Now()
		_, err := w.trySave(servers[rand.N(len(servers))], w.issues[rand.N(len(w.issues))], addresses...)
		w.saves.Add(1)
		w.mu.Lock()
		w.longest = max(w.longest, testwait.Now().Sub(began))
		if err != nil {
			w.failures = append(w.failures, err.Error())
		}
		w.mu.Unlock()
	}
}

func (w *addressWorld) trySave(p *dispatchProcess, issue string, addresses ...string) (int, error) {
	links := make([]map[string]string, len(addresses))
	for at, address := range addresses {
		links[at] = map[string]string{"url": address}
	}
	body, err := json.Marshal(map[string]any{"external_links": links})
	if err != nil {
		return 0, err
	}
	answer, err := p.trySend(http.MethodPatch, "/api/v1/issues/"+issue, string(body), asUser(dispatchTestLogin))
	if err != nil {
		return 0, fmt.Errorf("the %s saves %v on %s: %w", w.builds.buildName(p), addresses, issue, err)
	}
	taken := answer.status == http.StatusConflict && strings.Contains(string(answer.body), `"EXTERNAL_LINK_TAKEN"`)
	if answer.status != http.StatusOK && !taken {
		return answer.status, fmt.Errorf("the %s answers the save of %v on %s with %s", w.builds.buildName(p), addresses, issue, answer)
	}
	return answer.status, nil
}

func (w *addressWorld) awaitSaves(t *testing.T, on string) {
	t.Helper()
	enough := w.saves.Load() + 200
	testwait.Eventually(t, "two hundred saves on "+on, func() bool { return w.saves.Load() >= enough })
}

func (w *addressWorld) addressesOf(t *testing.T, p *dispatchProcess, issue string) []string {
	t.Helper()
	var read struct {
		Links []struct {
			URL string `json:"url"`
		} `json:"external_links"`
	}
	getJSON(t, p, "/api/v1/issues/"+issue, &read)
	addresses := []string{}
	for _, link := range read.Links {
		addresses = append(addresses, link.URL)
	}
	return addresses
}

func (w *addressWorld) requireSameAddresses(t *testing.T, previous, current *dispatchProcess) map[string][]string {
	t.Helper()
	held := map[string][]string{}
	for _, issue := range w.issues {
		before, now := w.addressesOf(t, previous, issue), w.addressesOf(t, current, issue)
		if !slices.Equal(before, now) {
			t.Errorf("the %s gives %s the addresses %v, and the %s %v", w.builds.previousName(), issue, before, w.builds.currentName(), now)
		}
		held[issue] = now
	}
	return held
}

const addressFaults = `
	with link as (
		select l.*, lag(l.asserted) over (partition by l.from_id, l.to_id order by l.seq) as before
		from graph_tuples l where l.from_kind = 'issue' and l.kind = 'has_address'
	),
	save as (
		select distinct on (e.issue_key) e.issue_key, array(select link ->> 'url' from jsonb_array_elements(e.payload -> 'external_links') link order by 1) as addresses
		from events e where e.type in ('issue.created', 'issue.updated') order by e.issue_key, e.seq desc
	)
	select format('%s has the addresses %s, and its last save named %s', s.issue_key, stands.addresses, s.addresses)
		from save s cross join lateral (
			select array(select to_id from stated_links where from_kind = 'issue' and from_id = s.issue_key and kind = 'has_address' order by 1) as addresses
		) stands where stands.addresses <> s.addresses
	union all
	select format('the row %s says of %s and %s what the row before it says', l.seq, l.from_id, l.to_id) from link l where l.asserted = coalesce(l.before, false)
	union all
	select format('the row %s of %s names the event %s, which is no save of it by the same person', l.seq, l.from_id, l.source_event)
		from link l where l.source_event <> 0 and not exists (
			select from events e where e.id = l.source_event and e.issue_key = l.from_id and e.actor = coalesce(l.who, e.actor))`
