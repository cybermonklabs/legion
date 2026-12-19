package cistore

import (
	"encoding/json"
	"flag"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/releaserecordtest"
)

var updateReleaseRecords = flag.Bool("update", false, "rewrite testdata/release-records/head/*.json from what the head writes")

// The CI records envoy_ci_state holds, each a record name of the fixtures, and the cases each build
// writes of it: a head's record (State) with every field set, with the fewest, and with a field
// of a later release; a read request and a verify request, each also with such a field; and the
// part of a head's record a read of its mark decodes (markedRecord), of a record marked with its
// time, of one marked before the time was written, of a retired head, and with such a field.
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
	markedRecordCases  = []string{"marked", "marked-before-webhook-at", "retired-head", "unknown-field"}
)

// readState is how the store's copy takes a record (DecodeState), with whether it keeps it and the
// snapshot of its ordinary runs that a claim and a settlement name (State.Hash). The head leaves a
// run marked as the merge window's own (Check.MergeWindow) out of State.Hash; a release before that
// mark hashes it too, which deploy/README.md's "CI listener rollout" accepts. So both builds answer
// the snapshot of the runs other than marked ones.
func readState(key string, data []byte) (any, map[string]any, error) {
	st, kept, err := DecodeState(kvwatch.Entry{Key: key, Value: data})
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
		Checks: map[string]Check{
			"go-test": {
				Name:        "go-test",
				CheckRunID:  9001,
				AppID:       "15368",
				MergeWindow: true,
				URL:         "https://github.com/octo-org/octo-repo/runs/9001",
				Status:      "completed",
				Conclusion:  "success",
				ObservedAt:  "2026-12-12T10:00:00Z",
			},
			// A run with no merge-window mark, which the snapshot (Hash) takes, keeping a concluded
			// run below its own skipped one with each of the concluded run's fields set.
			"build": {
				Name:       "build",
				CheckRunID: 9005,
				AppID:      "15368",
				URL:        "https://github.com/octo-org/octo-repo/runs/9005",
				Status:     "completed",
				Conclusion: "skipped",
				ObservedAt: "2026-12-12T10:00:02Z",
				Concluded:  ConcludedRun{CheckRunID: 9003, Conclusion: "failure", URL: "https://github.com/octo-org/octo-repo/runs/9003", ObservedAt: "2026-12-12T09:58:00Z"},
			},
			// A run marked as the merge bot's own (Check.MergeBot), with its own App, which the
			// snapshot (Hash) leaves out as it leaves out the merge window's.
			"merge-bot": {
				Name:       "merge-bot",
				CheckRunID: 9007,
				AppID:      "424242",
				MergeBot:   true,
				URL:        "https://github.com/octo-org/octo-repo/runs/9007",
				Status:     "completed",
				Conclusion: "success",
				ObservedAt: "2026-12-12T10:00:03Z",
			},
		},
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
		LastEventAt:      1796845400000,
		Generation:       3,
		EmittedCount:     2,
		SettledEmitted:   true,
		Claim:            &SettlementClaim{ID: "claim-head", Hash: "head-claim-hash", Generation: 3, ClaimedAt: 1796845500000, Verify: true},
		SettledHash:      "head-settled-hash",
		Overflowed:       true,
		Webhook:          true,
		WebhookAt:        1796845450000,
		VerifiedRev:      12,
		VerifiedStream:   1796840000000,
		VerifyHeldRev:    11,
		VerifyHeldStream: 1796839990000,
		VerifyHeldAt:     1796845300000,
		VerifyStopped:    "head-stopped-hash",
		VerifyStops:      2,
		VerifyRetryAt:    1796846000000,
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
	verify := encoded("request", verifyKey(owner, repo, number, sha), verifyRequest{Kind: verifyKeyPrefix, Owner: owner, Repo: repo, Number: number, SHA: sha, Generation: 3, ClaimID: "claim-head"})
	// A matching identity leaves the retired kind as the only reason not to count the record.
	retired := encoded("retired-head", Key(owner, repo, number, sha), markedRecord{Kind: retiredHeadKind, Owner: owner, Repo: repo, Number: number, SHA: sha})
	return map[string][]releaserecordtest.HeadCase{
		stateRecord:         {record("full", full), record("minimal", minimal), withUnknownField(record("full", full))},
		readRequestRecord:   {read, withUnknownField(read)},
		verifyRequestRecord: {verify, withUnknownField(verify)},
		markedRecordRecord:  {marked("marked", full), marked("marked-before-webhook-at", markedEarly), retired, withUnknownField(marked("marked", full))},
	}
}

// releasesBeforeClaimID are the deployed releases whose verifyRequest type declares no ClaimID;
// every other release declares it as claim_id. Between the head and such a release the rule
// follows from that type, never from a reading: the head reads the release's request with no
// claim ID, the zero ID that no claim waits on (episodeRequest); the release accepts the head's
// request, which carries a claim ID, keeps every field its type declares and answers the head's
// taken and episode, but keeps no claim ID of it. A release whose type declares ClaimID is held
// to it in both directions, as to every other field.
var releasesBeforeClaimID = []string{"legion-envoy-v36.7.0", "legion-envoy-v36.9.0", "legion-envoy-v36.13.0"}

// verifyRequestDeclaresClaimID reports whether tag's verifyRequest declares ClaimID, as
// releasesBeforeClaimID says, and fails the test where tag's own capture of its requests, which
// names each field its type declares, says otherwise.
func verifyRequestDeclaresClaimID(t *testing.T, tag string) bool {
	t.Helper()
	declared := !slices.Contains(releasesBeforeClaimID, tag)
	for _, c := range releaserecordtest.ReadWritten(t, tag, verifyRequestRecord).Cases {
		if _, named := c.Reading.Fields["ClaimID"]; named != declared {
			t.Fatalf("%s's own capture of its %s names ClaimID: %v, but releasesBeforeClaimID says its type declares it: %v", tag, c.Name, named, declared)
		}
	}
	return declared
}

// withoutClaimID is cases with no claim ID in the value each holds: what a release whose type
// declares no ClaimID reads of the head's requests, whose bytes still carry it.
func withoutClaimID(cases []releaserecordtest.HeadCase) []releaserecordtest.HeadCase {
	read := slices.Clone(cases)
	for i := range read {
		request := read[i].Value.(verifyRequest)
		request.ClaimID = ""
		read[i].Value = request
	}
	return read
}

// laterStateFields are the state's fields that some deployed releases' types do not declare, each
// by its field paths (releaserecordtest.DeclaredPaths) with those releases, the decision that
// applies the version rule to it, and how a value loses it. Between the head and such a release
// the rule follows from the release's type, never from a reading: the head reads the release's
// state with the field zero; the release reads the head's state, whose bytes carry the field, as
// the head wrote it but without the field, and settles the snapshot of the same state without it.
// Every other field of Check, and all of State, stays compared. A release whose type declares the
// field is held to it in both directions. A release whose captured paths disagree with this table
// fails the test: a further absence needs its own decision.
var laterStateFields = []struct {
	paths    []string
	releases []string
	decision string
	clear    func(*State)
}{
	{
		// Check.Concluded, the concluded run a check keeps below its own: legion-envoy-v38.2.0
		// declares it (dispatch://INFRA-8590/comment/ff70368b-7ec8-400e-9cbd-0425b6217ade).
		paths:    []string{"Checks/*/concluded", "Checks/*/concluded/check_run_id", "Checks/*/concluded/conclusion", "Checks/*/concluded/url", "Checks/*/concluded/observed_at"},
		releases: []string{"legion-envoy-v36.7.0", "legion-envoy-v36.9.0", "legion-envoy-v36.13.0", "legion-envoy-v37.0.0"},
		decision: "dispatch://INFRA-8590/comment/ff70368b-7ec8-400e-9cbd-0425b6217ade",
		clear: func(st *State) {
			checks := make(map[string]Check, len(st.Checks))
			for name, check := range st.Checks {
				check.Concluded = ConcludedRun{}
				checks[name] = check
			}
			st.Checks = checks
		},
	},
	{
		// The verify hold, newer than legion-envoy-v38.2.0 (v40.7.0 and v40.10.2 declare it):
		// State's comment says a listener of an earlier release ignores the three fields and drops
		// them at its next write, and Hash takes none of them.
		paths:    []string{"VerifyHeldRev", "VerifyHeldStream", "VerifyHeldAt"},
		releases: []string{"legion-envoy-v36.7.0", "legion-envoy-v36.9.0", "legion-envoy-v36.13.0", "legion-envoy-v37.0.0", "legion-envoy-v38.2.0"},
		decision: "State.VerifyHeldRev's comment: a listener of an earlier release ignores them and drops them at its next write",
		clear:    func(st *State) { st.VerifyHeldRev, st.VerifyHeldStream, st.VerifyHeldAt = 0, 0, 0 },
	},
	{
		// Check.MergeBot, the merge bot's mark on its own run, newer than every deployed release:
		// Check.MergeBot's comment says an earlier-release writer drops the mark as it drops
		// MergeWindow's, and such a release takes the run in Hash.
		paths:    []string{"Checks/*/merge_bot"},
		releases: []string{"legion-envoy-v36.7.0", "legion-envoy-v36.9.0", "legion-envoy-v36.13.0", "legion-envoy-v37.0.0", "legion-envoy-v38.2.0", "legion-envoy-v40.7.0", "legion-envoy-v40.10.2"},
		decision: "Check.MergeBot's comment: the mark follows its CheckRunID as MergeWindow does, and an earlier-release writer drops it the same way",
		clear: func(st *State) {
			checks := make(map[string]Check, len(st.Checks))
			for name, check := range st.Checks {
				check.MergeBot = false
				checks[name] = check
			}
			st.Checks = checks
		},
	},
}

// stateFieldsTagLacks is each entry of laterStateFields that tag's state type does not declare, as
// the table says, and fails the test where tag's own capture of its state, whose cases record the
// field paths of its type, says otherwise.
func stateFieldsTagLacks(t *testing.T, tag string) []func(*State) {
	t.Helper()
	var clears []func(*State)
	for _, later := range laterStateFields {
		declared := !slices.Contains(later.releases, tag)
		for _, c := range releaserecordtest.ReadWritten(t, tag, stateRecord).Cases {
			for _, path := range later.paths {
				if named := slices.Contains(c.Paths, path); named != declared {
					t.Fatalf("%s's own capture of its %s declares %s: %v, but laterStateFields says its type declares it: %v (%s)", tag, c.Name, path, named, declared, later.decision)
				}
			}
		}
		if !declared {
			clears = append(clears, later.clear)
		}
	}
	return clears
}

// withoutStateFields is cases with the fields clears remove gone from the value each holds, and
// the head's reader with the same fields gone before it settles the snapshot: what a release whose
// type lacks them reads of the head's state, whose bytes still carry them.
func withoutStateFields(cases []releaserecordtest.HeadCase, clears []func(*State)) ([]releaserecordtest.HeadCase, releaserecordtest.Reader) {
	clear := func(st State) State {
		for _, c := range clears {
			c(&st)
		}
		return st
	}
	read := slices.Clone(cases)
	for i := range read {
		read[i].Value = clear(read[i].Value.(State))
	}
	return read, func(key string, data []byte) (any, map[string]any, error) {
		st, kept, err := DecodeState(kvwatch.Entry{Key: key, Value: data})
		if err != nil {
			return nil, nil, err
		}
		st = clear(st)
		return st, map[string]any{"kept": kept, "ordinary_runs_hash": st.Hash()}, nil
	}
}

// requireEmittedCountWitness requires a case of cases, tag's state, to hold emitted_count of 2 or
// more: State.UnmarshalJSON sets a missing emitted_count to 1 where settled_emitted is true, so a
// witness of 1 reads the same under any spelling of its key.
func requireEmittedCountWitness(t *testing.T, tag string) {
	t.Helper()
	for _, c := range releaserecordtest.ReadWritten(t, tag, stateRecord).Cases {
		var count uint64
		if raw, ok := c.Reading.Fields["EmittedCount"]; ok && json.Unmarshal(raw, &count) == nil && count >= 2 {
			return
		}
	}
	t.Errorf("%s's %s holds no case with emitted_count of 2 or more: State.UnmarshalJSON reads a missing emitted_count as 1 where settled_emitted is true, so a rename of it passes the head's reading", tag, stateRecord)
}

// The head's store, Dispatch's readers of the requests and the head's read of the marks read each
// CI record a deployed release wrote, field by field as the release encoded it, keep or ask for
// what the release's own readers keep or ask for, settle the snapshot of the ordinary runs the
// release settles (readState), and take a field they do not know. Each release's cases set every
// field its type of each record declares, nested fields included, and a request of a release before
// the claim ID reads as one with none (releasesBeforeClaimID).
func TestTheHeadReadsTheDeployedReleasesCIRecords(t *testing.T) {
	t.Parallel()
	for _, tag := range releaserecordtest.Tags(t) {
		if !verifyRequestDeclaresClaimID(t, tag) {
			for _, c := range releaserecordtest.ReadWritten(t, tag, verifyRequestRecord).Cases {
				value, _, err := readVerifyRequest(c.Key, []byte(c.Bytes))
				if err != nil {
					t.Fatalf("the head refuses %s's %s: %v", tag, c.Name, err)
				}
				if claimID := value.(verifyRequest).ClaimID; claimID != "" {
					t.Errorf("the head reads %s's %s, which carries no claim ID, with claim ID %q", tag, c.Name, claimID)
				}
			}
		}
		stateFieldsTagLacks(t, tag)
		requireEmittedCountWitness(t, tag)
		for _, record := range ciRecords {
			releaserecordtest.RequireFieldCoverage(t, tag, record.name)
			releaserecordtest.RequireHeadReads(t, tag, record.name, record.cases, record.read)
		}
	}
}

// Each deployed release's readers read the head's CI records, as they are written now, field by
// field, kept or asked for what the head's readers keep or ask for, settled the snapshot of the
// ordinary runs the head settles (readState), and took a field they do not know. The head's cases
// set every field of each record, nested fields included; a release before the claim ID read the
// head's requests by every field but ClaimID (releasesBeforeClaimID), and a release whose state
// type lacks a later field read the head's state by every other field (laterStateFields).
func TestTheDeployedReleaseReadsTheHeadsCIRecords(t *testing.T) {
	t.Parallel()
	cases := headCIRecords(t)
	for _, record := range ciRecords {
		releaserecordtest.RequireHead(t, record.name, "go test ./internal/cistore -run '^TestTheDeployedReleaseReadsTheHeadsCIRecords$' -update", cases[record.name], record.read, *updateReleaseRecords)
		releaserecordtest.RequireFieldCoverage(t, releaserecordtest.HeadDir, record.name)
	}
	requireEmittedCountWitness(t, releaserecordtest.HeadDir)
	for _, tag := range releaserecordtest.Tags(t) {
		for _, record := range ciRecords {
			values, read := cases[record.name], record.read
			switch record.name {
			case verifyRequestRecord:
				if !verifyRequestDeclaresClaimID(t, tag) {
					values = withoutClaimID(values)
				}
			case stateRecord:
				if clears := stateFieldsTagLacks(t, tag); len(clears) > 0 {
					values, read = withoutStateFields(values, clears)
				}
			}
			releaserecordtest.RequireReleaseReads(t, tag, record.name, values, read)
		}
	}
}
