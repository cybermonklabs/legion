// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_comments_test.go
//
// The GitHub stand-in's issue comments (github_comments.go): made by REST and by GraphQL's
// addComment, listed in pages, made with their answer cut (DropNextWrite), which is the lost
// answer a write's key is tested against, and held before they are made until a release
// (HoldNextWrite, ReleaseHold), which keeps a write in flight while an identical one arrives.
package proxyrulestest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// commentStandOptions is the stand the rows below run against: acme's and beta's installations,
// each holding issues at write, and one repository of each.
func commentStandOptions() GitHubOptions {
	options := nodeStandOptions()
	write := map[string]string{"issues": "write", "metadata": "read"}
	options.Permissions = map[string]map[string]string{"acme": write, "beta": write}
	return options
}

// TestTheGitHubStandMakesAndListsIssueComments: POST /repos/{o}/{r}/issues/{n}/comments makes a
// comment and answers it 201 with GitHub's fields, under the installation whose token made it;
// GET of the same path lists the issue's comments oldest first, in pages, with GitHub's Link header
// naming the next and last pages; another installation's token is answered 404 and makes nothing;
// and GraphQL's addComment on a pull request's node id makes a comment on that pull request's
// conversation, the issue of its number.
func TestTheGitHubStandMakesAndListsIssueComments(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(commentStandOptions())
	service.AnswerWith(stand.Answer)
	acme, beta := stand.InstallationToken("acme"), stand.InstallationToken("beta")
	const path = "/repos/acme/widget/issues/12/comments"
	for _, body := range []string{"first", "second", "third"} {
		status, answer := standCall(t, service, http.MethodPost, path, `{"body":"`+body+`"}`, acme)
		var made GitHubComment
		if status != http.StatusCreated || json.Unmarshal([]byte(answer), &made) != nil || made.Body != body || made.ID == 0 ||
			!strings.HasPrefix(made.NodeID, "IC_") || !strings.Contains(made.HTMLURL, "/acme/widget/issues/12#issuecomment-") {
			t.Fatalf("POST %s %q answered %d %s; want 201 and the comment", path, body, status, answer)
		}
	}
	if status, answer := standCall(t, service, http.MethodPost, path, `{"body":"not beta's"}`, beta); status != http.StatusNotFound {
		t.Errorf("POST under beta's token answered %d %s; want 404", status, answer)
	}
	comments := stand.Comments("acme", "widget", 12)
	if len(comments) != 3 || comments[0].Body != "first" || comments[2].Body != "third" || comments[0].Installation != 7 {
		t.Fatalf("the stand holds %+v; want first, second and third, made under installation 7", comments)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+path+"?per_page=2&page=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+acme)
	answer, err := clientOf(service).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	var page []GitHubComment
	if err := json.NewDecoder(answer.Body).Decode(&page); err != nil || len(page) != 2 || page[0].Body != "first" {
		t.Fatalf("GET page 1 of 2 = %+v, %v; want first and second", page, err)
	}
	if link := answer.Header.Get("Link"); !strings.Contains(link, `page=2>; rel="next"`) || !strings.Contains(link, `page=2>; rel="last"`) {
		t.Errorf("GET page 1 Link = %q; want next and last naming page 2", link)
	}
	if status, last := standCall(t, service, http.MethodGet, path+"?per_page=2&page=2", "", acme); status != http.StatusOK || !strings.Contains(last, `"third"`) || strings.Contains(last, `"first"`) {
		t.Errorf("GET page 2 answered %d %s; want third alone", status, last)
	}

	pull := GitHubNodeID("PR", 1415231272, 4)
	document := `{"query":"mutation($id:ID!,$body:String!){addComment(input:{subjectId:$id,body:$body}){commentEdge{node{id url}}}}","variables":{"id":"` + pull + `","body":"by graphql"}}`
	if status, answer := standCall(t, service, http.MethodPost, "/graphql", document, beta); status != http.StatusOK || !strings.Contains(answer, "/beta/b/issues/4#issuecomment-") {
		t.Fatalf("addComment answered %d %s; want the comment on beta/b's pull request 4", status, answer)
	}
	if made := stand.Comments("beta", "b", 4); len(made) != 1 || made[0].Body != "by graphql" || made[0].Installation != 8 {
		t.Errorf("beta/b#4 holds %+v; want one comment by graphql under installation 8", made)
	}
}

// TestTheGitHubStandCutsTheAnswerOfADroppedWrite: after DropNextWrite the next comment is made
// and its answer never arrives - the client reads an error, not a status - and the call is recorded
// as dropped; the write after it is answered as ever. Both ways a comment is made drop alike.
func TestTheGitHubStandCutsTheAnswerOfADroppedWrite(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(commentStandOptions())
	service.AnswerWith(stand.Answer)
	acme := stand.InstallationToken("acme")
	const path = "/repos/acme/widget/issues/12/comments"
	send := func(body string) error {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.URL()+path, strings.NewReader(`{"body":"`+body+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+acme)
		answer, err := clientOf(service).Do(request)
		if err == nil {
			answer.Body.Close()
		}
		return err
	}
	stand.DropNextWrite()
	if err := send("lost"); err == nil {
		t.Fatal("the dropped write was answered; want its answer cut")
	}
	if err := send("answered"); err != nil {
		t.Fatalf("the write after the dropped one: %v; want it answered", err)
	}
	comments := stand.Comments("acme", "widget", 12)
	if len(comments) != 2 || comments[0].Body != "lost" || comments[1].Body != "answered" {
		t.Fatalf("the stand holds %+v; want the dropped write's comment made, then the answered one", comments)
	}
	calls := stand.Calls()
	if len(calls) != 2 || !calls[0].Dropped || calls[0].Status != 0 || calls[1].Dropped || calls[1].Status != http.StatusCreated {
		t.Errorf("the stand recorded %+v; want the first dropped with no status, the second 201", calls)
	}
	stand.DropNextWrite()
	pull := GitHubNodeID("PR", 101, 12)
	document := `{"query":"mutation{addComment(input:{subjectId:\"` + pull + `\",body:\"lost too\"}){commentEdge{node{id}}}}"}`
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.URL()+"/graphql", strings.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+acme)
	if answer, err := clientOf(service).Do(request); err == nil {
		answer.Body.Close()
		t.Fatalf("the dropped addComment was answered %d; want its answer cut", answer.StatusCode)
	}
	if comments := stand.Comments("acme", "widget", 12); len(comments) != 3 || comments[2].Body != "lost too" {
		t.Errorf("the stand holds %+v; want the dropped addComment's comment made", comments)
	}
}

// TestTheGitHubStandHoldsTheNextWrite: after HoldNextWrite the next comment waits, unmade and
// unanswered, and HeldWrites says one waits, until ReleaseHold; a second comment sent while it waits
// is made and answered at once, so the hold is of the one write; then the held one is made and
// answered after it. A hold of every write leaves the second unanswered until the release.
func TestTheGitHubStandHoldsTheNextWrite(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(commentStandOptions())
	service.AnswerWith(stand.Answer)
	acme := stand.InstallationToken("acme")
	const path = "/repos/acme/widget/issues/12/comments"
	stand.HoldNextWrite()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, service.URL()+path, strings.NewReader(`{"body":"held"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+acme)
	answered := make(chan int, 1)
	go func() {
		answer, err := clientOf(service).Do(request)
		if err != nil {
			answered <- 0
			return
		}
		answer.Body.Close()
		answered <- answer.StatusCode
	}()
	testwait.Until(t, "the stand to hold the comment", func() (int, bool) {
		n := stand.HeldWrites()
		return n, n == 1
	})
	select {
	case status := <-answered:
		t.Fatalf("the held comment was answered %d before its release", status)
	default:
	}
	if comments := stand.Comments("acme", "widget", 12); len(comments) != 0 {
		t.Fatalf("the stand made %+v while the comment was held; want none", comments)
	}
	if status, answer := standCall(t, service, http.MethodPost, path, `{"body":"not held"}`, acme); status != http.StatusCreated {
		t.Fatalf("the comment sent while the first was held answered %d %s; want 201", status, answer)
	}
	select {
	case status := <-answered:
		t.Fatalf("the held comment was answered %d before its release", status)
	default:
	}
	if held, comments := stand.HeldWrites(), stand.Comments("acme", "widget", 12); held != 1 || len(comments) != 1 || comments[0].Body != "not held" {
		t.Fatalf("while the first was held the stand holds %d writes and the comments %+v; want it still held and the second made", held, comments)
	}
	stand.ReleaseHold()
	if status := testwait.Receive(t, "the released comment's answer", answered); status != http.StatusCreated {
		t.Fatalf("the released comment answered %d; want 201", status)
	}
	if held, comments := stand.HeldWrites(), stand.Comments("acme", "widget", 12); held != 0 || len(comments) != 2 || comments[1].Body != "held" {
		t.Errorf("the stand holds %d writes and the comments %+v; want none held, the second comment, then the held one", held, comments)
	}
}
