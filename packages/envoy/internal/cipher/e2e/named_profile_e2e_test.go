package e2e

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// namedProfileFile holds what the four requests were answered under a named profile before the
// policy store, recorded at the commit it names. The answers of a build that decides through Cedar
// must be those answers: a command that works today must work after, with no change of its own.
const namedProfileFile = "testdata/named-profile-before.json"

// recordNamedProfile writes this run's answers to that file in place of comparing them with the
// recorded ones. It is the only way the file is written: its answers must come from a build before
// the policy store, which no build of this tree can produce.
var recordNamedProfile = flag.String("record", "",
	"write the named-profile answers to this file instead of comparing them with "+namedProfileFile)

// namedProfileRecordCommand is what writes namedProfileFile. Every refusal of a file that holds no
// recording names it, since the reader of a failing comparison has no other way to learn where the
// recorded answers come from or how to make them.
const namedProfileRecordCommand = "go test ./internal/cipher/e2e/ -count=1 " +
	"-run '^TestNamedProfileBeforeAndAfter$' -record " + namedProfileFile +
	" (from packages/envoy, with " + storetest.DatabaseURLEnv +
	" set, in a checkout of the commit before the policy store, which the run writes into the file)"

// notRecorded is the value the committed file holds for every answer no run has written yet. A
// placeholder that compared equal to an answer, or a file of no answers that compared equal to
// nothing, would read as a clean pass over answers nobody ever measured.
const notRecorded = "NOT RECORDED"

// namedProfilePulls is a repository route the stand does not serve, so its answer is GitHub's own
// 404; namedProfileComments is one the stand does serve, on a repository the profile permits, so
// its answer is a real body read from GitHub. Without the second, every authorized answer of this
// golden would be a route GitHub does not serve.
const (
	namedProfilePulls    = "/repos/" + widgets + "/pulls"
	namedProfileComments = "/repos/" + widgets + "/issues/1/comments"
)

// The five requests, which together take each path through the GitHub binding: an owner-only
// route, a repository route the stand serves and one it does not, each admitted by the profile,
// and two routes the proxy refuses before any decision because they name no repository.
var namedProfilePaths = []string{runnersOfAcme, namedProfileComments, namedProfilePulls, "/user", "/search/issues"}

// namedProfileRequest is how an answer names its request, in the file and in a difference.
func namedProfileRequest(path string) string { return http.MethodGet + " " + path }

// namedProfileAnswer is the whole of one request's answer: the status and the body the client
// read, whether Cipher wrote them or GitHub did, and whether the request reached GitHub at all.
// Seen is what the file says in its own text about a refusal stopping before any forward, which a
// status and a body cannot tell apart from an answer GitHub gave.
type namedProfileAnswer struct {
	Request string `json:"request"`
	Status  int    `json:"status"`
	Seen    bool   `json:"seen"`
	Body    string `json:"body"`
}

// namedProfileRecord is namedProfileFile: the answers and the commit they were recorded at, which
// the reader of a difference needs to tell which build the old answers belong to. Answers are the
// requests' answers under a declared kind the credential's tag names; InlineAnswers are the same
// requests' under the profile's own proxy block in a file of no kinds, since a file that declares
// kinds refuses such a block.
type namedProfileRecord struct {
	Generator     string               `json:"generator"`
	Commit        string               `json:"commit"`
	Answers       []namedProfileAnswer `json:"answers"`
	InlineAnswers []namedProfileAnswer `json:"inline_answers"`
}

const namedProfileGenerator = "written by packages/envoy/internal/cipher/e2e/named_profile_e2e_test.go: " +
	namedProfileRecordCommand

// namedProfileAnswers sends the four requests through the proxy under the grant's placeholder, as
// a command sends them: the placeholder comes from the slot the profile's own value gives the
// release (placeholder), and the host is the one the stand serves, which is how `gh api` is driven
// against an isolated stand.
func namedProfileAnswers(t *testing.T, r *policyRig, password string, slots map[string]map[string]string, profile string) []namedProfileAnswer {
	t.Helper()
	held := placeholder(t, slots, profile)
	answers := make([]namedProfileAnswer, 0, len(namedProfilePaths))
	for _, path := range namedProfilePaths {
		before := len(r.Stand.Calls())
		status, body := r.through(t, password, held, proxyCall{host: gitHubAPIHost, path: path})
		seen := false
		for _, call := range r.Stand.Calls()[before:] {
			seen = seen || (call.Method == http.MethodGet && call.Path == path)
		}
		answers = append(answers, namedProfileAnswer{
			Request: namedProfileRequest(path), Status: status, Seen: seen, Body: namedProfileBody(string(body)),
		})
	}
	return answers
}

// answerID is the identifier Cipher puts in each refusal of its own, which is a nonce of that one
// request. namedProfileBody replaces it with a fixed mark, and touches nothing else: the refusal's
// words are what this check compares, since a gh api user must read the same instruction before
// and after the policy store. The recorder that writes the file holds the same two declarations,
// so both sides of the comparison normalise identically and the committed file holds a body a
// reader can rely on rather than one request's nonce.
//
// The other two answers are the stand's own 404, whose body lists the routes it serves from an
// ordered slice (proxyrulestest.githubServed over githubRoutes), so that body is already stable
// run to run and needs no normalising.
var answerID = regexp.MustCompile(`\(answer [0-9a-f]+\)`)

func namedProfileBody(body string) string {
	return answerID.ReplaceAllString(body, "(answer <id>)")
}

// namedProfileDifferences is each request whose answer differs from the recorded one, named with
// both answers. The comparison is this function alone, so the control drives the same comparison
// the committed file is read by.
func namedProfileDifferences(recorded, got []namedProfileAnswer) []string {
	was := make(map[string]namedProfileAnswer, len(recorded))
	for _, answer := range recorded {
		was[answer.Request] = answer
	}
	var differences []string
	sent := make(map[string]bool, len(got))
	for _, answer := range got {
		sent[answer.Request] = true
		before, held := was[answer.Request]
		switch {
		case !held:
			differences = append(differences, fmt.Sprintf("%s is answered %d %q and was recorded as nothing",
				answer.Request, answer.Status, answer.Body))
		case before.Status != answer.Status || before.Body != answer.Body || before.Seen != answer.Seen:
			differences = append(differences, fmt.Sprintf("%s was %d %q (reached GitHub: %t) and is %d %q (reached GitHub: %t)",
				answer.Request, before.Status, before.Body, before.Seen, answer.Status, answer.Body, answer.Seen))
		}
	}
	for _, answer := range recorded {
		if !sent[answer.Request] {
			differences = append(differences, fmt.Sprintf("%s was %d %q and is sent no longer",
				answer.Request, answer.Status, answer.Body))
		}
	}
	return differences
}

// namedProfileUnrecorded is why a file holds no recording of the four requests, and "" for one
// that does. It reads the requests this test sends rather than the answers the file holds, so a
// file of no answers is refused here instead of comparing equal to a set it has nothing to say
// about.
func namedProfileUnrecorded(record namedProfileRecord) string {
	if record.Commit == "" || record.Commit == notRecorded {
		return fmt.Sprintf("it names no commit it was recorded at (%q)", record.Commit)
	}
	var missing []string
	for _, shape := range []struct {
		name    string
		answers []namedProfileAnswer
	}{{"under the declared kind", record.Answers}, {"under the inline block", record.InlineAnswers}} {
		held := make(map[string]namedProfileAnswer, len(shape.answers))
		for _, answer := range shape.answers {
			held[answer.Request] = answer
		}
		for _, path := range namedProfilePaths {
			request := namedProfileRequest(path)
			switch answer, found := held[request]; {
			case !found:
				missing = append(missing, request+" "+shape.name+" (absent)")
			case answer.Status == 0 || answer.Body == notRecorded:
				missing = append(missing, request+" "+shape.name+" (not recorded)")
			}
		}
	}
	if len(missing) > 0 {
		return "it holds no answer of " + strings.Join(missing, ", ")
	}
	return ""
}

// readNamedProfileRecord is the committed recording, and fails the test naming the recording
// command for a file that is none.
func readNamedProfileRecord(t *testing.T) namedProfileRecord {
	t.Helper()
	raw, err := os.ReadFile(namedProfileFile)
	if err != nil {
		t.Fatalf("read %s: %v\nrecord it with %s", namedProfileFile, err, namedProfileRecordCommand)
	}
	var record namedProfileRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("decode %s: %v\nrecord it with %s", namedProfileFile, err, namedProfileRecordCommand)
	}
	if why := namedProfileUnrecorded(record); why != "" {
		t.Fatalf("%s is no recording of the answers before the policy store: %s\nrecord it with %s",
			namedProfileFile, why, namedProfileRecordCommand)
	}
	return record
}

// writeNamedProfileRecord writes the recording the comparing runs read.
func writeNamedProfileRecord(t *testing.T, path string, record namedProfileRecord) {
	t.Helper()
	encoded, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatalf("encode the named-profile answers: %v", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Logf("wrote %d answers under the declared kind and %d under the inline block to %s, recorded at %s",
		len(record.Answers), len(record.InlineAnswers), path, record.Commit)
}

// namedProfileHeadCommit is the commit the recording run is at, read from the checkout rather than
// typed: the file names what its answers came from, and a name given by hand can name a build that
// never produced them.
func namedProfileHeadCommit(t *testing.T) string {
	t.Helper()
	out, err := exec.CommandContext(testwait.Context(t), "git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("read the commit to record at (git rev-parse HEAD): %v\nrecord with %s", err, namedProfileRecordCommand)
	}
	commit := strings.TrimSpace(string(out))
	if commit == "" {
		t.Fatalf("git rev-parse HEAD answered no commit\nrecord with %s", namedProfileRecordCommand)
	}
	return commit
}

// TestNamedProfileBeforeAndAfter: four requests a session sends under a named profile of a GitHub
// App credential, through the proxy with the profile's placeholder in their own Authorization,
// answered exactly as the build before the policy store answered them. With -record it writes
// those answers; with no flag it compares this build's against them.
//
// Its controls run before the comparison, so a run the committed file fails still drives them: a
// changed row of the profile must make the comparison find the difference it made and no other,
// and the refusal of a file that holds no recording must fire on a placeholder and stay quiet on a
// real answer set.
func TestNamedProfileBeforeAndAfter(t *testing.T) {
	t.Parallel()
	recording := *recordNamedProfile
	commit := ""
	if recording != "" {
		commit = namedProfileHeadCommit(t)
	}

	r := newPolicyRig(t, policyRigOptions{})
	s := r.enrol(t, policyOwner)
	_, password, _, slots := r.under(t, s, profileP)
	got := namedProfileAnswers(t, r, password, slots, profileP)

	// The same requests under the same profile from a file that declares no kinds: a rig of its own
	// whose profiles each carry their own proxy block, which the converter writes into each moved
	// profile's row.
	inline := newPolicyRig(t, policyRigOptions{inline: true})
	inlineSession := inline.enrol(t, policyOwner)
	_, inlinePassword, _, inlineSlots := inline.under(t, inlineSession, profileP)
	gotInline := namedProfileAnswers(t, inline, inlinePassword, inlineSlots, profileP)

	if recording != "" {
		writeNamedProfileRecord(t, recording, namedProfileRecord{
			Generator: namedProfileGenerator, Commit: commit, Answers: got, InlineAnswers: gotInline,
		})
		return
	}

	t.Run("a file that holds no recording is refused and an answer set is not", func(t *testing.T) {
		placeholder := namedProfileRecord{Generator: namedProfileGenerator, Commit: notRecorded}
		for _, path := range namedProfilePaths {
			unrecorded := namedProfileAnswer{Request: namedProfileRequest(path), Body: notRecorded}
			placeholder.Answers = append(placeholder.Answers, unrecorded)
			placeholder.InlineAnswers = append(placeholder.InlineAnswers, unrecorded)
		}
		if why := namedProfileUnrecorded(placeholder); why == "" {
			t.Fatalf("the placeholder %+v reads as a recording, so a committed placeholder would compare as a clean pass", placeholder)
		}
		if why := namedProfileUnrecorded(namedProfileRecord{Commit: "0123456789abcdef", Answers: got}); why == "" {
			t.Fatal("a recording of the declared kind's answers alone reads as whole; a file with no inline answers would compare as a clean pass on them")
		}
		if why := namedProfileUnrecorded(namedProfileRecord{Commit: "0123456789abcdef", Answers: got, InlineAnswers: gotInline}); why != "" {
			t.Fatalf("this run's own answers read as no recording: %s", why)
		}
	})

	t.Run("a changed row of the profile makes the comparison find it", func(t *testing.T) {
		r.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})
		after := namedProfileAnswers(t, r, password, slots, profileP)
		// The forbid covers acme/widgets, so exactly the two requests on that repository must
		// change, each from an answer GitHub gave to one Cipher wrote before any forward. Naming
		// them, and reading the stand's own observation of each, is what tells "the right two
		// changed" from "two changed".
		covered := map[string]bool{
			namedProfileRequest(namedProfileComments): true,
			namedProfileRequest(namedProfilePulls):    true,
		}
		was := make(map[string]namedProfileAnswer, len(got))
		for _, answer := range got {
			was[answer.Request] = answer
		}
		for _, answer := range after {
			before := was[answer.Request]
			changed := before.Status != answer.Status || before.Body != answer.Body || before.Seen != answer.Seen
			switch {
			case covered[answer.Request] && !changed:
				t.Fatalf("%s is answered %d (reached GitHub: %t) with the forbid on %s, as it was without it; the forbid covers it",
					answer.Request, answer.Status, answer.Seen, widgets)
			case covered[answer.Request] && (!before.Seen || answer.Seen):
				t.Fatalf("%s reached GitHub %t before the forbid and %t under it; want a request GitHub answered to become one Cipher refused before any forward",
					answer.Request, before.Seen, answer.Seen)
			case !covered[answer.Request] && changed:
				t.Fatalf("%s changed under a forbid that does not cover it: was %d %q (reached GitHub: %t), is %d %q (reached GitHub: %t)",
					answer.Request, before.Status, before.Body, before.Seen, answer.Status, answer.Body, answer.Seen)
			}
		}
	})

	recorded := readNamedProfileRecord(t)
	t.Run("under the declared kind", func(t *testing.T) {
		if differences := namedProfileDifferences(recorded.Answers, got); len(differences) > 0 {
			t.Fatalf("the requests under %s are answered differently than at %s, the commit %s was recorded at:\n%s",
				profileP, recorded.Commit, namedProfileFile, strings.Join(differences, "\n"))
		}
	})
	t.Run("under the inline block", func(t *testing.T) {
		if differences := namedProfileDifferences(recorded.InlineAnswers, gotInline); len(differences) > 0 {
			t.Fatalf("the requests under %s's own proxy block are answered differently than at %s, the commit %s was recorded at:\n%s",
				profileP, recorded.Commit, namedProfileFile, strings.Join(differences, "\n"))
		}
	})
}
