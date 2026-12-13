package cistore

import (
	"encoding/json"
	"flag"
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/releaserecordtest"
)

var updateReleaseRecords = flag.Bool("update", false, "rewrite testdata/release-records/head/*.json from what the head writes")

// The CI records envoy_ci_state holds, each a record name of the fixtures, and the cases each build
// writes of it: a head's record (State) with every field set, with the fewest, and with a field
// of a later release; a read request and a verify request, each also with such a field; and the
// part of a head's record a read of its mark decodes (markedRecord), of a record marked with its
// time, of one marked before the time was written, and with such a field.
const (
	stateRecord         = "state"
	readRequestRecord   = "read-request"
	verifyRequestRecord = "verify-request"
	markedRecordRecord  = "marked-record"
)

var (
	stateCases         = []string{"full", "minimal", "unknown-field"}
	readRequestCases   = []string{"request", "unknown-field"}
	verifyRequestCases = []string{"request", "unknown-field"}
	markedRecordCases  = []string{"marked", "marked-before-webhook-at", "unknown-field"}
)

// readState is how the store's copy takes a record (decodeState), with whether it keeps it and the
// snapshot of its ordinary runs that a claim and a settlement name (State.Hash). The head leaves a
// run marked as the merge window's own (Check.MergeWindow) out of State.Hash; a release before that
// mark hashes it too, which deploy/README.md's "CI listener rollout" accepts. So both builds answer
// the snapshot of the runs other than marked ones.
func readState(key string, data []byte) (any, map[string]any, error) {
	st, kept, err := decodeState(kvwatch.Entry{Key: key, Value: data})
	if err != nil {
		return nil, nil, err
	}
	return st, map[string]any{"kept": kept, "ordinary_runs_hash": st.Hash()}, nil
}

// readReadRequest is how Writer.ReadRequests takes a read request: decoded, and asked for only
// where it names the head of its own key.
func readReadRequest(key string, data []byte) (any, map[string]any, error) {
	var request readRequest
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, nil, err
	}
	return request, map[string]any{"names_its_key": key == readKey(request.Owner, request.Repo, request.Number, request.SHA)}, nil
}

// readVerifyRequest is how the watch of the verify requests takes one (decodeVerifyRequest), with
// whether it keeps it and the settlement episode it asks for.
func readVerifyRequest(key string, data []byte) (any, map[string]any, error) {
	var request verifyRequest
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, nil, err
	}
	entry, taken, err := decodeVerifyRequest(kvwatch.Entry{Key: key, Value: data})
	if err != nil {
		return nil, nil, err
	}
	return request, map[string]any{"taken": taken, "episode": entry.request.Episode}, nil
}

// readMarkedRecord is how Writer.ReadMarks takes a head's record: the part it decodes, whether it
// counts it, and the time of its mark.
func readMarkedRecord(key string, data []byte) (any, map[string]any, error) {
	var record markedRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, nil, err
	}
	counted := record.Kind != retiredHeadKind && key == Key(record.Owner, record.Repo, record.Number, record.SHA)
	return record, map[string]any{"names_its_key": counted, "mark_time": record.markTime()}, nil
}

// ciRecords is each CI record with its cases' names and the head's reader of it.
var ciRecords = []struct {
	name  string
	cases []string
	read  releaserecordtest.Reader
}{
	{stateRecord, stateCases, readState},
	{readRequestRecord, readRequestCases, readReadRequest},
	{verifyRequestRecord, verifyRequestCases, readVerifyRequest},
	{markedRecordRecord, markedRecordCases, readMarkedRecord},
}

// headCIRecords are the head's cases of each CI record, by the record's name.
func headCIRecords(t *testing.T) map[string][]releaserecordtest.HeadCase {
	t.Helper()
	const owner, repo, number, sha = "octo-org", "octo-repo", "42", "0123456789abcdef0123456789abcdef01234567"
	full := State{
		Owner:  owner,
		Repo:   repo,
		Number: number,
		SHA:    sha,
		Checks: map[string]Check{"go-test": {
			Name:        "go-test",
			CheckRunID:  9001,
			AppID:       "15368",
			MergeWindow: true,
			URL:         "https://github.com/octo-org/octo-repo/runs/9001",
			Status:      "completed",
			Conclusion:  "success",
			ObservedAt:  "2026-12-12T10:00:00Z",
		}},
		Suites: map[string]Suite{"7001": {
			ID:            "7001",
			AppID:         "15368",
			Status:        "completed",
			Conclusion:    "success",
			ObservedAt:    "2026-12-12T10:00:01Z",
			NoPullRequest: true,
		}},
		Statuses: map[string]Status{"ci/external": {
			Context:     "ci/external",
			State:       "success",
			CreatedAt:   "2026-12-12T09:59:00Z",
			URL:         "https://ci.example/builds/1",
			Description: "passed",
			ObservedAt:  1796845400000,
		}},
		LastEventAt:    1796845400000,
		Generation:     3,
		EmittedCount:   2,
		SettledEmitted: true,
		Claim:          &SettlementClaim{ID: "claim-head", Hash: "head-claim-hash", Generation: 3, ClaimedAt: 1796845500000, Verify: true},
		SettledHash:    "head-settled-hash",
		Overflowed:     true,
		Webhook:        true,
		WebhookAt:      1796845450000,
		VerifiedRev:    12,
		VerifiedStream: 1796840000000,
		VerifyStopped:  "head-stopped-hash",
		VerifyStops:    2,
		VerifyRetryAt:  1796846000000,
	}
	minimal := State{
		Owner:       owner,
		Repo:        repo,
		Number:      number,
		SHA:         sha,
		Checks:      map[string]Check{"lint": {Name: "lint", URL: "https://github.com/octo-org/octo-repo/runs/9002", Status: "queued"}},
		LastEventAt: 1796845400000,
	}
	markedEarly := minimal
	markedEarly.Webhook = true

	record := func(name string, st State) releaserecordtest.HeadCase {
		data, err := encodeRecord(&st)
		if err != nil {
			t.Fatalf("encode the head's %s: %v", name, err)
		}
		return releaserecordtest.HeadCase{Name: name, Key: Key(st.Owner, st.Repo, st.Number, st.SHA), Bytes: data, Value: st}
	}
	marked := func(name string, st State) releaserecordtest.HeadCase {
		c := record(name, st)
		c.Value = markedRecord{Owner: st.Owner, Repo: st.Repo, Number: st.Number, SHA: st.SHA, Webhook: st.Webhook, WebhookAt: st.WebhookAt, LastEventAt: st.LastEventAt}
		return c
	}
	encoded := func(name, key string, value any) releaserecordtest.HeadCase {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the head's %s: %v", name, err)
		}
		return releaserecordtest.HeadCase{Name: name, Key: key, Bytes: data, Value: value}
	}
	withUnknownField := func(c releaserecordtest.HeadCase) releaserecordtest.HeadCase {
		data, err := releaserecordtest.WithUnknownField(c.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		c.Name, c.Bytes = "unknown-field", data
		return c
	}
	read := encoded("request", readKey(owner, repo, number, sha), readRequest{Kind: readKeyPrefix, Owner: owner, Repo: repo, Number: number, SHA: sha})
	verify := encoded("request", verifyKey(owner, repo, number, sha), verifyRequest{Kind: verifyKeyPrefix, Owner: owner, Repo: repo, Number: number, SHA: sha, Generation: 3})
	return map[string][]releaserecordtest.HeadCase{
		stateRecord:         {record("full", full), record("minimal", minimal), withUnknownField(record("full", full))},
		readRequestRecord:   {read, withUnknownField(read)},
		verifyRequestRecord: {verify, withUnknownField(verify)},
		markedRecordRecord:  {marked("marked", full), marked("marked-before-webhook-at", markedEarly), withUnknownField(marked("marked", full))},
	}
}

// The head's store, Dispatch's readers of the requests and the head's read of the marks read each
// CI record a deployed release wrote, field by field as the release encoded it, keep or ask for
// what the release's own readers keep or ask for, settle the snapshot of the ordinary runs the
// release settles (readState), and take a field they do not know.
func TestTheHeadReadsTheDeployedReleasesCIRecords(t *testing.T) {
	t.Parallel()
	for _, tag := range releaserecordtest.Tags(t) {
		for _, record := range ciRecords {
			releaserecordtest.RequireHeadReads(t, tag, record.name, record.cases, record.read)
		}
	}
}

// Each deployed release's readers read the head's CI records, as they are written now, field by
// field, kept or asked for what the head's readers keep or ask for, settled the snapshot of the
// ordinary runs the head settles (readState), and took a field they do not know.
func TestTheDeployedReleaseReadsTheHeadsCIRecords(t *testing.T) {
	t.Parallel()
	cases := headCIRecords(t)
	for _, record := range ciRecords {
		releaserecordtest.RequireHead(t, record.name, "go test ./internal/cistore -run '^TestTheDeployedReleaseReadsTheHeadsCIRecords$' -update", cases[record.name], record.read, *updateReleaseRecords)
	}
	for _, tag := range releaserecordtest.Tags(t) {
		for _, record := range ciRecords {
			releaserecordtest.RequireReleaseReads(t, tag, record.name, cases[record.name], record.read)
		}
	}
}
