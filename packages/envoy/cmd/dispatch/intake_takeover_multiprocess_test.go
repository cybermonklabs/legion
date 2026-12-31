//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func waitFrozen(t *testing.T, p *dispatchProcess, within time.Duration) {
	t.Helper()
	threads := fmt.Sprintf("/proc/%d/task/*/stat", p.Cmd.Process.Pid)
	waitUntil(t, within, "every thread of the frozen process to be stopped", func() bool {
		tasks, err := filepath.Glob(threads)
		if err != nil || len(tasks) == 0 {
			return false
		}
		for _, task := range tasks {
			stat, err := os.ReadFile(task)
			if err != nil {
				return false
			}
			name := bytes.LastIndexByte(stat, ')')
			if name < 0 || name+2 >= len(stat) || stat[name+2] != 'T' {
				return false
			}
		}
		return true
	})
}

const mergedPullRequestAuthor = "octocat"

const mergedPullRequestRepositoryID = 4242

func seedMergedPullRequestSettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := delivery.PutSettings(context.Background(), database.Pool, delivery.DeliverySettings{
		DeployRepo:           "acme/deploy",
		DeployWorkflowPath:   ".github/workflows/deploy.yaml",
		PRChecksWorkflowPath: ".github/workflows/pr.yaml",
		ProductionJobNames:   []string{"production"},
		PopulationAuthors:    []string{mergedPullRequestAuthor},
	}, model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
}

type mergedPullRequestFake struct {
	mu   sync.Mutex
	done map[int][]pullRequestHandling
}

type pullRequestHandling struct {
	process string
	at      time.Time
}

func (h pullRequestHandling) String() string { return h.process + " at " + h.at.Format("15:04:05.000") }

func newMergedPullRequestFake() *mergedPullRequestFake {
	return &mergedPullRequestFake{done: map[int][]pullRequestHandling{}}
}

func (f *mergedPullRequestFake) serve(t *testing.T, process string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.done[number] = append(f.done[number], pullRequestHandling{process: process, at: time.Now()})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%d,"number":%d,"title":"A merged pull request","html_url":"https://github.com/acme/deploy/pull/%d",`+
			`"user":{"login":%q},"labels":[{"name":"non-task"}],"state":"closed","merged":true,`+
			`"created_at":"2026-10-26T00:00:00Z","merged_at":"2026-10-27T00:00:00Z","merge_commit_sha":"%040d",`+
			`"additions":1,"deletions":1,"head":{"ref":"a-branch","sha":"%040d","repo":{"id":%d,"full_name":"acme/deploy"}},`+
			`"base":{"ref":"main","repo":{"id":%d,"full_name":"acme/deploy"}}}`, number, number, number,
			mergedPullRequestAuthor, number, number, mergedPullRequestRepositoryID, mergedPullRequestRepositoryID)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"sha":"0000000000000000000000000000000000000001",`+
			`"commit":{"message":"A change.","author":{"date":"2026-10-26T00:00:00Z"},"committer":{"date":"2026-10-26T00:00:00Z"}}}]`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		status, body := githubFakeAnswer(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

func (f *mergedPullRequestFake) handled() map[int][]pullRequestHandling {
	f.mu.Lock()
	defer f.mu.Unlock()
	done := make(map[int][]pullRequestHandling, len(f.done))
	for number, handlings := range f.done {
		done[number] = slices.Clone(handlings)
	}
	return done
}

func publishMergedPullRequests(t *testing.T, js natsgo.JetStreamContext, run string, first, count int, every time.Duration) []int {
	t.Helper()
	numbers := make([]int, 0, count)
	acknowledged := natsgo.Context(testwait.Context(t))
	for index := range count {
		if index > 0 && every > 0 {
			testwait.Span(t, every, "the span is the load, the pace at which GitHub's pull requests are published")
		}
		number := first + index
		id := fmt.Sprintf("frozen-holder-%s-%d", run, number)
		payload, err := json.Marshal(map[string]string{
			"kind": "pr", "action": "closed", "merged": "true",
			"repo": "acme/deploy", "number": strconv.Itoa(number), "author": mergedPullRequestAuthor,
			"pull_repository_id": strconv.Itoa(mergedPullRequestRepositoryID), "pull_request_id": strconv.Itoa(number),
			"title": "A merged pull request", "url": fmt.Sprintf("https://github.com/acme/deploy/pull/%d", number),
			"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", number),
			"base_ref": "main", "merge_commit_sha": fmt.Sprintf("%040d", number),
			"updated_at": time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("encode the payload of pull request %d: %v", number, err)
		}
		envelope := contracts.Envelope{
			EventID:       id,
			Source:        "github",
			SourceEventID: id,
			Topic:         contracts.GithubResourceSubject("acme", "deploy", "pr", strconv.Itoa(number)),
			DedupeKey:     id,
			IssuedAt:      time.Now().UnixMilli(),
			Payload:       string(payload),
			TraceID:       id,
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatalf("encode the envelope of pull request %d: %v", number, err)
		}
		if _, err := js.Publish(envelope.Topic, data, natsgo.MsgId(id), acknowledged); err != nil {
			t.Fatalf("publish %s: %v", envelope.Topic, err)
		}
		numbers = append(numbers, number)
	}
	return numbers
}

func waitForHandled(t *testing.T, pair *dispatchPair, fake *mergedPullRequestFake, numbers []int, within time.Duration) {
	t.Helper()
	untilWithin(t, within, 100*time.Millisecond, fmt.Sprintf("pull requests %v to be handled: the process holding %s's hold delivers them, and no other does", numbers, consumernames.DispatchDeliveryDurable), func() (withOutput[string], bool) {
		handled := fake.handled()
		var missing []int
		for _, number := range numbers {
			if len(handled[number]) == 0 {
				missing = append(missing, number)
			}
		}
		return readWith(fmt.Sprintf("%v not handled", missing), lazyText(pair.buffers)), len(missing) == 0
	})
}

func requireHandledBy(t *testing.T, pair *dispatchPair, fake *mergedPullRequestFake, numbers []int, process *dispatchProcess, when string) {
	t.Helper()
	handled := fake.handled()
	want := pair.name(process)
	for _, number := range numbers {
		handlings := handled[number]
		if len(handlings) == 0 {
			t.Errorf("pull request %d, published %s, was handled by neither process.\n%s", number, when, pair.buffers())
			continue
		}
		for _, handling := range handlings {
			if handling.process != want {
				t.Errorf("pull request %d, published %s, was handled by %s, want %s, the process delivering from %s then.\n%s",
					number, when, handling, want, consumernames.DispatchDeliveryDurable, pair.buffers())
			}
		}
	}
}

func waitForTakeOver(t *testing.T, pair *dispatchPair, js natsgo.JetStreamContext, durable string,
	before durableBinding, standby *dispatchProcess, bound int, within time.Duration,
) durableBinding {
	t.Helper()
	reading := testwait.ReadingContext(t)
	var binding durableBinding
	untilWithin(t, within, 50*time.Millisecond, fmt.Sprintf("%s to take %s over from its frozen holder, which NATS had as %s. A frozen holder renews its hold no more, so the hold lapses within delivery.intakeHoldTTL and the standby's next poll of it takes the durable over",
		pair.name(standby), durable, before), func() (withOutput[string], bool) {
		binding = readDurableBinding(reading, pair, js, durable)
		failOnAnswer(t, binding.err)
		took := binding.bound() && binding.subject != before.subject && binding.hold.holder != before.hold.holder
		binds := len(deliveryOutcomeFor(standby, durable).bound)
		return readWith(fmt.Sprintf("NATS has it %s, and %s has logged %d binds of it against the %d it had logged by the freeze", binding, pair.name(standby), binds, bound), lazyText(pair.buffers)),
			took && binds > bound
	})
	return binding
}

// If this test fails because it is brittle, delete it.
func TestAProcessBackFromANATSCutKeepsDeliveryEventsAndDeliversThemOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	durable := consumernames.DispatchDeliveryDurable
	const (
		owner  = "acme"
		repo   = "widgets"
		number = "7"
		author = "octocat"
	)

	pair := newPair(t)
	seedDeliverySettings(t, pair.database)
	addPopulationAuthor(t, pair.database, author)
	fake := startGitHubFake(t)
	fake.Release()
	env := githubAppEnv(t, fake.URL())
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	env["DISPATCH_TEST_DELIVERY_STANDBY_REPORTS"] = "1"
	takeTriesEndAtTheGiveUp(t, env)
	pair.start(t, env)

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}

	binding, holder := waitForDurableBinder(t, pair, js, durable)
	standby := pair.other(holder)
	t.Logf("%s delivers from %s (%s) and %s is standing by for it", pair.name(holder), durable, binding, pair.name(standby))
	requireOneHoldPerDurable(t, pair)

	proxy := pair.proxy(holder)
	proxy.Cut()
	cutAt := time.Now()
	var disconnectedAt, lastExpiry time.Time
	renewals, triesBefore := 0, 0
	reading := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("two renewals of the original delivery hold and %d tries of the standby to take it while NATS is down", standbyTriesWatched), func() (string, bool) {
		hold, err := readDurableHold(reading, pair.database, durable)
		if err != nil {
			failOnAnswer(t, err)
			return err.Error(), false
		}
		if !hold.found || !hold.live || hold.holder != binding.hold.holder || hold.subject != binding.subject {
			t.Fatalf("%s's hold is %s %v into %s's NATS outage, want the same holder and deliver subject %s:\n%s",
				durable, hold, time.Since(cutAt).Round(time.Millisecond), pair.name(holder), binding.subject, pair.buffers())
		}
		if bound := deliveryOutcomeFor(standby, durable).bound; len(bound) > 0 {
			t.Fatalf("%s bound %s %v into the other process's NATS outage, when the hold %s moves under stayed %s's throughout:\n%s\n%s",
				pair.name(standby), durable, time.Since(cutAt).Round(time.Millisecond), durable, pair.name(holder),
				strings.Join(bound, "\n"), pair.buffers())
		}
		if disconnectedAt.IsZero() {
			report, err := holder.readHealthReport(reading)
			if err == nil && report.NATS != nil && !*report.NATS {
				standby.awaitLinesQueuedSoFar(t)
				disconnectedAt, lastExpiry, triesBefore = time.Now(), hold.expires, standbyTries(standby, durable)
			}
			return "the holder's health report not yet showing NATS down", false
		}
		if hold.expires.After(lastExpiry) {
			lastExpiry = hold.expires
			renewals++
		}
		tries := standbyTries(standby, durable) - triesBefore
		return fmt.Sprintf("%d renewals and %d tries of the standby in %v of NATS down", renewals, tries, time.Since(disconnectedAt).Round(time.Millisecond)),
			renewals >= 2 && tries >= standbyTriesWatched
	})
	t.Logf("the original holder renewed %d times while its NATS link was down", renewals)

	proxy.Restore()
	testwait.Until(t, "the cut process's NATS connection to come back", func() (string, bool) {
		if hasExited(holder) {
			t.Fatalf("%s exited while waiting for its NATS connection to come back:\n%s", pair.name(holder), pair.buffers())
		}
		return holder.natsReading(reading)
	})
	testwait.Until(t, fmt.Sprintf("%s to return to deliver subject %s with one subscriber and holder %s",
		durable, binding.subject, binding.hold.holder), func() (withOutput[durableBinding], bool) {
		pair.requireNoneExited(t, fmt.Sprintf("while waiting for %s to return after the link came back", durable))
		back := readDurableBinding(reading, pair, js, durable)
		failOnAnswer(t, back.err)
		return readWith(back, outputs{{"A", pair.a}, {"B", pair.b}}),
			back.bound() && back.subject == binding.subject && back.hold.holder == binding.hold.holder
	})
	t.Logf("%s was delivering from %s again %v after the cut", pair.name(holder), durable, time.Since(cutAt).Round(time.Millisecond))
	requireOneHoldPerDurable(t, pair)

	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true",
		"repo": owner + "/" + repo, "number": number, "author": author,
	})
	if err != nil {
		t.Fatalf("encode the merged pull request's payload: %v", err)
	}
	subject := contracts.GithubResourceSubject(owner, repo, "pr", number)
	eventID := "nats-cut-pr-" + number
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: eventID, Source: "github", SourceEventID: eventID, TraceID: eventID,
		Topic: subject, Payload: string(payload), IssuedAt: time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the merged pull request's envelope: %v", err)
	}
	publishedAt := time.Now()
	if _, err := js.Publish(subject, envelope, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("publish the merged pull request on %s: %v", subject, err)
	}

	testwait.Until(t, fmt.Sprintf("an intake to handle the merged pull request published on %s", subject), func() (withOutput[string], bool) {
		pair.requireNoneExited(t, fmt.Sprintf("before the envelope published on %s was handled", subject))
		return readWith("no kept event logged by either process's intake: either no process delivered it, or its handling no longer keeps the event at the fake's 404",
			outputs{{"A", pair.a}, {"B", pair.b}}), intakeHandlings(pair.a, subject)+intakeHandlings(pair.b, subject) > 0
	})
	t.Logf("the merged pull request's envelope was handled %v after it was published", time.Since(publishedAt).Round(time.Millisecond))
	testwait.Until(t, fmt.Sprintf("%s to acknowledge the envelope published on %s", durable, subject), func() (withOutput[string], bool) {
		pair.requireNoneExited(t, fmt.Sprintf("before %s acknowledged the envelope published on %s", durable, subject))
		info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, durable, natsgo.Context(reading))
		if err != nil {
			err = fmt.Errorf("read %s: %w", durable, err)
			failOnAnswer(t, err)
			return readWith(err.Error(), outputs{{"A", pair.a}, {"B", pair.b}}), false
		}
		drained := info.NumPending == 0 && info.NumAckPending == 0 &&
			info.AckFloor.Consumer == info.Delivered.Consumer && info.AckFloor.Stream == info.Delivered.Stream
		return readWith(fmt.Sprintf("%d pending and %d awaiting acknowledgement, the ack floor at consumer %d of stream %d against %d of %d delivered",
			info.NumPending, info.NumAckPending, info.AckFloor.Consumer, info.AckFloor.Stream, info.Delivered.Consumer, info.Delivered.Stream),
			outputs{{"A", pair.a}, {"B", pair.b}}), drained
	})
	after := readDurableBinding(reading, pair, js, durable)
	if after.err != nil {
		t.Fatal(after.err)
	}
	if !after.bound() || after.subject != binding.subject || after.hold.holder != binding.hold.holder {
		t.Errorf("%s was %s before the envelope was published and is %s once it was acknowledged, want the same deliver subject, one subscriber on it and the same holder, which leave no second subscriber the envelope was handed to.\n%s",
			durable, binding, after, pair.buffers())
	}
	pair.awaitLinesQueuedSoFar(t)
	if bound := deliveryOutcomeFor(standby, durable).bound; len(bound) > 0 {
		t.Errorf("%s bound %s, whose hold stayed %s's through the NATS outage and after it:\n%s\n%s",
			pair.name(standby), durable, pair.name(holder), strings.Join(bound, "\n"), pair.buffers())
	}
	if byHolder, byStandby := intakeHandlings(holder, subject), intakeHandlings(standby, subject); byHolder != 1 || byStandby != 0 {
		t.Errorf("the one envelope published on %s after the restore was handled %d times by %s, which delivers from %s, and %d times by %s, which stands by for it, want once and none:\n%s",
			subject, byHolder, pair.name(holder), durable, byStandby, pair.name(standby), pair.buffers())
	}

	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if errorLines := deliveryOutcomeFor(process, durable).errors; len(errorLines) > 0 {
			t.Errorf("%s logged an error that names %s; a NATS outage under the holder and a standby polling for a hold another process holds are both ordinary:\n%s\n%s",
				pair.name(process), durable, strings.Join(errorLines, "\n"), pair.buffers())
		}
	}
	pair.requireRunning(t)
}

func takeTriesEndAtTheGiveUp(t *testing.T, env map[string]string) {
	t.Helper()
	env["DISPATCH_TEST_INTAKE_TAKE_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
}

func intakeHandlings(process *dispatchProcess, subject string) int {
	return len(process.linesMatching(logLine("dispatch delivery: saved an envelope for reconcile", "subject", subject)))
}

func addPopulationAuthor(t *testing.T, database *store.Store, author string) {
	t.Helper()
	settings, err := delivery.GetSettings(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the delivery settings to add %s to the population: %v", author, err)
	}
	settings.PopulationAuthors = append(settings.PopulationAuthors, author)
	if _, err := delivery.PutSettings(context.Background(), database.Pool, settings,
		model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("add %s to the delivery population: %v", author, err)
	}
}
