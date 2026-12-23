package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// countedCIStamps reads a CI bucket's records through a cistore.Reader and answers their stamps,
// as cmd/dispatch's ciRecordStamps does, counting each read.
type countedCIStamps struct {
	reader *cistore.Reader
	calls  atomic.Int64
}

func (records *countedCIStamps) Stamp(ctx context.Context, owner, repo, number, sha string) (CIStamp, bool, error) {
	records.calls.Add(1)
	state, found, err := records.reader.Head(ctx, owner, repo, number, sha)
	if err != nil || !found {
		return CIStamp{}, false, err
	}
	return CIStamp{VerifiedRev: state.VerifiedRev, VerifiedStream: state.VerifiedStream}, true, nil
}

type ciVerificationRig struct {
	*privateProjectRig
	client *bus.Client
	bucket bus.KeyValue
	reader *countedCIStamps
	issue  string
}

func newCIVerificationRig(t *testing.T, serving testServerOptions) *ciVerificationRig {
	t.Helper()
	uri := testnats.URL(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	client := bustest.HeldClient(t, uri, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	bucket := bustest.OpenTestBucket(t, client, natsgo.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: natsgo.MemoryStorage, History: 1,
	})
	reader, err := cistore.OpenReader(client.Connection(), client.JS())
	if err != nil {
		t.Fatalf("open the CI head reader: %v", err)
	}
	counted := &countedCIStamps{reader: reader}
	serving.ciStamps = counted
	rig := &ciVerificationRig{
		privateProjectRig: newPrivateProjectRig(t, serving), client: client, bucket: bucket, reader: counted,
	}
	rig.broker.Says(ciVerificationReadToken, readOnlyToken(rig.caller.jkt))
	setDefaultRepository(t, rig.handler, brokerTestProject, "acme/widgets")
	rig.issue = rig.privateProjectRig.issue(t, brokerTestProject, "Read CI verification", nil)
	return rig
}

const ciVerificationReadToken = "ci-verification-read-only-token"

func ciVerificationHead() cistore.State {
	return cistore.State{
		Owner: "Acme", Repo: "Widgets", Number: "17", SHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		VerifiedRev: 18446744073709551615, VerifiedStream: 9007199254740993,
		Generation: 23, SettledEmitted: true,
		Checks: map[string]cistore.Check{}, Suites: map[string]cistore.Suite{},
	}
}

func ciVerificationQueryValues(issue string, head cistore.State) url.Values {
	return url.Values{
		"issue": {issue}, "owner": {head.Owner}, "repo": {head.Repo}, "number": {head.Number}, "sha": {head.SHA},
	}
}

func ciVerificationPath(version, issue string, head cistore.State) string {
	return "/api/" + version + "/ci-verification?" + ciVerificationQueryValues(issue, head).Encode()
}

func (rig *ciVerificationRig) put(t *testing.T, head cistore.State) {
	t.Helper()
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatalf("encode a CI head record: %v", err)
	}
	rig.putRaw(t, cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), encoded)
}

func (rig *ciVerificationRig) putRaw(t *testing.T, key string, value []byte) {
	t.Helper()
	if _, err := rig.bucket.PutWithin(testwait.Context(t), key, value); err != nil {
		t.Fatalf("seed CI key %s: %v", key, err)
	}
}

func (rig *ciVerificationRig) read(t *testing.T, version, issue string, head cistore.State) *httptest.ResponseRecorder {
	t.Helper()
	return rig.send(t, ciVerificationReadToken, http.MethodGet, ciVerificationPath(version, issue, head), nil)
}

func requireCIStamp(t *testing.T, response *httptest.ResponseRecorder, revision, stream string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read CI verification: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	answer := decodeBody[map[string]json.RawMessage](t, response)
	if len(answer) != 2 || string(answer["verified_rev"]) != `"`+revision+`"` || string(answer["verified_stream"]) != `"`+stream+`"` {
		t.Fatalf("CI verification body=%s, want only the decimal strings verified_rev=%q verified_stream=%q", response.Body.String(), revision, stream)
	}
}

// requireNoCIStamp requires the read named what to answer status and code with no stamp: a refusal
// that hides the head (404) or a read that failed (500).
func requireNoCIStamp(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	answer := decodeBody[map[string]json.RawMessage](t, response)
	var gotCode string
	if err := json.Unmarshal(answer["code"], &gotCode); err != nil {
		t.Fatalf("%s: decode the CI verification refusal: status=%d body=%s: %v", what, response.Code, response.Body.String(), err)
	}
	if response.Code != status || gotCode != code || answer["verified_rev"] != nil || answer["verified_stream"] != nil {
		t.Fatalf("%s: status=%d body=%s, want %d %s with no stamp", what, response.Code, response.Body.String(), status, code)
	}
}

// TestCIVerificationReadsTheStampOfASHA256Head: GitHub names the head of a pull request in a
// SHA-256 repository in 64 lowercase hex digits (commitid.Valid), and the read answers the stamp of
// such a head's record as it answers a 40-digit head's. It fails where the read takes 40 digits
// alone, which answers 400 before any record is read.
func TestCIVerificationReadsTheStampOfASHA256Head(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testServerOptions{})
	head := ciVerificationHead()
	head.SHA = strings.Repeat("c7", 32)
	rig.put(t, head)
	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.read(t, version, rig.issue, head), "18446744073709551615", "9007199254740993")
	}
}

func TestCIVerificationReturnsExactDecimalStamps(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testServerOptions{})
	seedExec(t, rig.database, "a finished issue that still authorizes reads", `update issues set status = 'done', closed_at = now() where key = $1`, rig.issue)
	for _, row := range []struct {
		revision uint64
		stream   int64
		wantRev  string
		wantID   string
	}{
		{18446744073709551615, 9007199254740993, "18446744073709551615", "9007199254740993"},
		{9007199254740995, 1795305734588519172, "9007199254740995", "1795305734588519172"},
		{0, 0, "0", "0"},
	} {
		head := ciVerificationHead()
		head.VerifiedRev, head.VerifiedStream = row.revision, row.stream
		rig.put(t, head)
		for _, version := range []string{"v1", "v2"} {
			requireCIStamp(t, rig.read(t, version, rig.issue, head), row.wantRev, row.wantID)
		}
	}
	head := ciVerificationHead()
	head.Owner, head.Repo = strings.ToLower(head.Owner), strings.ToLower(head.Repo)
	for _, version := range []string{"v1", "v2"} {
		requireNoCIStamp(t, version+" another casing of the repository", rig.read(t, version, rig.issue, head), http.StatusNotFound, "NOT_FOUND")
	}
}

func TestCIVerificationAuthorizesBeforeReadingCI(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testServerOptions{})
	head := ciVerificationHead()
	rig.put(t, head)
	hidden := rig.privateProjectRig.issue(t, privateTestProject, "A private CI repository", map[string]any{"repo": "acme/widgets"})
	other := rig.privateProjectRig.issue(t, brokerTestProject, "A different CI repository", map[string]any{"repo": "acme/other"})
	rig.makePrivate(t)

	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.read(t, version, rig.issue, head), "18446744073709551615", "9007199254740993")
		var missingBody string
		for _, issue := range []string{missingIssue, hidden, other} {
			before := rig.reader.calls.Load()
			response := rig.read(t, version, issue, head)
			requireNoCIStamp(t, version+" issue "+issue, response, http.StatusNotFound, "NOT_FOUND")
			if rig.reader.calls.Load() != before {
				t.Errorf("%s read the CI backend before refusing issue %s", version, issue)
			}
			if issue == missingIssue {
				missingBody = response.Body.String()
			} else if response.Body.String() != missingBody {
				t.Errorf("%s issue %s answers %s, want missing issue's %s", version, issue, response.Body.String(), missingBody)
			}
		}
		before := rig.reader.calls.Load()
		anonymous := rig.serve(brokerRequest(t, http.MethodGet, ciVerificationPath(version, rig.issue, head), nil, "", ""))
		if anonymous.Code != http.StatusUnauthorized || rig.reader.calls.Load() != before || strings.Contains(anonymous.Body.String(), "verified_") {
			t.Errorf("%s anonymous read: status=%d body=%s, CI calls before=%d after=%d", version, anonymous.Code, anonymous.Body.String(), before, rig.reader.calls.Load())
		}
		privateRead := rig.send(t, namingToken, http.MethodGet, ciVerificationPath(version, hidden, head), nil)
		requireCIStamp(t, privateRead, "18446744073709551615", "9007199254740993")
	}
}

func TestCIVerificationWithoutReaderStillAuthorizesBeforeFailing(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	rig.broker.Says(ciVerificationReadToken, readOnlyToken(rig.caller.jkt))
	setDefaultRepository(t, rig.handler, brokerTestProject, "acme/widgets")
	issue := rig.issue(t, brokerTestProject, "Read CI verification without NATS", nil)
	hidden := rig.issue(t, privateTestProject, "A private CI repository", map[string]any{"repo": "acme/widgets"})
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		response := rig.send(t, ciVerificationReadToken, http.MethodGet, ciVerificationPath(version, hidden, ciVerificationHead()), nil)
		requireNoCIStamp(t, version+" a hidden issue", response, http.StatusNotFound, "NOT_FOUND")
		response = rig.send(t, ciVerificationReadToken, http.MethodGet, ciVerificationPath(version, issue, ciVerificationHead()), nil)
		requireNoCIStamp(t, version+" a visible issue", response, http.StatusInternalServerError, "INTERNAL")
	}
}

func TestCIVerificationUsesTheIssuesNearestRepository(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testServerOptions{})
	head := ciVerificationHead()
	rig.put(t, head)
	parent := rig.privateProjectRig.issue(t, brokerTestProject, "A repository ancestor", map[string]any{"repo": "acme/widgets"})
	child := rig.privateProjectRig.issue(t, brokerTestProject, "An inherited CI repository", map[string]any{"parent": parent})
	setDefaultRepository(t, rig.handler, brokerTestProject, "acme/other")
	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.read(t, version, child, head), "18446744073709551615", "9007199254740993")
		before := rig.reader.calls.Load()
		projectDefault := head
		projectDefault.Repo = "other"
		requireNoCIStamp(t, version+" the project's default repository", rig.read(t, version, child, projectDefault), http.StatusNotFound, "NOT_FOUND")
		if rig.reader.calls.Load() != before {
			t.Fatalf("%s read CI under the project's default in place of the issue's nearest repository", version)
		}
	}
}

func TestCIVerificationDistinguishesMissingAndFailedReads(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testServerOptions{})
	head := ciVerificationHead()
	key := cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatal(err)
	}
	rig.putRaw(t, "verify."+key, encoded)
	for _, version := range []string{"v1", "v2"} {
		requireNoCIStamp(t, version+" a verify request alone", rig.read(t, version, rig.issue, head), http.StatusNotFound, "NOT_FOUND")
	}
	wrong := head
	wrong.SHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	wrongJSON, err := json.Marshal(wrong)
	if err != nil {
		t.Fatal(err)
	}
	overflowed := head
	overflowed.Overflowed = true
	overflowedJSON, err := json.Marshal(overflowed)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		body []byte
	}{
		{"malformed JSON", []byte(`{`)},
		{"another head", wrongJSON},
		{"overflowed record", overflowedJSON},
		{"overflowed revision", []byte(strings.Replace(string(encoded), "18446744073709551615", "18446744073709551616", 1))},
		{"overflowed stream", []byte(strings.Replace(string(encoded), "9007199254740993", "9223372036854775808", 1))},
	} {
		rig.putRaw(t, key, row.body)
		for _, version := range []string{"v1", "v2"} {
			requireNoCIStamp(t, version+" "+row.name, rig.read(t, version, rig.issue, head), http.StatusInternalServerError, "INTERNAL")
		}
	}
	rig.put(t, head)
	requireCIStamp(t, rig.read(t, "v1", rig.issue, head), "18446744073709551615", "9007199254740993")
	bustest.Close(t, rig.client)
	for _, version := range []string{"v1", "v2"} {
		requireNoCIStamp(t, version+" a closed bus", rig.read(t, version, rig.issue, head), http.StatusInternalServerError, "INTERNAL")
	}
}

func TestCIVerificationFailsClosedOnAuthorizationReadErrors(t *testing.T) {
	t.Parallel()
	for _, column := range []struct{ table, name string }{
		{"projects", "visibility"},
		{"issues", "project_key"},
		{"issues", "repo"},
	} {
		t.Run(column.table+"."+column.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIVerificationRig(t, testServerOptions{})
			head := ciVerificationHead()
			rig.put(t, head)
			seedExec(t, rig.database, "make the authorization column unreadable",
				fmt.Sprintf("alter table %s rename column %s to ci_verification_unread", column.table, column.name))
			for _, version := range []string{"v1", "v2"} {
				before := rig.reader.calls.Load()
				requireNoCIStamp(t, version+" "+column.table+"."+column.name+" unreadable", rig.read(t, version, rig.issue, head), http.StatusInternalServerError, "INTERNAL")
				if rig.reader.calls.Load() != before {
					t.Fatalf("%s read CI after authorization failed", version)
				}
			}
			seedExec(t, rig.database, "restore the authorization column",
				fmt.Sprintf("alter table %s rename column ci_verification_unread to %s", column.table, column.name))
			requireCIStamp(t, rig.read(t, "v2", rig.issue, head), "18446744073709551615", "9007199254740993")
		})
	}
}

func TestCIVerificationRejectsMutationsWithoutChangingCI(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testServerOptions{})
	head := ciVerificationHead()
	rig.put(t, head)
	key := cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
	rig.putRaw(t, "verify."+key, []byte(`{"requested_at":42}`))
	before := rig.ciState(t)
	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.read(t, version, rig.issue, head), "18446744073709551615", "9007199254740993")
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			reads := rig.reader.calls.Load()
			response := rig.send(t, scopedToken, method, ciVerificationPath(version, rig.issue, head), map[string]string{"verified_rev": "0", "verified_stream": "0"})
			if response.Code < 400 || response.Code >= 500 || rig.reader.calls.Load() != reads {
				t.Errorf("%s %s: status=%d body=%s, CI calls %d -> %d, want refusal and no CI read", method, version, response.Code, response.Body.String(), reads, rig.reader.calls.Load())
			}
		}
	}
	if after := rig.ciState(t); after != before {
		t.Fatalf("CI state changed from %s to %s after reads or mutation attempts", before, after)
	}
}

func (rig *ciVerificationRig) ciState(t *testing.T) string {
	t.Helper()
	info, err := rig.client.JS().StreamInfo("KV_"+bus.CIStateBucket, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the CI bucket's state: %v", err)
	}
	return fmt.Sprintf("messages=%d last=%d bytes=%d consumers=%d", info.State.Msgs, info.State.LastSeq, info.State.Bytes, info.State.Consumers)
}
