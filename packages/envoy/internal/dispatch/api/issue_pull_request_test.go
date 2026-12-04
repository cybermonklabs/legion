package api

//ci:reads packages/envoy/internal/dispatch/delivery/testdata/github-pulls/* TestAMergedPullRequestNamesItsMergeCommitAndMerger and TestTheMergerIsThePersonOrThePassedMergerRun os.ReadFile(capturedPullsDir)

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issueReadKeysWithoutPullRequest is every key GET /api/v1/issues/{key} answers for
// buildFullIssueRead's issue while no pull request is attributed to it, sorted.
var issueReadKeysWithoutPullRequest = []string{
	"advances", "advances_revision", "artifacts", "assignee", "blocked_by", "blocks", "children",
	"claim", "closed_at", "comment_count", "components", "created_at", "created_by",
	"decisions_artifact_id", "design_gates", "due_date", "external_links", "holder_state", "key", "labels",
	"last_seen", "last_seq", "number", "open_asks", "parent", "plan_artifact_id",
	"primary_artifact_id", "priority", "priority_from", "progress", "project", "rank",
	"referenced_by_count", "repo", "resolved_priority", "resolved_repo", "route", "route_holder",
	"route_status", "route_status_reason", "status", "takeable_at", "title", "updated_at",
	"verification_artifact_id",
}

// pullRequestHead is one pull_request_heads row a case writes straight into the table, as
// writeHead does (results_test.go), with the address, event time, merge time, merge commit and
// merger the case sets. An empty url stores no address, nil eventAt or mergedAt stores no time in
// that column, an empty mergeCommit the column's default, an empty mergedBy no merger, and an
// empty issue means attribution named no issue.
type pullRequestHead struct {
	repo        string
	number      int
	state       string
	issue       string
	url         string
	eventAt     *time.Time
	mergedAt    *time.Time
	mergeCommit string
	mergedBy    string
}

// writePullRequestHeads stores each head as its own row.
func writePullRequestHeads(t *testing.T, database *store.Store, heads ...pullRequestHead) {
	t.Helper()
	for _, head := range heads {
		var attributed, mergedBy *string
		if head.issue != "" {
			attributed = &head.issue
		}
		if head.mergedBy != "" {
			mergedBy = &head.mergedBy
		}
		if _, err := database.Pool.Exec(context.Background(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, event_at, merged_at,
				merge_commit_sha, merged_by)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, $6, $7, $8, $9, $10)
		`, head.repo, head.number, fmt.Sprintf("%040d", head.number), head.state, attributed, head.url, head.eventAt,
			head.mergedAt, head.mergeCommit, mergedBy); err != nil {
			t.Fatalf("store the head of %s#%d: %v", head.repo, head.number, err)
		}
	}
}

// readIssueAnswer reads GET /api/v1/issues/{key} as alice and answers its body decoded whole.
func readIssueAnswer(t *testing.T, handler http.Handler, key string) map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return decodeBody[map[string]any](t, response)
}

// pullRequestAnswer is the pull_request an issue's read answers for a pull request of repo, with
// its number, state and address, and no merge member.
func pullRequestAnswer(repo string, number int, state, url string) map[string]any {
	return map[string]any{"repo": repo, "number": float64(number), "state": state, "url": url}
}

// mergedAnswer is the answer of a merged pull request whose row holds the merge commit (none where
// it is empty) and whose merger is merger (none where it is nil).
func mergedAnswer(repo string, number int, url, mergeCommit string, merger map[string]any) map[string]any {
	answer := pullRequestAnswer(repo, number, "merged", url)
	if mergeCommit != "" {
		answer["merge_commit"] = mergeCommit
	}
	if merger != nil {
		answer["merger"] = merger
	}
	return answer
}

// personMerger is the merger a person's login names, and botMerger an App account's, with the
// agent session of its passed merger run where session is not nil.
func personMerger(login string) map[string]any { return map[string]any{"login": login, "bot": false} }

func botMerger(login string, session map[string]any) map[string]any {
	merger := map[string]any{"login": login, "bot": true}
	if session != nil {
		merger["session"] = session
	}
	return merger
}

// runSession is the session actor a merger's session answers for the run id of issue by session
// with model.
func runSession(session, id, issue, model string) map[string]any {
	return map[string]any{"kind": "session", "id": session, "run": map[string]any{"id": id, "issue": issue, "model": model}}
}

// wantPullRequest fails t unless the read of key names exactly this pull request and no other
// field.
func wantPullRequest(t *testing.T, handler http.Handler, key string, want map[string]any) {
	t.Helper()
	got, held := readIssueAnswer(t, handler, key)["pull_request"]
	if !held {
		t.Fatalf("the read of %s carries no pull_request, want %v", key, want)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the read of %s names the pull request %v, want %v", key, got, want)
	}
}

// wantNoPullRequest fails t where the read of key carries a pull_request field, null included.
func wantNoPullRequest(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	if got, held := readIssueAnswer(t, handler, key)["pull_request"]; held {
		t.Fatalf("the read of %s carries pull_request %v, want no field", key, got)
	}
}

// wantMergedPullRequests fails t unless the read of key lists exactly these merged pull requests,
// in this order, and no merged_pull_requests member where want is empty.
func wantMergedPullRequests(t *testing.T, handler http.Handler, key string, want ...map[string]any) {
	t.Helper()
	got, held := readIssueAnswer(t, handler, key)["merged_pull_requests"]
	if len(want) == 0 {
		if held {
			t.Fatalf("the read of %s carries merged_pull_requests %v, want no field", key, got)
		}
		return
	}
	wanted := make([]any, len(want))
	for index, answer := range want {
		wanted[index] = answer
	}
	if !reflect.DeepEqual(got, wanted) {
		t.Fatalf("the read of %s lists the merged pull requests\n%v\nwant\n%v", key, got, wanted)
	}
}

// An issue's read names its pull request (R22 of dispatch://INFRA-6229): of the rows
// pull_request_heads attributes to the issue, the open one with the highest number first, else
// the one that merged last (missing merge times last), else the closed one with the highest number.
// It reads the row's repository, number, state and address, which is the stored url, or the one
// built from the repository and the number where the row stores none, and, for a merged row, the
// merge commit and the merger the row holds. An issue with none carries no field, and the answer's
// other fields are what they were before the read named one.
func TestIssueDetailsPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	base := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	at := func(hours int) *time.Time {
		moment := base.Add(time.Duration(hours) * time.Hour)
		return &moment
	}
	address := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	commit := func(number int) string { return fmt.Sprintf("%040x", number) }

	t.Run("an issue with no pull request has no pull_request field", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work with no pull request yet")
		wantNoPullRequest(t, handler, key)
	})

	t.Run("an attributed open pull request reads its repository, number, state and address", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work with one open pull request")
		// The stored address keeps GitHub's own spelling of the repository, which the row's key
		// does not, so the answer shows the address is the one the row stores.
		writePullRequestHeads(t, database, pullRequestHead{
			repo: "acme/widgets", number: 41, state: "open", issue: key,
			url: "https://github.com/Acme/Widgets/pull/41", eventAt: at(0),
		})
		wantPullRequest(t, handler, key, pullRequestAnswer("acme/widgets", 41, "open", "https://github.com/Acme/Widgets/pull/41"))
	})

	t.Run("an open pull request comes before a newer merged one", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work reopened after a merge")
		const repo = "acme/open-first"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 12, state: "open", issue: key, url: address(repo, 12), eventAt: at(0)},
			pullRequestHead{repo: repo, number: 13, state: "merged", issue: key, url: address(repo, 13), eventAt: at(1), mergedAt: at(1)},
		)
		wantPullRequest(t, handler, key, pullRequestAnswer(repo, 12, "open", address(repo, 12)))
	})

	t.Run("of two merged pull requests the one merged last is read, though the other's event_at is newer", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work merged twice")
		const repo = "acme/merged-twice"
		// The earlier merge has the higher number and a later edit, so sorting by number or
		// event_at first would pick it.
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 20, state: "merged", issue: key, url: address(repo, 20), eventAt: at(1), mergedAt: at(1),
				mergeCommit: commit(20), mergedBy: "sjawhar"},
			pullRequestHead{repo: repo, number: 21, state: "merged", issue: key, url: address(repo, 21), eventAt: at(2), mergedAt: at(0),
				mergeCommit: commit(21), mergedBy: "legion-implementer[bot]"},
		)
		wantPullRequest(t, handler, key, mergedAnswer(repo, 20, address(repo, 20), commit(20), personMerger("sjawhar")))
	})

	t.Run("of two open pull requests the higher number is read, though the other's event_at is newer", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work with two open pull requests")
		const repo = "acme/open-twice"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 22, state: "open", issue: key, url: address(repo, 22), eventAt: at(1)},
			pullRequestHead{repo: repo, number: 23, state: "open", issue: key, url: address(repo, 23), eventAt: at(0)},
		)
		wantPullRequest(t, handler, key, pullRequestAnswer(repo, 23, "open", address(repo, 23)))
	})

	t.Run("a closed pull request is read only where no open or merged one is", func(t *testing.T) {
		const repo = "acme/closed-last"
		besideMerged := createOutcomeIssue(t, handler, "PULL", "A newer closed pull request beside a merged one")
		besideOpen := createOutcomeIssue(t, handler, "PULL", "A newer closed pull request beside an open one")
		closedOnly := createOutcomeIssue(t, handler, "PULL", "Two closed pull requests and nothing else")
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 31, state: "closed", issue: besideMerged, url: address(repo, 31), eventAt: at(2)},
			pullRequestHead{repo: repo, number: 30, state: "merged", issue: besideMerged, url: address(repo, 30), eventAt: at(0), mergedAt: at(0),
				mergeCommit: commit(30), mergedBy: "legion-implementer[bot]"},
			pullRequestHead{repo: repo, number: 33, state: "closed", issue: besideOpen, url: address(repo, 33), eventAt: at(2)},
			pullRequestHead{repo: repo, number: 32, state: "open", issue: besideOpen, url: address(repo, 32), eventAt: at(0)},
			pullRequestHead{repo: repo, number: 34, state: "closed", issue: closedOnly, url: address(repo, 34), eventAt: at(1)},
			pullRequestHead{repo: repo, number: 35, state: "closed", issue: closedOnly, url: address(repo, 35), eventAt: at(0)},
		)
		wantPullRequest(t, handler, besideMerged, mergedAnswer(repo, 30, address(repo, 30), commit(30), botMerger("legion-implementer[bot]", nil)))
		wantPullRequest(t, handler, besideOpen, pullRequestAnswer(repo, 32, "open", address(repo, 32)))
		wantPullRequest(t, handler, closedOnly, pullRequestAnswer(repo, 35, "closed", address(repo, 35)))
	})

	t.Run("a merged pull request with no merged_at comes after one with a merge time", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "A merged pull request without a merge time beside one with a time")
		const repo = "acme/undated"
		// The undated merge has the higher number and newer event, so all three orders
		// (nulls first, number first, and event_at first) would pick it. The dated one's row holds
		// no merge commit and no merger, so the answer names neither.
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 40, state: "merged", issue: key, url: address(repo, 40), eventAt: at(0), mergedAt: at(0)},
			pullRequestHead{repo: repo, number: 41, state: "merged", issue: key, url: address(repo, 41), eventAt: at(1)},
		)
		wantPullRequest(t, handler, key, mergedAnswer(repo, 40, address(repo, 40), "", nil))
	})

	t.Run("of two merged pull requests with one merge time the higher number is read", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Two pull requests merged at the same time")
		const repo = "acme/merge-time-tie"
		mergedAt := at(0)
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 50, state: "merged", issue: key, url: address(repo, 50), eventAt: at(2), mergedAt: mergedAt},
			pullRequestHead{repo: repo, number: 51, state: "merged", issue: key, url: address(repo, 51), eventAt: at(1), mergedAt: mergedAt,
				mergeCommit: commit(51), mergedBy: "sjawhar"},
		)
		wantPullRequest(t, handler, key, mergedAnswer(repo, 51, address(repo, 51), commit(51), personMerger("sjawhar")))
	})

	t.Run("at a past time the read leaves pull_request out and names it in Dispatch-As-Of-Absent, though a pull request is attributed now", func(t *testing.T) {
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		createReferenceAPIProject(t, handler, "PULL")
		key := createOutcomeIssue(t, handler, "PULL", "Work with an open pull request at a cut")
		const repo, number = "acme/at-cut", 52
		url := address(repo, number)
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: number, state: "open", issue: key, url: url, eventAt: at(0)},
			pullRequestHead{repo: repo, number: 53, state: "merged", issue: key, url: address(repo, 53), eventAt: at(0), mergedAt: at(0),
				mergeCommit: commit(53), mergedBy: "sjawhar"},
		)
		settleServed(t, served)
		cut := databaseCut(t, database)

		response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, "/api/v1/issues/"+key, cut), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the issue read at the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		body := decodeBody[map[string]any](t, response)
		for _, member := range []string{"pull_request", "merged_pull_requests"} {
			if got, held := body[member]; held {
				t.Errorf("the issue read at the cut carries %s %v, want no field", member, got)
			}
		}
		absent := absentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
		for _, pointer := range []string{"/pull_request", "/merged_pull_requests"} {
			if !slices.Contains(absent, pointer) {
				t.Errorf("%s = %q, want it to name %s", contracts.DispatchAsOfAbsentHeader, absent, pointer)
			}
		}
		wantPullRequest(t, handler, key, pullRequestAnswer(repo, number, "open", url))
		wantMergedPullRequests(t, handler, key, mergedAnswer(repo, 53, address(repo, 53), commit(53), personMerger("sjawhar")))
	})

	t.Run("a pull request with no stored address reads https://github.com/<repo>/pull/<number>", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "A pull request whose event named no address")
		writePullRequestHeads(t, database, pullRequestHead{
			repo: "acme/no-address", number: 77, state: "open", issue: key, eventAt: at(0),
		})
		wantPullRequest(t, handler, key, pullRequestAnswer("acme/no-address", 77, "open", "https://github.com/acme/no-address/pull/77"))
	})

	t.Run("a pull request attributed to another issue is not read", func(t *testing.T) {
		const repo = "acme/two-issues"
		merged := createOutcomeIssue(t, handler, "PULL", "The issue whose pull request merged")
		open := createOutcomeIssue(t, handler, "PULL", "Another issue whose pull request is open")
		none := createOutcomeIssue(t, handler, "PULL", "An issue in the same repository with no pull request")
		// The other issue's pull request and one attributed to nobody are open and newer, so a
		// read that took every row of the repository, or every row, would read one of them.
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 80, state: "merged", issue: merged, url: address(repo, 80), eventAt: at(0), mergedAt: at(0),
				mergeCommit: commit(80), mergedBy: "sjawhar"},
			pullRequestHead{repo: repo, number: 81, state: "open", issue: open, url: address(repo, 81), eventAt: at(1)},
			pullRequestHead{repo: repo, number: 82, state: "open", url: address(repo, 82), eventAt: at(2)},
		)
		wantPullRequest(t, handler, merged, mergedAnswer(repo, 80, address(repo, 80), commit(80), personMerger("sjawhar")))
		wantPullRequest(t, handler, open, pullRequestAnswer(repo, 81, "open", address(repo, 81)))
		wantNoPullRequest(t, handler, none)
	})

	t.Run("the answer's other fields are unchanged", func(t *testing.T) {
		// The issue holds one of everything the read answers, so every statement of its batches
		// runs beside the new ones.
		fixture := buildFullIssueRead(t, handler)
		before := readIssueAnswer(t, handler, fixture.key)
		if keys := slices.Sorted(maps.Keys(before)); !slices.Equal(keys, issueReadKeysWithoutPullRequest) {
			t.Fatalf("the read of %s with no pull request answers the keys\n%q\nwant\n%q",
				fixture.key, keys, issueReadKeysWithoutPullRequest)
		}
		const repo = "acme/batch"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 90, state: "open", issue: fixture.key, url: address(repo, 90), eventAt: at(0)},
			pullRequestHead{repo: repo, number: 89, state: "merged", issue: fixture.key, url: address(repo, 89), eventAt: at(0), mergedAt: at(0),
				mergeCommit: commit(89), mergedBy: "sjawhar"},
		)
		after := readIssueAnswer(t, handler, fixture.key)
		want := append(slices.Clone(issueReadKeysWithoutPullRequest), "merged_pull_requests", "pull_request")
		slices.Sort(want)
		if keys := slices.Sorted(maps.Keys(after)); !slices.Equal(keys, want) {
			t.Fatalf("the read of %s with an open and a merged pull request answers the keys\n%q\nwant those of the read without one, merged_pull_requests and pull_request\n%q",
				fixture.key, keys, want)
		}
		delete(after, "pull_request")
		delete(after, "merged_pull_requests")
		for key, value := range before {
			if !reflect.DeepEqual(after[key], value) {
				t.Errorf("the read of %s answers %s = %v once it names a pull request, and %v before", fixture.key, key, after[key], value)
			}
		}
	})
}

// capturedPullsDir holds the GitHub answers captured for the merge tests (its README.md says how
// each was captured): the server and its tests read one capture of each shape.
const capturedPullsDir = "../delivery/testdata/github-pulls"

// capturedRepo is the repository those answers were read from.
const capturedRepo = "cybermonklabs/legion"

// capturedPullBytes is the captured GitHub answer name, as GitHub gave it.
func capturedPullBytes(t testing.TB, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(capturedPullsDir, name))
	if err != nil {
		t.Fatalf("read the captured %s: %v", name, err)
	}
	return raw
}

// capturedPullObject is the captured answer name decoded as a webhook body's objects are.
func capturedPullObject(t testing.TB, name string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(capturedPullBytes(t, name), &object); err != nil {
		t.Fatalf("decode the captured %s: %v", name, err)
	}
	return object
}

// capturedPullFacts is what a test reads of a captured pull request to say what the issue's read
// answers.
type capturedPullFacts struct {
	Number         int        `json:"number"`
	HTMLURL        string     `json:"html_url"`
	CreatedAt      time.Time  `json:"created_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
}

func capturedFacts(t testing.TB, name string) capturedPullFacts {
	t.Helper()
	var facts capturedPullFacts
	if err := json.Unmarshal(capturedPullBytes(t, name), &facts); err != nil {
		t.Fatalf("decode the captured %s: %v", name, err)
	}
	return facts
}

// pullRequestBus is the way a `pull_request` webhook of GitHub's reaches pull_request_heads in the
// server: a NATS server of the test's own, the delivery intakes on it (delivery.StartIntakes) and
// a publisher that owns the notification stream, as Envoy's webhook does. The intakes' GitHub
// fails the test on any request: a captured body is longer than an envelope carries, so the head
// write attributes from nothing and reads nothing.
type pullRequestBus struct {
	publisher *bus.Client
	sent      int
}

func startPullRequestBus(t *testing.T, database *store.Store) *pullRequestBus {
	t.Helper()
	_, natsURL := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	github := appClientOf(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) }})
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, database.Pool, leases, github, events.NewBroker(), nil, nil, delivery.NewAttributor(refs.Renames{}), nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	testwait.UntilPolling(t, 50*time.Millisecond, "the delivery intake to bind its durable", func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return fmt.Sprint(err), err == nil && info.PushBound
	})
	return &pullRequestBus{publisher: publisher}
}

// publish sends the `pull_request` webhook GitHub sends for action on the captured pull request
// name through the listener's own writer (contracts.GithubEnvelopes), and returns once the
// delivery intake has acknowledged every envelope the stream holds. The body is captured objects
// alone: the pull request, the repository and, as the sender, the merger, else the author.
func (b *pullRequestBus) publish(t *testing.T, name, action string) {
	t.Helper()
	pull := capturedPullObject(t, name)
	sender := pull["merged_by"]
	if sender == nil {
		sender = pull["user"]
	}
	body := map[string]any{
		"action": action, "number": pull["number"], "pull_request": pull,
		"repository": capturedPullObject(t, "repository.json"), "sender": sender,
	}
	b.sent++
	id := fmt.Sprintf("pull-request-%d", b.sent)
	published := false
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: id, Body: body, EventID: "event-" + id, TraceID: "trace-" + id,
	}, "@legion") {
		if !strings.Contains(item.Payload, `"kind":"pr"`) {
			continue
		}
		if err := item.Validate(); err != nil {
			t.Fatalf("the envelope of %s %s: %v", action, name, err)
		}
		if err := b.publisher.Publish(item); err != nil {
			t.Fatalf("publish %s: %v", item.Topic, err)
		}
		published = true
	}
	if !published {
		t.Fatalf("the listener's writer makes no pull request envelope of %s %s", action, name)
	}
	stream, err := b.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	last := stream.State.LastSeq
	testwait.UntilPolling(t, 50*time.Millisecond, fmt.Sprintf("the delivery intake to acknowledge through stream sequence %d", last), func() (string, bool) {
		info, err := b.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack_floor=%d pending=%d ack_pending=%d", info.AckFloor.Stream, info.NumPending, info.NumAckPending),
			info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= last
	})
}

// appClientOf is a GitHub App client, signed with a key made for the test, of the GitHub stand-in
// spec describes.
func appClientOf(t *testing.T, spec githubtest.Spec) *githubapp.Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}, githubtest.Server(t, spec))
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	return client
}

// A merged pull request names its merge commit and its merger, both as GitHub's `pull_request`
// event gave them, through the listener's own writer and Dispatch's envelope intake: a person's
// merge (6553) names the login, an App's (6944) the account with its bot mark, an open pull
// request (the captured open one) neither, and a merged row with no merger its commit alone. A
// later observation that names no merger keeps the one the row holds. Each pull request is first
// stored open and attributed to its issue, as its opening event would leave it.
func TestAMergedPullRequestNamesItsMergeCommitAndMerger(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	events := startPullRequestBus(t, database)
	opened := func(name string) (string, capturedPullFacts) {
		t.Helper()
		facts := capturedFacts(t, name)
		key := createOutcomeIssue(t, handler, "PULL", "The work of pull request "+fmt.Sprint(facts.Number))
		writePullRequestHeads(t, database, pullRequestHead{
			repo: capturedRepo, number: facts.Number, state: "open", issue: key, url: facts.HTMLURL, eventAt: &facts.CreatedAt,
		})
		return key, facts
	}

	person, personFacts := opened("6553.json")
	events.publish(t, "6553.json", "closed")
	wantPullRequest(t, handler, person, mergedAnswer(capturedRepo, personFacts.Number, personFacts.HTMLURL,
		personFacts.MergeCommitSHA, personMerger("sjawhar")))

	bot, botFacts := opened("6944.json")
	events.publish(t, "6944.json", "closed")
	wantPullRequest(t, handler, bot, mergedAnswer(capturedRepo, botFacts.Number, botFacts.HTMLURL,
		botFacts.MergeCommitSHA, botMerger("legion-implementer[bot]", nil)))

	open, openFacts := opened("open.json")
	events.publish(t, "open.json", "opened")
	wantPullRequest(t, handler, open, pullRequestAnswer(capturedRepo, openFacts.Number, "open", openFacts.HTMLURL))
	wantMergedPullRequests(t, handler, open)

	noMerger := createOutcomeIssue(t, handler, "PULL", "A merge the row names no merger for")
	mergedAt := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	const commit = "4545454545454545454545454545454545454545"
	writePullRequestHeads(t, database, pullRequestHead{
		repo: "acme/no-merger", number: 45, state: "merged", issue: noMerger, url: "https://github.com/acme/no-merger/pull/45",
		eventAt: &mergedAt, mergedAt: &mergedAt, mergeCommit: commit,
	})
	wantPullRequest(t, handler, noMerger, mergedAnswer("acme/no-merger", 45, "https://github.com/acme/no-merger/pull/45", commit, nil))

	// merged-null.json is 6553.json with no merger (its README.md): an edit of that pull request
	// whose observation names none keeps the merger the row holds.
	events.publish(t, "merged-null.json", "edited")
	wantPullRequest(t, handler, person, mergedAnswer(capturedRepo, personFacts.Number, personFacts.HTMLURL,
		personFacts.MergeCommitSHA, personMerger("sjawhar")))
}

// mergerModel is the model each merger run of these tests names.
const mergerModel = "anthropic/claude-opus-5"

// stepRun records one run of issue in role, started at start and ended at end with result,
// naming session where it is not empty, as the Legion daemon records a run: a start with no
// session, and an end. It answers the run's id.
func stepRun(t *testing.T, handler http.Handler, issue, role, result, session string, start, end time.Time) string {
	t.Helper()
	id := uuid.NewString()
	identity := withFields(stepIdentity(daemonSessionOf(projectOfIssue(issue))), map[string]any{"role": role})
	putStepOK(t, handler, issue, id, withFields(identity, map[string]any{"agent": "legion-test-" + role, "started_at": start}))
	ended := map[string]any{"result": result, "ended_at": end, "model": mergerModel}
	if session != "" {
		ended["session"] = session
	}
	putStepOK(t, handler, issue, id, withFields(identity, ended))
	return id
}

// childIssue files an issue under parent as alice and answers its key.
func childIssue(t *testing.T, handler http.Handler, project, parent, title string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "parent": parent, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the child %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[testIssueWithSuggestions](t, response).Key
}

// Every merge of an issue names its merger, the earlier merge of an issue reopened after it
// included, whose pull request the read's pull_request does not select: merged_pull_requests lists
// every merged pull request attributed to the issue, the newest merge first, each with its own
// merge commit and merger, and a bot's merge the session of its passed merger run. An issue with no
// merge lists none.
func TestEveryMergeOfTheIssueNamesItsMerger(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	base := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	at := func(hours int) *time.Time {
		moment := base.Add(time.Duration(hours) * time.Hour)
		return &moment
	}
	address := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	commit := func(number int) string { return fmt.Sprintf("%040x", number) }
	const bot, session = "legion-implementer[bot]", "session-merger-everymerge"

	t.Run("an issue reopened after a bot's merge names that merge's session", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work reopened after a merge")
		const repo = "acme/reopened"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 11, state: "merged", issue: key, url: address(repo, 11), eventAt: at(0), mergedAt: at(0),
				mergeCommit: commit(11), mergedBy: bot},
			pullRequestHead{repo: repo, number: 12, state: "open", issue: key, url: address(repo, 12), eventAt: at(2)},
		)
		run := stepRun(t, handler, key, "merger", "passed", session, at(0).Add(-time.Minute), at(0).Add(time.Minute))
		wantPullRequest(t, handler, key, pullRequestAnswer(repo, 12, "open", address(repo, 12)))
		wantMergedPullRequests(t, handler, key,
			mergedAnswer(repo, 11, address(repo, 11), commit(11), botMerger(bot, runSession(session, run, key, mergerModel))))
	})

	t.Run("of two merges each names its own commit and merger, the newest first", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work merged twice")
		const repo = "acme/merged-twice"
		writePullRequestHeads(t, database,
			pullRequestHead{repo: repo, number: 20, state: "merged", issue: key, url: address(repo, 20), eventAt: at(1), mergedAt: at(1),
				mergeCommit: commit(20), mergedBy: "sjawhar"},
			pullRequestHead{repo: repo, number: 21, state: "merged", issue: key, url: address(repo, 21), eventAt: at(2), mergedAt: at(0),
				mergeCommit: commit(21), mergedBy: bot},
		)
		run := stepRun(t, handler, key, "merger", "passed", session, at(0).Add(-time.Minute), at(0).Add(time.Minute))
		wantPullRequest(t, handler, key, mergedAnswer(repo, 20, address(repo, 20), commit(20), personMerger("sjawhar")))
		wantMergedPullRequests(t, handler, key,
			mergedAnswer(repo, 20, address(repo, 20), commit(20), personMerger("sjawhar")),
			mergedAnswer(repo, 21, address(repo, 21), commit(21), botMerger(bot, runSession(session, run, key, mergerModel))))
	})

	t.Run("an issue with no merge lists none", func(t *testing.T) {
		key := createOutcomeIssue(t, handler, "PULL", "Work not merged yet")
		writePullRequestHeads(t, database,
			pullRequestHead{repo: "acme/not-merged", number: 30, state: "open", issue: key, url: address("acme/not-merged", 30), eventAt: at(0)})
		wantMergedPullRequests(t, handler, key)
		wantMergedPullRequests(t, handler, createOutcomeIssue(t, handler, "PULL", "Work with no pull request"))
	})
}

// A merge names its merger: a person by login, whatever run holds the merge's time; an App's
// account with its bot mark, and the agent session of the one run of the pull request's own issue
// that has role merger, ended passed, names its session and holds the merge's time between its
// start and its end, both bounds inclusive, with that run's id and model. No such run, two, a run
// of another role, a failed or a stopped one, one whose record names no session, one that starts
// after the merge or ends before it, and a run of a child of the issue give no session. And a
// merged row an older build stored with no merger and no merge facts reads all of them after the
// merger fill, a step of the delivery reconcile's pass, has read GitHub for it.
func TestTheMergerIsThePersonOrThePassedMergerRun(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "PULL")
	mergedAt := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	before, after := mergedAt.Add(-time.Hour), mergedAt.Add(time.Hour)
	const bot, session, other = "legion-implementer[bot]", "session-merger-s", "session-merger-other"
	type run struct {
		role, result, session string
		start, end            time.Time
		child                 bool
	}
	passed := func(start, end time.Time) run { return run{"merger", "passed", session, start, end, false} }
	for index, row := range []struct {
		name, merger string
		runs         []run
		session      bool
	}{
		{"a person merges while a passed merger run holds merged_at", "sjawhar", []run{passed(before, after)}, false},
		{"a bot and one passed merger run", bot, []run{passed(before, after)}, true},
		{"a bot and no run", bot, nil, false},
		{"a bot and two passed merger runs", bot, []run{passed(before, after), {"merger", "passed", other, before, after, false}}, false},
		{"a bot and only a run of another role", bot, []run{{"implementer", "passed", session, before, after, false}}, false},
		{"a bot and one failed merger run", bot, []run{{"merger", "failed", session, before, after, false}}, false},
		{"a bot and one stopped merger run", bot, []run{{"merger", "stopped", session, before, after, false}}, false},
		{"a bot and a passed merger run whose record names no session", bot, []run{{"merger", "passed", "", before, after, false}}, false},
		{"a bot and a passed merger run that starts after merged_at", bot, []run{passed(after, after.Add(time.Hour))}, false},
		{"a bot and a passed merger run that ends before merged_at", bot, []run{passed(before.Add(-time.Hour), before)}, false},
		{"a bot merge on a parent whose one passed merger run is its child's", bot, []run{{"merger", "passed", session, before, after, true}}, false},
		{"a bot and a passed merger run whose end is merged_at", bot, []run{passed(before, mergedAt)}, true},
		{"a bot and a passed merger run whose start is merged_at", bot, []run{passed(mergedAt, after)}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := createOutcomeIssue(t, handler, "PULL", row.name)
			repo, number := fmt.Sprintf("acme/merger-%d", index), 100+index
			url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
			commit := fmt.Sprintf("%040x", number)
			writePullRequestHeads(t, database, pullRequestHead{
				repo: repo, number: number, state: "merged", issue: key, url: url, eventAt: &mergedAt, mergedAt: &mergedAt,
				mergeCommit: commit, mergedBy: row.merger,
			})
			var runs []string
			for _, made := range row.runs {
				issue := key
				if made.child {
					issue = childIssue(t, handler, "PULL", key, "A child of "+row.name)
				}
				runs = append(runs, stepRun(t, handler, issue, made.role, made.result, made.session, made.start, made.end))
			}
			merger := personMerger(row.merger)
			if row.merger == bot {
				var named map[string]any
				if row.session {
					named = runSession(session, runs[0], key, mergerModel)
				}
				merger = botMerger(bot, named)
			}
			want := mergedAnswer(repo, number, url, commit, merger)
			wantPullRequest(t, handler, key, want)
			wantMergedPullRequests(t, handler, key, want)
		})
	}

	t.Run("a bot's merge read back after the merger fill", func(t *testing.T) {
		t.Parallel()
		// A server of its own: the reconcile's pass reads every stored pull request it owes a read,
		// and the other rows of this test are none of this GitHub's.
		handler, database := newTestHandlerWithStore(t)
		createReferenceAPIProject(t, handler, "PULL")
		key := createOutcomeIssue(t, handler, "PULL", "A merge stored before the merger was")
		facts := capturedFacts(t, "6944.json")
		const repo, number = "acme/filled", 6944
		// A row an older build left: merged, read by the reconcile's head pass at this rule, with no
		// merger, no merge time and no merge commit.
		if _, err := database.Pool.Exec(t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, url, event_at,
				checked_at, attribution_rule)
			values ($1, $2, $3, 'legion/work', 'main', 'merged', $4, $5, now(), now(), $6)
		`, repo, number, fmt.Sprintf("%040d", number), key, facts.HTMLURL, delivery.AttributionRuleVersion); err != nil {
			t.Fatalf("store the older row: %v", err)
		}
		run := stepRun(t, handler, key, "merger", "passed", session, facts.MergedAt.Add(-time.Minute), facts.MergedAt.Add(time.Minute))
		github := appClientOf(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo+"/installation":
				fmt.Fprint(w, `{"id":1,"permissions":{"contents":"read","pull_requests":"read"}}`)
			case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"token":"ghs_fill","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			case r.Method == http.MethodGet && r.URL.Path == fmt.Sprintf("/repos/%s/pulls/%d", repo, number):
				_, _ = w.Write(capturedPullBytes(t, "6944.json"))
			default:
				githubtest.Unexpected(t, w, r)
			}
		}})
		leases := storetest.Leases(t, database.Pool)
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan struct{})
		go func() {
			defer close(ran)
			delivery.NewReconcile(database.Pool, github, events.NewBroker(), delivery.NewAttributor(refs.Renames{})).
				FirstPassAtStart().Run(ctx, leases)
		}()
		t.Cleanup(func() {
			cancel()
			<-ran
		})
		testwait.UntilPolling(t, 50*time.Millisecond, "the merger fill to fill the row", func() (string, bool) {
			var mergedBy *string
			err := database.Pool.QueryRow(ctx, `select merged_by from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&mergedBy)
			return fmt.Sprint(mergedBy, err), err == nil && mergedBy != nil
		})
		url := facts.HTMLURL
		wantPullRequest(t, handler, key, mergedAnswer(repo, number, url, facts.MergeCommitSHA,
			botMerger(bot, runSession(session, run, key, mergerModel))))
	})
}
