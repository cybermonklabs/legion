package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const resultItemClaimCheck = ":::check{#item surface=\"api\" run=\"go test item\" negative_control=\"Remove item admission.\"}\n" +
	"The admitted pull request retains its check evidence.\n:::\n"

func resultItemClaimDocument(t *testing.T, f itemConsumerFixture) {
	t.Helper()
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", resultItemClaimCheck)
}

func resultItemClaimPass(t *testing.T, f itemConsumerFixture, commit string) string {
	t.Helper()
	response := f.send(t, http.MethodPost, "/api/v1/issues/"+f.visible+"/results",
		resultBody("item", "pass", commit, map[string]any{
			"role": "", "run": "go test item", "surface": "api", "observed": "The admitted item answers.",
		}), accessOwner)
	requireTaken(t, "record the item's real source pass", response, http.StatusCreated)
	return decodeBody[recordedResult](t, response).Result.ID
}

func resultItemClaimFill(t *testing.T, f itemConsumerFixture, phase string) {
	t.Helper()
	if phase == "before fill" {
		seedExec(t, f.database, "retain pre-fill pull request targets", `alter table pull_request_heads disable trigger user;
			update pull_request_heads set target_project_keys=null,target_owner_required=null,target_parties=null where repo='acme/widgets';
			alter table pull_request_heads enable trigger user`)
		return
	}
	if err := f.database.FillKeys(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if done, err := f.database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Fatalf("completed item key fill = %t, %v", done, err)
	}
}

func resultItemClaimBases(t *testing.T, f itemConsumerFixture, check displaymodel.CheckBlock, login string, want []int, ownResult string) {
	t.Helper()
	if check.BlockID != "item" || check.PassStands.Answer != model.PassStandsYes {
		t.Errorf("check and its standing passes as %s = %+v; want item with a standing pass", login, check)
	}
	basisOf := func(number int) model.CheckBasis {
		return model.CheckBasis{
			Kind: model.CheckBasisPullRequest, Commit: fmt.Sprintf("%040d", number), PullRequest: &number,
			LearnedAt: &model.BasisLearnedAt{At: f.at, Kind: model.BasisLearnedReadAt},
		}
	}
	var expected []model.CheckBasis
	for _, number := range slices.Backward(want) {
		expected = append(expected, basisOf(number))
	}
	if !reflect.DeepEqual(check.ComparedWith, expected) {
		t.Errorf("complete compared_with as %s = %+v; want %+v", login, check.ComparedWith, expected)
	}
	var subjects []model.CheckBasis
	for _, subject := range check.PassStands.Subjects {
		subjects = append(subjects, subject.Basis)
		if subject.Answer != model.PassStandsYes {
			t.Errorf("subject as %s lost its pass: %+v", login, subject)
		}
	}
	if !reflect.DeepEqual(subjects, expected) {
		t.Errorf("complete pass_stands subject bases as %s = %+v; want %+v", login, subjects, expected)
	}
	foundOwn := false
	for _, result := range check.Results {
		if result.ID == ownResult {
			foundOwn = true
		}
		if result.Verdict != "pass" {
			t.Errorf("stored verdict changed as %s: %+v", login, result)
		}
		if result.CommitStands == nil || result.CommitStands.Basis == nil {
			continue
		}
		basis := *result.CommitStands.Basis
		if basis.PullRequest == nil || !slices.Contains(want, *basis.PullRequest) {
			t.Errorf("nested result basis as %s names an inaccessible item: %+v", login, result)
			continue
		}
		if expected := basisOf(*basis.PullRequest); !reflect.DeepEqual(basis, expected) {
			t.Errorf("complete nested result basis as %s = %+v; want %+v", login, basis, expected)
		}
	}
	if !foundOwn {
		t.Errorf("the own-source result %s disappeared as %s", ownResult, login)
	}
}

func TestResultComparisonsProtectAdditionalItemClaimsBeforeAndAfterFill(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	resultItemClaimDocument(t, f)
	var ownResult string
	for _, number := range itemConsumerNumbers {
		id := resultItemClaimPass(t, f, fmt.Sprintf("%040d", number))
		if number == 7101 {
			ownResult = id
		}
	}
	read := func(t *testing.T, login string, want []int) {
		t.Helper()
		for _, route := range []struct {
			path string
			v2   bool
		}{{"/api/v1/issues/" + f.visible + "/results", false}, {"/api/v2/issues/" + f.visible + "/checks", true}} {
			response := f.send(t, http.MethodGet, route.path, nil, login)
			requireTaken(t, "read mounted result comparisons", response, http.StatusOK)
			var checks []displaymodel.CheckBlock
			if route.v2 {
				checks = decodeBody[struct {
					Items []displaymodel.CheckBlock `json:"items"`
				}](t, response).Items
			} else {
				checks = decodeBody[issueResults](t, response).Checks
			}
			if len(checks) != 1 {
				t.Fatalf("result checks as %s on %s = %s; want the visible check", login, route.path, response.Body)
			}
			resultItemClaimBases(t, f, checks[0], login, want, ownResult)
		}
	}
	t.Run("no private projects", func(t *testing.T) {
		read(t, accessFull, itemConsumerNumbers)
	})
	f.makePrivate(t, "ITEMHIDE")
	for _, phase := range []string{"before fill", "after fill"} {
		resultItemClaimFill(t, f, phase)
		t.Run(phase, func(t *testing.T) {
			for _, reader := range []struct {
				login string
				want  []int
			}{{accessFull, []int{7101}}, {accessRestricted, []int{7101}}, {accessOwner, itemConsumerNumbers}} {
				t.Run(reader.login, func(t *testing.T) { read(t, reader.login, reader.want) })
			}
		})
	}
	invalid := f.send(t, http.MethodGet, "/api/v2/issues/"+f.visible+"/checks?at=not-a-commit", nil, accessFull)
	if invalid.Code != http.StatusBadRequest || responseCode(t, invalid) != "INVALID_QUERY" {
		t.Errorf("malformed comparison commit = %d %s; want 400 INVALID_QUERY", invalid.Code, invalid.Body)
	}
}

func TestResultCarriesRequireAnAdmittedSharedPullRequest(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	resultItemClaimDocument(t, f)
	for _, number := range itemConsumerNumbers {
		from := fmt.Sprintf("%040d", number+10000)
		seedExec(t, f.database, "retain a genuine former-head association", `insert into pull_request_former_heads(repo,number,head_sha,event_at)
			values($1,$2,$3,$4)`, itemConsumerRepo, number, from, f.at)
		resultItemClaimPass(t, f, from)
	}
	body := func(from, to string) map[string]any {
		return map[string]any{"check": "item", "commit": to, "carried_from": from, "reason": "Only the base branch was merged."}
	}
	preview := func(t *testing.T, login string, want []int) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues/" + f.visible + "/result-carries/dry-run"
			for _, number := range itemConsumerNumbers {
				from, to := fmt.Sprintf("%040d", number+10000), fmt.Sprintf("%040d", number)
				response := f.send(t, http.MethodPost, path, body(from, to), login)
				if number == itemConsumerUnread && slices.Contains(want, number) {
					// The fixture has a limited member from the start.
					if response.Code != http.StatusConflict || responseCode(t, response) != "CHECK_CONTENDED" {
						t.Errorf("carry through unread #%d as %s = %d %s; want 409 CHECK_CONTENDED", number, login, response.Code, response.Body)
					}
					continue
				}
				if slices.Contains(want, number) {
					requireTaken(t, "preview a carry through an admitted item", response, http.StatusOK)
					line := decodeBody[checkResultDryRun](t, response).Line
					if !strings.Contains(line, "carried from "+from) {
						t.Errorf("carry preview as %s lost source provenance: %s", login, response.Body)
					}
					continue
				}
				missing := f.send(t, http.MethodPost, path, body(from, strings.Repeat("f", 40)), login)
				if response.Code != http.StatusConflict || missing.Code != response.Code ||
					responseCode(t, response) != "CARRY_SOURCE_NOT_IN_PULL_REQUEST" || responseCode(t, missing) != responseCode(t, response) {
					t.Errorf("carry of hidden item #%d as %s = %d %s; missing shared item = %d %s", number, login,
						response.Code, response.Body, missing.Code, missing.Body)
				}
			}
		}
	}
	t.Run("no private projects", func(t *testing.T) { preview(t, accessFull, itemConsumerNumbers) })
	f.makePrivate(t, "ITEMHIDE")
	for _, phase := range []string{"before fill", "after fill"} {
		resultItemClaimFill(t, f, phase)
		// Full members alone read a head whose keys are not filled.
		limited := []int{7101}
		if phase == "before fill" {
			limited = nil
		}
		t.Run(phase, func(t *testing.T) {
			for _, reader := range []struct {
				login string
				want  []int
			}{{accessFull, []int{7101}}, {accessRestricted, limited}, {accessOwner, itemConsumerNumbers}} {
				t.Run(reader.login, func(t *testing.T) { preview(t, reader.login, reader.want) })
			}
		})
	}
	for index, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + f.visible + "/result-carries"
		number := 7103 - index
		from, to := fmt.Sprintf("%040d", number+10000), fmt.Sprintf("%040d", number)
		response := f.send(t, http.MethodPost, path, body(from, to), accessFull)
		if response.Code != http.StatusConflict || responseCode(t, response) != "CARRY_SOURCE_NOT_IN_PULL_REQUEST" {
			t.Errorf("record a carry through a hidden item = %d %s; want 409 CARRY_SOURCE_NOT_IN_PULL_REQUEST", response.Code, response.Body)
		}
		var rows, events int
		if err := f.database.Pool.QueryRow(t.Context(), `select
			(select count(*) from check_results where check_issue_key=$1 and commit_sha=$2),
			(select count(*) from events where issue_key=$1 and type='result.recorded' and payload->>'commit_sha'=$2)`,
			f.visible, to).Scan(&rows, &events); err != nil || rows != 0 || events != 0 {
			t.Errorf("refused carry stored %d results and %d events: %v", rows, events, err)
		}
		positive := f.send(t, http.MethodPost, path, body(from, to), accessOwner)
		requireTaken(t, "record the same carry with every claim project visible", positive, http.StatusCreated)
		result := decodeBody[recordedResult](t, positive).Result
		if result.Verdict != "pass" || result.CommitSHA != to || result.CarriedFrom == nil || *result.CarriedFrom != from ||
			result.Run != "go test item" || result.Surface != "api" {
			t.Errorf("admitted carry lost copied source evidence: %+v", result)
		}
	}
}

// TestACarryOverUnreadWordsSaysWhetherAnotherTryHelps: with nothing hidden from anybody a pass carries through a pull
// request whose words Dispatch has not read, and the copy keeps the key of what a reader of every project alone reads.
// Once a project is private such a carry is refused: until the words are read, and for good where GitHub does not give
// them or where the pass was itself carried without them. The dry run answers as the write does, and no refusal stores a
// result or tells a member outside that project more than that the commits share no pull request. Controls: let
// PullRequestWordsGone answer false, or leave out the case of the source's own key, and that refusal asks for another try.
func TestACarryOverUnreadWordsSaysWhetherAnotherTryHelps(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	f.admitEveryone(t)
	issue := f.linkUnreadPullRequest(t)
	uploadDocument(t, f.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	requireTaken(t, "record the first pass", f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		resultBody("k1", "pass", formerA, map[string]any{"role": "", "run": "go test source.go"}), accessOwner), http.StatusCreated)
	carry := func(version, suffix, from, to, login string) *httptest.ResponseRecorder {
		t.Helper()
		return f.send(t, http.MethodPost, "/api/"+version+"/issues/"+issue+"/result-carries"+suffix,
			map[string]any{"check": "k1", "commit": to, "carried_from": from, "reason": carryReason}, login)
	}
	requireTaken(t, "preview a carry while nothing is hidden", carry("v2", "/dry-run", formerA, formerB, accessOwner), http.StatusOK)
	written := carry("v2", "", formerA, formerB, accessOwner)
	requireTaken(t, "carry the pass while nothing is hidden", written, http.StatusCreated)
	var kept []string
	if err := f.database.Pool.QueryRow(t.Context(), `select copied_project_keys from check_results where id = $1::uuid`,
		decodeBody[recordedResult](t, written).Result.ID).Scan(&kept); err != nil || !slices.Contains(kept, store.EveryProjectTarget) {
		t.Fatalf("the carried pass keeps the projects %q (%v), want %q among them", kept, err, store.EveryProjectTarget)
	}

	requireRefusal := func(when, from, code, retryAfter, words string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			for _, suffix := range []string{"", "/dry-run"} {
				refused := carry(version, suffix, from, formerC, accessOwner)
				if refused.Code != http.StatusConflict || responseCode(t, refused) != code || refused.Header().Get("Retry-After") != retryAfter ||
					!strings.Contains(refused.Body.String(), words) {
					t.Errorf("%s, %s%s answers %d %s with Retry-After %q; want 409 %s with %q, saying %q", when, version, suffix,
						refused.Code, refused.Body, refused.Header().Get("Retry-After"), code, retryAfter, words)
				}
				for _, private := range []string{"ITEMHIDE", fmt.Sprint(linkedUnread)} {
					if strings.Contains(refused.Body.String(), private) {
						t.Errorf("%s, %s%s names %s: %s", when, version, suffix, private, refused.Body)
					}
				}
				outside, apart := carry(version, suffix, from, formerC, accessFull), carry(version, suffix, from, strings.Repeat("f", 40), accessFull)
				if outside.Code != apart.Code || responseCode(t, outside) != "CARRY_SOURCE_NOT_IN_PULL_REQUEST" || responseCode(t, apart) != responseCode(t, outside) {
					t.Errorf("%s, %s%s answers a member outside the private project %d %s, and for commits of no pull request %d %s", when, version, suffix,
						outside.Code, outside.Body, apart.Code, apart.Body)
				}
			}
		}
		var stored int
		if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where commit_sha = $1`, formerC).Scan(&stored); err != nil || stored != 0 {
			t.Errorf("%s, the refused carries stored %d results (%v), want none", when, stored, err)
		}
	}
	const carriedBefore = "was itself carried before"
	again, waits := "run the check at "+formerC+" and record a new result", strconv.Itoa(unreadWordsRetryAfter)
	f.makePrivate(t, "ITEMHIDE")
	requireRefusal("while the words can still come", formerA, "CHECK_CONTENDED", waits, "retry")
	requireRefusal("while the words can still come", formerB, "CHECK_CANNOT_BE_CARRIED", "", carriedBefore)
	f.refuseWords(t)
	requireRefusal("where GitHub does not give the words", formerA, "CHECK_CANNOT_BE_CARRIED", "", again)

	f.deliver(t, delivery.DeliveryPullRequest{Number: linkedUnread, Title: "Unread work"})
	f.settleClaims(t)
	for _, suffix := range []string{"", "/dry-run"} {
		if refused := carry("v2", suffix, formerB, formerC, accessOwner); refused.Code != http.StatusConflict || responseCode(t, refused) != "CHECK_CANNOT_BE_CARRIED" {
			t.Errorf("once the words are read, a pass that was carried without them answers %d %s, want 409 CHECK_CANNOT_BE_CARRIED", refused.Code, refused.Body)
		}
	}
	requireTaken(t, "carry the first pass once the words are read", carry("v2", "", formerA, formerC, accessOwner), http.StatusCreated)
}

// TestACarryThroughUnreadWordsIsForReadersOfEveryProject: the words of the pull request can name any project, and a
// result has no link to it, so no fill finds that project later. A member outside the private project may see the project
// of the result, and reads neither the carry nor the carry of that carry. The last step is the control: with the keys that
// a fill finds, and without the mark, the same row is theirs to read.
func TestACarryThroughUnreadWordsIsForReadersOfEveryProject(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	f.admitEveryone(t)
	issue := f.linkUnreadPullRequest(t)
	uploadDocument(t, f.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	record := func(what, path string, body map[string]any) string {
		t.Helper()
		answer := f.send(t, http.MethodPost, "/api/v1/issues/"+issue+path, body, accessOwner)
		requireTaken(t, what, answer, http.StatusCreated)
		return decodeBody[recordedResult](t, answer).Result.ID
	}
	carry := func(from, to string) string {
		t.Helper()
		return record("carry "+from+" to "+to, "/result-carries", map[string]any{"check": "k1", "commit": to, "carried_from": from, "reason": carryReason})
	}
	pass := record("record the pass", "/results", resultBody("k1", "pass", formerA, map[string]any{"role": "", "run": "go test source.go"}))
	first := carry(formerA, formerB)
	second := carry(formerB, formerC)
	requireCarries := func(when, login string, want int) {
		t.Helper()
		if got := f.countAs(t, login, `select count(*) from check_results where id = any($1::uuid[])`, []string{first, second}); got != want {
			t.Errorf("%s, %s reads %d of the two carries, want %d", when, login, got, want)
		}
	}
	requireCarries("while everything is public", accessFull, 2)

	f.makePrivate(t, "ITEMHIDE")
	requireCarries("once a project is private", accessOwner, 2)
	requireCarries("once a project is private", accessFull, 0)
	if got := f.countAs(t, accessFull, `select count(*) from check_results where id = $1::uuid`, pass); got != 1 {
		t.Errorf("%s reads %d of the pass that names no pull request, want it", accessFull, got)
	}
	for commit, id := range map[string]string{formerB: first, formerC: second} {
		read := f.send(t, http.MethodGet, "/api/v2/issues/"+issue+"/checks?at="+commit, nil, accessFull)
		requireTaken(t, "read the checks at "+commit, read, http.StatusOK)
		if strings.Contains(read.Body.String(), id) {
			t.Errorf("the checks at %s show %s a carry through a pull request with unread words: %s", commit, accessFull, read.Body)
		}
	}
	f.deliver(t, delivery.DeliveryPullRequest{Number: linkedUnread, Title: "Unread work"})
	f.settleClaims(t)
	stamp := func(id string) (marked bool) {
		t.Helper()
		if err := f.database.Pool.QueryRow(t.Context(), `update check_results set project_key = project_key where id = $1::uuid
			returning $2 = any(target_project_keys)`, id, store.EveryProjectTarget).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		return marked
	}
	for _, id := range []string{first, second} {
		if !stamp(id) {
			t.Errorf("the next stamp of the carry %s took its mark", id)
		}
	}
	requireCarries("once the words are read and each carry is stamped again", accessFull, 0)

	rewriteStoredResult(t, f.database, first, `target_project_keys = null, copied_project_keys = array_remove(copied_project_keys, '`+store.EveryProjectTarget+`')`)
	if stamp(first) {
		t.Fatal("control: the carry got the mark from its sources")
	}
	requireCarries("control: without the mark", accessFull, 1)
}

// beforeResultIsStored runs run once, before the statement that stores a check result.
type beforeResultIsStored struct {
	armed, ran atomic.Bool
	run        func() error
	err        error
}

func (hook *beforeResultIsStored) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into check_results") && hook.armed.CompareAndSwap(true, false) {
		hook.err = hook.run()
		hook.ran.Store(true)
	}
	return ctx
}

func (*beforeResultIsStored) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestACarryIsJudgedAgainWhereAProjectTurnsPrivateInIt: a project turns private after a carry has found that nothing is
// hidden, and before its copy is kept. The carry answers as one that starts afterwards, and stores nothing. Control:
// without the new attempt in recordResultUnderOwnerLocks it answers 500.
func TestACarryIsJudgedAgainWhereAProjectTurnsPrivateInIt(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	hook := &beforeResultIsStored{}
	f := newItemConsumerFixtureOn(t, testServerOptions{tracer: hook})
	f.admitEveryone(t)
	issue := f.linkUnreadPullRequest(t)
	uploadDocument(t, f.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	requireTaken(t, "record the first pass", f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		resultBody("k1", "pass", formerA, map[string]any{"role": "", "run": "go test source.go"}), accessOwner), http.StatusCreated)
	hook.run = func() error {
		_, err := f.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'ITEMHIDE'`)
		return err
	}
	hook.armed.Store(true)
	refused := f.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/result-carries",
		map[string]any{"check": "k1", "commit": formerB, "carried_from": formerA, "reason": carryReason}, accessOwner)
	if !hook.ran.Load() || hook.err != nil {
		t.Fatalf("the project did not turn private inside the carry: ran=%t error=%v", hook.ran.Load(), hook.err)
	}
	if refused.Code != http.StatusConflict || responseCode(t, refused) != "CHECK_CONTENDED" ||
		refused.Header().Get("Retry-After") != strconv.Itoa(unreadWordsRetryAfter) {
		t.Errorf("the carry answers %d %s with Retry-After %q, want 409 CHECK_CONTENDED with %d", refused.Code, refused.Body,
			refused.Header().Get("Retry-After"), unreadWordsRetryAfter)
	}
	var stored int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where commit_sha = $1`, formerB).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("the refused carry stored %d results (%v), want none", stored, err)
	}
}

func TestHiddenFailingItemSubjectStillBlocksAnIssueClose(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	resultItemClaimDocument(t, f)
	seedExec(t, f.database, "retain a merged pull request beside the open check subjects", `update pull_request_heads
		set state='merged',merge_commit_sha=$1,merged_at=$2 where repo=$3 and number=7105`,
		strings.Repeat("e", 40), f.at, itemConsumerRepo)
	var ownResult, failedResult string
	for _, number := range itemConsumerNumbers {
		commit := fmt.Sprintf("%040d", number)
		if number != 7103 {
			id := resultItemClaimPass(t, f, commit)
			if number == 7101 {
				ownResult = id
			}
			continue
		}
		response := f.send(t, http.MethodPost, "/api/v1/issues/"+f.visible+"/results",
			resultBody("item", "fail", commit, map[string]any{
				"role": "", "run": "go test item", "surface": "api", "observed": "The check fails at this head.",
			}), accessOwner)
		requireTaken(t, "record the hidden item's real failing result", response, http.StatusCreated)
		failedResult = decodeBody[recordedResult](t, response).Result.ID
	}
	read := func(t *testing.T, login string, all bool) {
		t.Helper()
		for _, route := range []struct {
			path string
			v2   bool
		}{{"/api/v1/issues/" + f.visible + "/results", false}, {"/api/v2/issues/" + f.visible + "/checks", true}} {
			response := f.send(t, http.MethodGet, route.path, nil, login)
			requireTaken(t, "read the verdict before projecting item identities", response, http.StatusOK)
			var checks []displaymodel.CheckBlock
			if route.v2 {
				checks = decodeBody[struct {
					Items []displaymodel.CheckBlock `json:"items"`
				}](t, response).Items
			} else {
				checks = decodeBody[issueResults](t, response).Checks
			}
			if len(checks) != 1 {
				t.Fatalf("checks as %s = %s; want the visible item check", login, response.Body)
			}
			check := checks[0]
			if check.BlockID != "item" || check.PassStands.Answer != model.PassStandsNo {
				t.Errorf("hidden failing subject changed the verdict as %s: %+v", login, check)
			}
			wantBases, wantSubjects := []int{7101}, []int{7101}
			if all {
				wantBases, wantSubjects = []int{7105, 7104, 7103, 7102, 7101}, []int{7104, 7103, 7102, 7101}
			}
			var bases, subjects []int
			for _, basis := range check.ComparedWith {
				if basis.PullRequest == nil {
					t.Errorf("pull request comparison as %s has no item identity: %+v", login, basis)
					continue
				}
				bases = append(bases, *basis.PullRequest)
			}
			for _, subject := range check.PassStands.Subjects {
				if subject.Basis.PullRequest == nil {
					t.Errorf("pull request subject as %s has no item identity: %+v", login, subject)
					continue
				}
				number := *subject.Basis.PullRequest
				subjects = append(subjects, number)
				answer, reason := model.PassStandsYes, ""
				if number == 7103 {
					answer, reason = model.PassStandsNo, model.PassSubjectReasonFail
				}
				if subject.Answer != answer || subject.Reason != reason {
					t.Errorf("subject #%d as %s = %+v; want %s %s", number, login, subject, answer, reason)
				}
			}
			if !slices.Equal(bases, wantBases) || !slices.Equal(subjects, wantSubjects) {
				t.Errorf("projected failing check as %s has bases %v and subjects %v; want %v and %v",
					login, bases, subjects, wantBases, wantSubjects)
			}
			foundOwn, foundFailure := false, false
			for _, result := range check.Results {
				switch result.ID {
				case ownResult:
					foundOwn = true
					if result.Verdict != "pass" {
						t.Errorf("own-source result changed as %s: %+v", login, result)
					}
				case failedResult:
					foundFailure = true
					if result.Verdict != "fail" {
						t.Errorf("allowed failure row changed as %s: %+v", login, result)
					}
					if !all && result.CommitStands != nil && result.CommitStands.Basis != nil {
						t.Errorf("retained failure row exposes its hidden PR basis as %s: %+v", login, result)
					}
				}
			}
			if !foundOwn || !foundFailure {
				t.Errorf("item projection removed an independently readable result as %s: own=%t failure=%t", login, foundOwn, foundFailure)
			}
		}
		for _, version := range []string{"v1", "v2"} {
			response := f.send(t, http.MethodPatch, "/api/"+version+"/issues/"+f.visible,
				map[string]any{"status": "done"}, login)
			if response.Code != http.StatusConflict || responseCode(t, response) != "ISSUE_CHECKS_NOT_PASSING" {
				t.Errorf("close through %s as %s ignored a hidden failing subject: %d %s", version, login, response.Code, response.Body)
			}
		}
		var status, verdict string
		var closes int
		if err := f.database.Pool.QueryRow(t.Context(), `select i.status,r.verdict,
			(select count(*) from events where issue_key=i.key and type='issue.closed')
			from issues i join check_results r on r.id=$2::uuid where i.key=$1`,
			f.visible, failedResult).Scan(&status, &verdict, &closes); err != nil || status == "done" || verdict != "fail" || closes != 0 {
			t.Errorf("refused close as %s changed stored evidence: status=%q verdict=%q closes=%d error=%v",
				login, status, verdict, closes, err)
		}
	}
	t.Run("no private projects", func(t *testing.T) { read(t, accessFull, true) })
	f.makePrivate(t, "ITEMHIDE")
	for _, phase := range []string{"before fill", "after fill"} {
		resultItemClaimFill(t, f, phase)
		t.Run(phase, func(t *testing.T) {
			for _, reader := range []struct {
				login string
				all   bool
			}{{accessFull, false}, {accessRestricted, false}, {accessOwner, true}} {
				t.Run(reader.login, func(t *testing.T) { read(t, reader.login, reader.all) })
			}
		})
	}
	retracted := f.send(t, http.MethodPost, "/api/v1/results/"+failedResult+"/retract",
		map[string]any{"reason": "The failed observation was corrected."}, accessOwner)
	requireTaken(t, "retract the only failing observation", retracted, http.StatusCreated)
	resultItemClaimPass(t, f, fmt.Sprintf("%040d", 7103))
	closed := f.send(t, http.MethodPatch, "/api/v2/issues/"+f.visible, map[string]any{"status": "done"}, accessFull)
	requireTaken(t, "close once every internal subject has a standing pass", closed, http.StatusOK)
	var status string
	if err := f.database.Pool.QueryRow(t.Context(), `select status from issues where key=$1`, f.visible).Scan(&status); err != nil || status != "done" {
		t.Errorf("authorized passing close stored status %q: %v", status, err)
	}
}
