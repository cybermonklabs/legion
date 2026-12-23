package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The messages of cipher's GitHub Event Streams subscriber, on
// notifications.github.<owner>.<name>.stream.<number>.<type>: GitHub's five event types with source
// github, whose payload is GitHub's CloudEvent, and cipher's own `read` and `unwatched` with source
// envoy.

// cipherStreamSources is the source cipher publishes each stream type under, written out here
// rather than read from the decoder's table, so a change of that table fails the test.
var cipherStreamSources = map[string]string{
	"merge_conflict": "github", "head_changed": "github", "state_changed": "github", "review_submitted": "github",
	"check_suite_status_changed": "github", "read": "envoy", "unwatched": "envoy",
}

// streamReadFields is the payload of a `.read`: cipher's read of the pull request.
func streamReadFields() map[string]any {
	return map[string]any{"why": "subscribed", "read_at": "2026-12-20T03:00:00.123Z", "head_sha": "head-7", "base_ref": "main",
		"base_sha": "base-7", "state": "open", "merged": false, "draft": true, "mergeable": true, "mergeable_state": "clean",
		"reviews_requested": 2}
}

// streamCloudEvent is the payload of one of GitHub's stream events of type: its CloudEvent, which
// names the pull request by its API URL alone.
func streamCloudEvent(eventType string) map[string]any {
	return map[string]any{"specversion": "1.0", "id": "sse-7", "source": "https://api.github.com", "type": "com.github.pull_request." + eventType + ".v1",
		"time": "2026-12-20T03:01:00Z", "data": map[string]any{"api_url": "https://api.github.com/repos/sjawhar/legion/pulls/7"}}
}

// streamUnwatchedFields is the payload of an `.unwatched`.
func streamUnwatchedFields() map[string]any {
	return map[string]any{"reason": "until_reached", "at": "2026-12-20T03:02:00Z"}
}

// streamAnyFields is one payload every stream type reads as its own: a CloudEvent with a read's
// and an unwatched's fields beside its own.
func streamAnyFields() map[string]any {
	fields := streamCloudEvent("merge_conflict")
	for key, value := range streamReadFields() {
		fields[key] = value
	}
	for key, value := range streamUnwatchedFields() {
		fields[key] = value
	}
	return fields
}

// streamEnvelope is the Envoy envelope of id from source carrying fields as its payload.
func streamEnvelope(t *testing.T, id, source string, fields map[string]any) []byte {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal the stream payload: %v", err)
	}
	return envelopeJSON(t, id, source, string(payload))
}

// wantStreamRead is the fact streamReadFields decodes to for sjawhar/legion#7.
var wantStreamRead = PullRequestStreamRead{Repo: "sjawhar/legion", Number: 7, Why: "subscribed",
	ReadAt: time.Date(2026, 12, 20, 3, 0, 0, 123_000_000, time.UTC), HeadSHA: "head-7", BaseRef: "main", BaseSHA: "base-7",
	State: "open", Draft: true, Mergeable: new(true), MergeableState: "clean", ReviewsRequested: new(2)}

// Each stream fact the daemon understands must reach its real consumer and handler.
func TestTheDaemonReceivesEachNamedGitHubStreamFact(t *testing.T) {
	t.Parallel()
	const prefix = "notifications.github.sjawhar.legion.stream.7."
	rows := []struct {
		kind, id, source string
		fields           map[string]any
		want             Fact
	}{
		{"read", "stream-read-1", "envoy", streamReadFields(), wantStreamRead},
		{"merge_conflict", "stream-conflict-1", "github", streamCloudEvent("merge_conflict"), PullRequestConflictSeen{
			Repo: "sjawhar/legion", Number: 7, EventID: "stream-conflict-1-source",
			At: time.Date(2026, 12, 20, 3, 1, 0, 0, time.UTC),
		}},
		{"unwatched", "stream-unwatched-1", "envoy", streamUnwatchedFields(), PullRequestUnwatched{
			Repo: "sjawhar/legion", Number: 7, Reason: "until_reached",
			At: time.Date(2026, 12, 20, 3, 2, 0, 0, time.UTC),
		}},
	}

	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&logtest.Buffer{})
	applied := make(chan Fact, 4)
	stop := startConsume(t, js, spec, pool, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		select {
		case applied <- fact:
		default:
		}
		return Result{}, nil
	}))
	defer stop()
	ctx := testwait.Context(t)
	consumer, err := stream.Consumer(ctx, githubConsumerName(spec.Project))
	if err != nil {
		t.Fatalf("find the daemon's GitHub consumer: %v", err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		t.Fatalf("read the daemon's GitHub consumer: %v", err)
	}
	if !slices.Contains(info.Config.FilterSubjects, "notifications.github.sjawhar.legion.stream.>") {
		t.Fatal("the daemon's GitHub consumer does not name the repository's stream kind")
	}
	for _, row := range rows {
		t.Run(row.kind, func(t *testing.T) {
			subject := prefix + row.kind
			data := streamEnvelope(t, row.id, row.source, row.fields)
			decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, data, nil)
			if err != nil || !reflect.DeepEqual(decoded.Fact, row.want) || len(decoded.Unread) != 0 {
				t.Fatalf("decode %s = %#v (unread %v), %v; want %#v", subject, decoded.Fact, decoded.Unread, err, row.want)
			}
			sent := publish(t, js, subject, data)
			if fact := testwait.Receive(t, subject+" to reach the handler", applied); !reflect.DeepEqual(fact, row.want) {
				t.Fatalf("the handler was given %#v, want %#v", fact, row.want)
			}
			assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), sent)
		})
	}
	if records := intakeRecords(t, pool); len(records) != 0 {
		t.Fatalf("intake_failures holds %+v, want no failure or give-up", records)
	}
}

// A stream subject names its pull request: the repository is the heard repository whose subject
// prefix (GitHubRepositoryPrefix) is the subject's, matched without case as GitHub matches owner
// and repository names and named as the daemon hears it, the number is the sixth token and the
// type the seventh. The payloads name no repository and no number. Two heard repositories with one
// prefix, whose names differ only where one holds a dot and the other an underscore, leave the
// subject ambiguous: it is refused, and the intake gives it up with that reason. A subject under no
// heard repository's prefix is no fact, as a webhook event of a repository the daemon does not hear
// is.
func TestTheStreamSubjectNamesTheRepository(t *testing.T) {
	t.Parallel()
	heard := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("Acme/Widgets.Go")}
	envoy := streamEnvelope(t, "stream-names", "envoy", streamAnyFields())
	for _, tc := range []struct {
		subject string
		want    Fact
	}{
		{"notifications.github.Acme.Widgets_Go.stream.12.read", PullRequestStreamRead{Repo: "Acme/Widgets.Go", Number: 12, Why: "subscribed",
			ReadAt: wantStreamRead.ReadAt, HeadSHA: "head-7", BaseRef: "main", BaseSHA: "base-7", State: "open", Draft: true,
			Mergeable: new(true), MergeableState: "clean", ReviewsRequested: new(2)}},
		{"notifications.github.sjawhar.legion.stream.345.unwatched", PullRequestUnwatched{Repo: "sjawhar/legion", Number: 345,
			Reason: "until_reached", At: time.Date(2026, 12, 20, 3, 2, 0, 0, time.UTC)}},
		{"notifications.github.SJawhar.Legion.stream.8.unwatched", PullRequestUnwatched{Repo: "sjawhar/legion", Number: 8,
			Reason: "until_reached", At: time.Date(2026, 12, 20, 3, 2, 0, 0, time.UTC)}},
	} {
		decoded, err := decodeMessage(tc.subject, "CAPTURE", heard, nil, envoy, nil)
		if err != nil || !reflect.DeepEqual(decoded.Fact, tc.want) {
			t.Errorf("decode %s = %#v, %v; want %#v", tc.subject, decoded.Fact, err, tc.want)
		}
	}
	conflict := streamEnvelope(t, "stream-names-conflict", "github", streamCloudEvent("merge_conflict"))
	want := PullRequestConflictSeen{Repo: "sjawhar/legion", Number: 9, EventID: "stream-names-conflict-source", At: time.Date(2026, 12, 20, 3, 1, 0, 0, time.UTC)}
	if decoded, err := decodeMessage("notifications.github.sjawhar.legion.stream.9.merge_conflict", "CAPTURE", heard, nil, conflict, nil); err != nil ||
		!reflect.DeepEqual(decoded.Fact, want) {
		t.Errorf("decode the conflict = %#v, %v; want %#v", decoded.Fact, err, want)
	}
	// GitHub's CloudEvent is GitHub's to change: a time that does not read, or a payload that is no
	// object, costs the conflict its time alone, named unread.
	untimed, err := json.Marshal(map[string]any{"specversion": "1.0", "id": "sse-9", "time": "yesterday"})
	if err != nil {
		t.Fatal(err)
	}
	for name, payload := range map[string]string{"an unreadable time": string(untimed), "a payload that is no object": `"conflict"`} {
		decoded, err := decodeMessage("notifications.github.sjawhar.legion.stream.9.merge_conflict", "CAPTURE", heard, nil,
			envelopeJSON(t, "stream-names-conflict", "github", payload), nil)
		if err != nil || !reflect.DeepEqual(decoded.Fact, PullRequestConflictSeen{Repo: "sjawhar/legion", Number: 9, EventID: "stream-names-conflict-source"}) ||
			!slices.Equal(decoded.Unread, []string{"time"}) {
			t.Errorf("decode the conflict with %s = %#v (unread %v), %v; want the conflict with no time and time unread", name, decoded.Fact, decoded.Unread, err)
		}
	}
	// No heard repository's prefix: another repository, and one whose name a heard one's begins
	// with.
	for _, subject := range []string{"notifications.github.acme.other.stream.7.read", "notifications.github.sjawhar.legion_x.stream.7.read"} {
		if decoded, err := decodeMessage(subject, "CAPTURE", heard, nil, envoy, nil); err != nil || decoded.Fact != nil {
			t.Errorf("decode %s = %#v, %v; want no fact: it names no heard repository", subject, decoded.Fact, err)
		}
	}
	// A subject whose tokens after `stream` are not a number and a type is no stream subject cipher
	// publishes.
	for _, subject := range []string{"notifications.github.sjawhar.legion.stream", "notifications.github.sjawhar.legion.stream.7",
		"notifications.github.sjawhar.legion.stream.7.read.more", "notifications.github.sjawhar.legion.stream.x.read",
		"notifications.github.sjawhar.legion.stream.0.read", "notifications.github.sjawhar.legion.stream.07.read",
		"notifications.github.sjawhar.legion.stream.1234567890.read", "notifications.github.sjawhar.legion.stream.7."} {
		if decoded, err := decodeMessage(subject, "CAPTURE", heard, nil, envoy, nil); err == nil {
			t.Errorf("decode %s = %#v, want it refused", subject, decoded.Fact)
		}
	}

	// Two heard repositories under one prefix.
	colliding := []ghrepo.Repository{ghrepo.MustParse("acme/a.b"), ghrepo.MustParse("acme/a_b")}
	const ambiguous = "notifications.github.acme.a_b.stream.7.read"
	if decoded, err := decodeMessage(ambiguous, "CAPTURE", colliding, nil, envoy, nil); err == nil ||
		!strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), "acme/a.b") || !strings.Contains(err.Error(), "acme/a_b") {
		t.Fatalf("decode under two repositories of one prefix = %#v, %v; want it refused as ambiguous, naming both", decoded.Fact, err)
	}
	pool := migratedPool(t)
	logs := &logtest.Buffer{}
	spec, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", Repositories: colliding, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), ReadDispatchEvent: readCapturedEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the ambiguous stream subject")})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	run := consumerRun{spec: spec, repositories: spec.Repositories, pool: testpg.ForProject(pool), maxAge: notificationStreamMaxAge, names: &issueNames{},
		remade: &remadeFailures{}, refused: NewRecentKeys[string](DroppedSettlementsKept)}
	github := githubConsumerName(spec.Project)
	delivery := newDelivery(t, github, ambiguous, envoy, 1001, time.Now().Add(-time.Minute))
	consumeDelivery(context.Background(), delivery, run, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		t.Error("the ambiguous subject reached a handler")
		return Result{}, nil
	}))
	if acks, terms, naks := delivery.asked(); terms != 1 || acks != 0 || len(naks) != 0 {
		t.Fatalf("asked %d acks, %d terms and naks %v of JetStream, want the message terminated:\n%s", acks, terms, naks, logs)
	}
	given, ok := intakeRecordOf(t, pool, github, 1001)
	if !ok || !given.GivenUp() || given.GiveUpReason != record.GiveUpUndecodable || !strings.Contains(given.LastError, "ambiguous") {
		t.Fatalf("the record of the ambiguous subject = %+v (found %t), want it given up as undecodable with the ambiguity as its error", given, ok)
	}
}

// Each stream type is checked against the source cipher publishes it under: github for GitHub's
// five event types, envoy for cipher's own read and unwatched. Any other pairing, and a type cipher
// does not publish, is refused. Of GitHub's five, merge_conflict is a fact; the other four are
// acknowledged with no fact.
func TestStreamSourcesAreCheckedByType(t *testing.T) {
	t.Parallel()
	facts := map[string]string{"merge_conflict": "intake.PullRequestConflictSeen", "read": "intake.PullRequestStreamRead",
		"unwatched": "intake.PullRequestUnwatched"}
	for streamType, owner := range cipherStreamSources {
		for _, source := range []string{"github", "envoy", "dispatch"} {
			subject := "notifications.github.sjawhar.legion.stream.7." + streamType
			decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, streamEnvelope(t, "stream-"+streamType+"-"+source, source, streamAnyFields()), nil)
			switch {
			case source != owner && err == nil:
				t.Errorf("%s from %s decoded to %#v, want it refused: cipher publishes it from %s", streamType, source, decoded.Fact, owner)
			case source != owner && (!strings.Contains(err.Error(), streamType) || !strings.Contains(err.Error(), source)):
				t.Errorf("%s from %s was refused with %q, want the refusal to name the type and the source", streamType, source, err)
			case source == owner && err != nil:
				t.Errorf("%s from %s was refused: %v", streamType, source, err)
			case source == owner && facts[streamType] == "" && decoded.Fact != nil:
				t.Errorf("%s from %s decoded to %#v, want no fact", streamType, source, decoded.Fact)
			case source == owner && facts[streamType] != "" && fmt.Sprintf("%T", decoded.Fact) != facts[streamType]:
				t.Errorf("%s from %s decoded to %#v, want an %s", streamType, source, decoded.Fact, facts[streamType])
			}
		}
	}
	for _, source := range []string{"github", "envoy"} {
		subject := "notifications.github.sjawhar.legion.stream.7.pushed"
		if decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, streamEnvelope(t, "stream-unknown-"+source, source, streamAnyFields()), nil); err == nil {
			t.Errorf("a stream type cipher does not publish, from %s, decoded to %#v; want it refused", source, decoded.Fact)
		}
	}
}

// Cipher is the one writer of a read's and an unwatched notice's payload, so one that breaks its
// contract is refused, to be given up and told: a read that names no head or no read_at, a field of
// another JSON type, a negative count of review requests, a payload that is no object, and an
// unwatched notice that names no reason. A read's `mergeable` and `reviews_requested` may be null
// or absent: GitHub's null, and no count.
func TestAStreamPayloadThatBreaksCiphersContractIsRefused(t *testing.T) {
	t.Parallel()
	const read, unwatched = "notifications.github.sjawhar.legion.stream.7.read", "notifications.github.sjawhar.legion.stream.7.unwatched"
	with := func(fields map[string]any, key string, value any) map[string]any {
		if value == nil {
			delete(fields, key)
		} else {
			fields[key] = value
		}
		return fields
	}
	for name, tc := range map[string]struct {
		subject string
		fields  map[string]any
	}{
		"a read with no head_sha":             {read, with(streamReadFields(), "head_sha", nil)},
		"a read with an empty head_sha":       {read, with(streamReadFields(), "head_sha", "")},
		"a read with no read_at":              {read, with(streamReadFields(), "read_at", nil)},
		"a read whose read_at is no time":     {read, with(streamReadFields(), "read_at", "soon")},
		"a read whose read_at is a number":    {read, with(streamReadFields(), "read_at", 1766199600123)},
		"a read whose draft is a string":      {read, with(streamReadFields(), "draft", "true")},
		"a read whose mergeable is a string":  {read, with(streamReadFields(), "mergeable", "MERGEABLE")},
		"a read with a negative count":        {read, with(streamReadFields(), "reviews_requested", -1)},
		"a read whose count is a fraction":    {read, with(streamReadFields(), "reviews_requested", 1.5)},
		"an unwatched notice with no reason":  {unwatched, with(streamUnwatchedFields(), "reason", nil)},
		"an unwatched notice whose at is bad": {unwatched, with(streamUnwatchedFields(), "at", "later")},
	} {
		if decoded, err := decodeMessage(tc.subject, "CAPTURE", capturedRepositories, nil, streamEnvelope(t, "stream-broken", "envoy", tc.fields), nil); err == nil {
			t.Errorf("%s decoded to %#v, want it refused", name, decoded.Fact)
		}
	}
	for _, subject := range []string{read, unwatched} {
		if decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, envelopeJSON(t, "stream-not-object", "envoy", `[1]`), nil); err == nil {
			t.Errorf("a payload that is no object on %s decoded to %#v, want it refused", subject, decoded.Fact)
		}
	}
	nulls := with(with(streamReadFields(), "mergeable", nil), "reviews_requested", nil)
	want := wantStreamRead
	want.Mergeable, want.ReviewsRequested = nil, nil
	for name, fields := range map[string]map[string]any{"absent": nulls, "null": with(with(streamReadFields(), "mergeable", json.RawMessage("null")),
		"reviews_requested", json.RawMessage("null"))} {
		if decoded, err := decodeMessage(read, "CAPTURE", capturedRepositories, nil, streamEnvelope(t, "stream-nulls", "envoy", fields), nil); err != nil ||
			!reflect.DeepEqual(decoded.Fact, want) {
			t.Errorf("a read whose mergeable and count are %s decoded to %#v, %v; want %#v", name, decoded.Fact, err, want)
		}
	}
	unwatchedNoTime := with(streamUnwatchedFields(), "at", nil)
	if decoded, err := decodeMessage(unwatched, "CAPTURE", capturedRepositories, nil, streamEnvelope(t, "stream-no-at", "envoy", unwatchedNoTime), nil); err != nil ||
		!reflect.DeepEqual(decoded.Fact, PullRequestUnwatched{Repo: "sjawhar/legion", Number: 7, Reason: "until_reached"}) {
		t.Errorf("an unwatched notice with no at decoded to %#v, %v; want its reason with no time", decoded.Fact, err)
	}
}

// The fifth token of a GitHub subject decides whether a message is a stream message: the payload of
// each stream message the daemon decodes to a fact is that fact on its stream subject and none of
// the stream facts on a webhook subject of the same pull request, and a webhook event's payload on a
// stream subject is no webhook fact.
func TestAStreamMessageIsNotAWebhookEvent(t *testing.T) {
	t.Parallel()
	streamFacts := []string{"intake.PullRequestStreamRead", "intake.PullRequestConflictSeen", "intake.PullRequestUnwatched"}
	for _, tc := range []struct {
		streamType, source string
		fields             map[string]any
		fact               string
	}{
		{"read", "envoy", streamReadFields(), "intake.PullRequestStreamRead"},
		{"merge_conflict", "github", streamCloudEvent("merge_conflict"), "intake.PullRequestConflictSeen"},
		{"unwatched", "envoy", streamUnwatchedFields(), "intake.PullRequestUnwatched"},
	} {
		data := streamEnvelope(t, "stream-or-webhook-"+tc.streamType, tc.source, tc.fields)
		decoded, err := decodeMessage("notifications.github.sjawhar.legion.stream.7."+tc.streamType, "CAPTURE", capturedRepositories, nil, data, nil)
		if err != nil || fmt.Sprintf("%T", decoded.Fact) != tc.fact {
			t.Errorf("%s on its stream subject decoded to %#v, %v; want an %s", tc.streamType, decoded.Fact, err, tc.fact)
		}
		for _, subject := range []string{"notifications.github.sjawhar.legion.pr.7", "notifications.github.sjawhar.legion.pr.7.review"} {
			decoded, _ := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, data, nil)
			if slices.Contains(streamFacts, fmt.Sprintf("%T", decoded.Fact)) {
				t.Errorf("%s's payload on %s decoded to %#v, want no stream fact on a webhook subject", tc.streamType, subject, decoded.Fact)
			}
		}
	}
	opened := githubEventEnvelope(t, "stream-subject-opened", map[string]any{"kind": "pr", "action": "opened", "number": "7",
		"head_ref": "legion/LEGION-208", "head_repo": "sjawhar/legion", "head_sha": "head-7", "base_ref": "main"})
	if decoded, err := decodeMessage("notifications.github.sjawhar.legion.stream.7.state_changed", "CAPTURE", capturedRepositories, nil, opened, nil); err != nil ||
		decoded.Fact != nil {
		t.Errorf("an opened event's payload on a stream subject decoded to %#v, %v; want no fact", decoded.Fact, err)
	}
}
