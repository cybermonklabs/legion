package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// standingNativeWaitReadEntry is the contract entry that adds native task waits to the issue read; a
// caller that states a contract below its number is an older client.
const standingNativeWaitReadEntry = 20270102025230

func (r *standingWaitRig) storedDeclaration(id string) record.RunWait {
	r.t.Helper()
	body, err := store.ReadOnly(r.ctx, r.built.store.Pool(), "read a stored declaration", func(ctx context.Context, tx pgx.Tx) ([]byte, error) {
		var body []byte
		err := tx.QueryRow(ctx, `select declared_wait from step_starts where issue = $1 and declared_wait->>'id' = $2`, r.issue, id).Scan(&body)
		return body, err
	})
	if err != nil {
		r.t.Fatalf("read the stored declaration %s: %v", id, err)
	}
	var wait record.RunWait
	if err := json.Unmarshal(body, &wait); err != nil {
		r.t.Fatalf("decode the stored declaration %s from %s: %v", id, body, err)
	}
	return wait
}

func (r *standingWaitRig) wantRetainedEndedByNews(want standingRetained) {
	r.t.Helper()
	stored := r.storedDeclaration(want.id)
	if stored.EndedAt == nil || stored.EndCause != "news reached the session" || stored.EndedBy != "news:"+want.id ||
		stored.WaitingOn != standingWaitReason || !stored.WakeAt.Equal(want.wakeAt) || !stored.DeclaredAt.Equal(want.at) {
		r.t.Fatalf("the run of task %s stores the declaration %+v, want %s ended by its news with reason %q, declared %s and deadline %s",
			want.task, stored, want.id, standingWaitReason, want.at.Format(time.RFC3339Nano), want.wakeAt.Format(time.RFC3339Nano))
	}
}

func (r *standingWaitRig) readRecordAsOlderClient() standingRead {
	r.t.Helper()
	number, known := api.ContractNumber(standingNativeWaitReadEntry)
	if !known {
		r.t.Fatalf("this build gives the contract entry %d no number", standingNativeWaitReadEntry)
	}
	path := "/legion/v1/issues/" + r.issue + "/record"
	ctx, cancel := replyContext(r.t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.d.base+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(number-1))
	response, err := r.d.client.Do(request)
	if err != nil {
		r.t.Fatalf("GET %s at contract %d: %v", path, number-1, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		r.t.Fatalf("GET %s at contract %d = %d %s (%v)", path, number-1, response.StatusCode, body, err)
	}
	var issue api.Issue
	if err := json.Unmarshal(body, &issue); err != nil {
		r.t.Fatalf("decode GET %s at contract %d: %v; body %s", path, number-1, err, body)
	}
	return standingRead{name: fmt.Sprintf("GET %s at contract %d", path, number-1), waits: issue.Waits, body: string(body)}
}

func (r *standingWaitRig) wantOlderClient(read standingRead, retained []standingRetained, natives ...api.WaitView) {
	r.t.Helper()
	for _, kept := range retained {
		r.wantRetained(read, kept)
	}
	if len(read.waits) != len(retained) {
		r.t.Fatalf("%s shows the waits %v, want only the %d retained waits its contract knows; body %s", read.name, waitIDs(read.waits),
			len(retained), read.body)
	}
	for _, native := range natives {
		if strings.Contains(read.body, native.ID) {
			r.t.Fatalf("%s names the native wait %s, which its contract does not have; body %s", read.name, native.ID, read.body)
		}
	}
	if strings.Contains(read.body, `"taskWaitsUnavailable"`) {
		r.t.Fatalf("%s gives taskWaitsUnavailable, a key its contract does not have; body %s", read.name, read.body)
	}
}

func (r *standingWaitRig) wantRefusalLogged(token claim.Token, failure api.Failure) {
	r.t.Helper()
	var logged []map[string]any
	for line := range strings.SplitSeq(r.d.logs.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "api: refused a wait request" && entry["claim"] == string(token) {
			logged = append(logged, entry)
		}
	}
	if len(logged) != 1 || logged[0]["code"] != failure.Code || logged[0]["reason"] != failure.Error ||
		logged[0]["route"] != "/legion/v1/claims/wait" || logged[0]["status"] != float64(http.StatusBadRequest) {
		r.t.Fatalf("the daemon logged the refusals %v of %s, want one with code %s, reason %q, route /legion/v1/claims/wait and status 400",
			logged, token, failure.Code, failure.Error)
	}
}

// TestStandingWaitsLiveSequence runs the standing waits of one issue through their whole life: a native
// wait on each of two task attempts and a retained step run wait, with one reason and their own identifiers
// and deadlines, a refused declaration, the end by news of one native wait while the retained wait of the
// same claim stands, then the end of that retained wait, a retry, a daemon restart and a deadline. Each
// expected deadline is the one the test declared, and the fake clock moves past that deadline.
func TestStandingWaitsLiveSequence(t *testing.T) {
	t.Parallel()
	r := newStandingWaitRig(t)
	a, b := r.startWork("a"), r.startWork("b")
	runs := r.seedLegacyRuns(a, b)
	now := time.Now().UTC().Truncate(time.Second)
	wakeA := now.Add(20 * time.Minute)
	nativeA := r.declareNative(a, wakeA)
	nativeB := r.declareNative(b, now.Add(30*time.Minute))
	retainedB := r.declareRetained(b, runs["b"], "retained-live-b", now.Add(50*time.Minute))
	r.stageReceipt()
	receipt := r.receipt()
	unchanged := func(when string) {
		t.Helper()
		if after := r.receipt(); after != receipt {
			t.Fatalf("%s the import receipt changed from %s to %s", when, receipt, after)
		}
	}
	r.wantStanding("while all three stand", store.SavedTaskLaunch{},
		[]standingNative{{wait: nativeA, worker: a}, {wait: nativeB, worker: b}}, []standingRetained{retainedB})
	r.wantOlderClient(r.readRecordAsOlderClient(), []standingRetained{retainedB}, nativeA, nativeB)

	refused := b.request
	refused.WaitingOn, refused.WakeAt = standingWaitReason, now.Add(25*time.Hour).Format(time.RFC3339)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", refused, false)
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil || status != http.StatusBadRequest || failure.Code != "WAIT_TOO_FAR" || failure.Error == "" {
		t.Fatalf("a declaration due in 25 hours = %d %s (%v), want 400 WAIT_TOO_FAR with its cause", status, body, err)
	}
	r.wantRefusalLogged(b.request.ClaimToken, failure)
	if waits := r.taskWaits(); len(waits) != 2 {
		t.Fatalf("Dispatch holds the task waits %+v after the refused declaration, want only the two declared", waits)
	}
	r.wantStanding("after the refused declaration", store.SavedTaskLaunch{},
		[]standingNative{{wait: nativeA, worker: a}, {wait: nativeB, worker: b}}, []standingRetained{retainedB})

	if !r.waitNews(b, nativeB.ID) {
		t.Fatalf("the news for %s did not end it", nativeB.ID)
	}
	r.wantNativeEnded(nativeB, b, report.WaitEndInterrupted)
	standing := []standingNative{{wait: nativeA, worker: a}}
	r.wantStanding("after the news ended "+nativeB.ID+" alone", store.SavedTaskLaunch{}, standing, []standingRetained{retainedB}, nativeB.ID)
	r.wantOlderClient(r.readRecordAsOlderClient(), []standingRetained{retainedB}, nativeA, nativeB)
	if !r.waitNews(b, retainedB.id) {
		t.Fatalf("the news for %s did not end it; stored %s", retainedB.id, r.storedWait(retainedB.id))
	}
	r.wantRetainedEndedByNews(retainedB)
	unchanged("after the news ended two waits,")
	r.wantStanding("after the news", store.SavedTaskLaunch{}, standing, nil, nativeB.ID, retainedB.id)

	successor := r.work(r.retry(b))
	r.wantStanding("after the retry of task b", successor.launch, standing, nil, nativeB.ID, retainedB.id)
	r.wantNativeEnded(nativeB, b, report.WaitEndInterrupted)
	unchanged("after the retry of task b,")

	workers := r.restart(a, successor)
	a = workers[0]
	standing = []standingNative{{wait: nativeA, worker: a}}
	r.wantStanding("after the daemon restarted", successor.launch, standing, nil, nativeB.ID, retainedB.id)
	unchanged("after the daemon restarted,")

	r.clock.passBeyond(wakeA)
	r.wantNativeEnded(nativeA, a, report.WaitEndDeadline)
	r.wantNativeEnded(nativeB, b, report.WaitEndInterrupted)
	r.wantStanding("after the deadline of "+nativeA.ID, successor.launch, nil, nil, nativeA.ID, nativeB.ID, retainedB.id)
	r.wantOlderClient(r.readRecordAsOlderClient(), nil, nativeA, nativeB)
	r.wantRetainedEndedByNews(retainedB)
	unchanged("after the deadline,")
}
