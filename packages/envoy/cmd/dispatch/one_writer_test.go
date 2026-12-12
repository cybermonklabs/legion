//go:build unix

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	intakehandover "github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two repositories of the one-writer test (R11): oneWriterCovered, which the processor's read
// grant names and its reconcile covers, and oneWriterUncovered, of an account the configured App
// has no installation on, so that no grant names it and Dispatch keeps it at every point.
// oneWriterHeadPR is the covered repository's pull request the processor's GitHub lists open, at
// the head oneWriterSHA(oneWriterHeadPR): the head the delayed fallback holds Dispatch's write of.
const (
	oneWriterOwner     = "acme"
	oneWriterName      = "widgets"
	oneWriterCovered   = oneWriterOwner + "/" + oneWriterName
	oneWriterUncovered = "nobody/gadgets"
	oneWriterHeadPR    = 7
)

// The processor's Cipher: its account, the service and the person the rig maps it to, the rig's
// GitHub App secret, and the two profile entries its grants are asked of (R13): the read entry of
// the covered account's installation tokens and the App entry of the App's JSON Web Token, whose
// App (the rig stand's, App 123456) the hook list names. The account is the one the rig's exchange
// lists for that person with no session of its own (ciphertest.ExchangeRolesAccount), so the
// processor's Dispatch credential trades under oneWriterSession, the session it names
// (github.DispatchSession), once the rig's daemon has registered the processor's pod, oneWriterPod,
// for it.
const (
	oneWriterAccount   = ciphertest.ExchangeRolesAccount
	oneWriterService   = "envoy-intake-processor"
	oneWriterSession   = "envoy-intake-processor"
	oneWriterPod       = "one-writer-processor-pod"
	oneWriterPerson    = ciphertest.ExchangePerson
	oneWriterRigApp    = "RIG_APP"
	oneWriterReadEntry = "INTAKE_READ"
	oneWriterAppEntry  = "INTAKE_APP"
	oneWriterAppID     = "123456"
	oneWriterHookID    = "500000077"
)

// oneWriterProfiles is the rig's profiles file: GitHub's host behind the airlock, GET and HEAD
// alone, the read entry of acme's installation tokens and the App entry of the App's token.
const oneWriterProfiles = `{
  "kinds": [{"name":"github","hosts":["api.github.com"],"ways":["mint"],
    "allow":[{"method":"GET","pathPrefix":"/"},{"method":"HEAD","pathPrefix":"/"}]}],
  "profiles": [
    {"name":"` + oneWriterReadEntry + `","source":"` + oneWriterRigApp + `","github":{"accounts":["` + oneWriterOwner + `"],
      "permissions":{"checks":"read","statuses":"read","pull_requests":"read","metadata":"read"},"value":"token"}},
    {"name":"` + oneWriterAppEntry + `","source":"` + oneWriterRigApp + `","github":{"accounts":["` + oneWriterOwner + `"],
      "permissions":{"metadata":"read"},"value":"app"}}
  ]
}`

// The marks a write of envoy_ci_state carries in its Envoy-Writer header, and the header a write
// of a replica outside intake mode carries none of.
var (
	oneWriterProcessorMark = bus.IntakeProcessorMark.String()
	oneWriterFallbackMark  = bus.DispatchFallbackMark.String()
)

// oneWriterReaderLine begins the processor's ERROR line of a run of changes no intake processor or
// Dispatch fallback marked (intakehandover.Reader).
const oneWriterReaderLine = "intake handover reader: a change no intake processor or Dispatch fallback marked"

// oneWriterSHA is the head commit of the pull request numbered n: each head the test pushes is a
// pull request and a commit of its own, so each is a key of envoy_ci_state of its own, and the
// stand-in GitHubs answer its one check run under id n.
func oneWriterSHA(n int) string { return fmt.Sprintf("%040x", n) }

// One writer at each point of the hand-over (R11, ip-v-one-writer). The test runs envoy-dispatch
// and envoy-intake-processor built from the head (cmdtest.BuildCommand) on one NATS server whose
// stores it makes from the declaration (stores.Declared, intaketest.MakeStores), beside a test
// database, Cipher's test rig with its airlock and GitHub stand, which serve the processor's grants
// and its reads of the covered repository, and a stand-in GitHub of Dispatch's App. It reads every
// write of envoy_ci_state from the bucket's stream, each with its key, the repository the key names
// by cistore's key form (checked first against a key cistore itself writes) and its Envoy-Writer
// header, at the 8 points of the hand-over: a replica under the default setting alone; a second
// replica under DISPATCH_CI_LOOPS=intake beside it; the old replica stopped; the marker written;
// handover.taken written; the processor's first reconcile of the covered repository and its first
// covering answer; a restart of the processor; and a replica outside intake mode started while the
// record is present. At each point it pushes a head of each repository, as a pull request's new
// commit lands in Dispatch's pull_request_heads, and reads which program writes it.
//
// Its rules, by R11: the old replica writes with no mark, until it stops and only before the
// marker, and the marker comes after it stopped; the replica under intake writes each head of a
// repository its view does not cover with the fallback mark, and no head it takes up once it has
// received a covering answer; the processor writes with its mark, never before the record, and
// answers a repository covered only after its first reconcile of it under its grant has finished,
// after its start and after its restart; the redelivery sweep runs in the old replica until the
// marker, never in the replica under intake, and in the processor only once it holds the record.
// Its row delayed covering answer holds the processor's covering answers in transit after its first
// reconcile finished: the replica under intake still writes the covered repository's new head
// while they are held (the overlap R11 allows), and none once it has received one. Its row delayed
// fallback holds the replica under intake's fallback publish of the processor's head, which it took
// up before coverage began, until after the first covering answer: it is counted as no conflict,
// and the head's record after both writes is the fold's result in source order, the processor's
// completed run, not the earlier read's run in progress. At the last point the replica under
// intake stops beside a replica of the default setting, whose unmarked writes the processor's
// reader counts in envoy_intake_handover_conflicts_total under envoy_ci_state and logs at ERROR.
//
// It runs by name in a Job of the builds namespace and in CI's envoy-go leg 3, never with the whole
// package in a shared pod: it needs DISPATCH_TEST_DATABASE_URL and BROKER_TEST_DATABASE_URL.
func TestOneWriterWritesEnvoyCIStateAtEachPointOfTheHandOver(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL names no test Postgres for Cipher's rig, which serves the processor's grants: the one-writer test needs it beside DISPATCH_TEST_DATABASE_URL")
	}
	dispatchSlots.reserve(t, 2)
	w := newOneWriterRig(t)

	w.at("the key form")
	w.checkTheKeyForm(t)

	w.at("1. a replica under the default setting alone")
	// The old replica first: it makes ENVOY_NOTIFICATIONS, whose subjects the processor reads as it
	// connects. The processor waits for the marker from its start, beside the old replica.
	old := w.replica(t, "", w.natsURL)
	old.waitHealthy(t)
	processor := w.startProcessor(t)
	w.pushAndAwait(t, "", oneWriterCovered, 101, oneWriterUncovered, 201)
	old.WaitForOutput(t, ranLine(cireconcile.Lease), ranLine(webhookRedeliveryLease))
	processor.awaitReadGrant(t)

	w.at("2. a second replica under DISPATCH_CI_LOOPS=intake beside it")
	w.intakeStarted = time.Now()
	intake := w.replica(t, ciLoopsIntake, w.wire.URL())
	intake.waitHealthy(t)
	intake.WaitForOutput(t, "holding the three CI loops' locks")
	w.pushAndAwait(t, oneWriterFallbackMark, oneWriterCovered, 102, oneWriterUncovered, 202)
	// The delayed fallback: the replica under intake takes the processor's head up before coverage
	// began, and its publish is held until after the first covering answer.
	heldFallback := w.wire.arm("delayed fallback", func(fromClient bool, msg *natsgo.Msg) bool {
		return fromClient && msg.Subject == "$KV."+bus.CIStateBucket+"."+cistore.Key(oneWriterOwner, oneWriterName, strconv.Itoa(oneWriterHeadPR), oneWriterSHA(oneWriterHeadPR)) &&
			msg.Header.Get(bus.WriterHeader) == oneWriterFallbackMark
	})
	// The delayed covering answer: each answer to the replica under intake that names the covered
	// repository covered is held in transit, while the frames after it go on. It is armed before
	// the processor can cover anything, so its first covering answer is among those held.
	heldAnswer := w.wire.arm("delayed covering answer", func(fromClient bool, msg *natsgo.Msg) bool {
		if fromClient || !strings.HasPrefix(msg.Subject, bus.IntakeCoverageReplyPrefix(ciLoopsMachineID)+".") {
			return false
		}
		var answer coverageAnswer
		return json.Unmarshal(msg.Data, &answer) == nil && slices.Contains(answer.Covered, oneWriterCovered)
	})
	w.push(t, oneWriterCovered, oneWriterHeadPR)
	testwait.Receive(t, "the replica under intake's fallback publish of the processor's head, taken up before coverage began", heldFallback)

	w.at("3. the old replica stopped")
	stopReplica(t, old, syscall.SIGTERM)
	w.oldExited = time.Now()
	w.pushAndAwait(t, oneWriterFallbackMark, oneWriterCovered, 103, oneWriterUncovered, 203)

	w.at("4. the marker written")
	w.markerAt = w.awaitEntry(t, bus.WebhookRedeliveryBucket, intakehandover.MarkerKey)
	if !w.markerAt.After(w.oldExited) {
		t.Errorf("the marker was written at %s, before the old replica, which runs the loops, exited at %s", w.markerAt, w.oldExited)
	}
	w.pushAndAwait(t, oneWriterFallbackMark, "", 0, oneWriterUncovered, 204)

	w.at("5. handover.taken written")
	w.recordAt = w.awaitEntry(t, bus.IntakeStateBucket, intakehandover.RecordKey)
	w.pushAndAwait(t, oneWriterFallbackMark, "", 0, oneWriterUncovered, 205)
	testwait.Until(t, "the processor's App-hook sweep to run once it holds the record", func() (string, bool) {
		return processor.Output.String(), len(processor.lines(t, sweep.PassLine)) > 0
	})

	w.at("6. the processor's first reconcile of the covered repository and its first covering answer")
	w.writes.await(t, "the processor's write of its head", func(write ciWrite) bool {
		return write.head == oneWriterHead(oneWriterCovered, oneWriterHeadPR) && write.Writer == oneWriterProcessorMark
	})
	testwait.Receive(t, "the processor's first covering answer, held in transit to the replica under intake", heldAnswer)
	w.wire.release("delayed fallback")
	// While the covering answer is held the replica under intake takes the covered repository as
	// not covered: both write its head, the overlap R11 allows from the end of the processor's
	// first reconcile until Dispatch receives a covering answer.
	w.pushAndAwait(t, oneWriterFallbackMark, oneWriterCovered, 106, oneWriterUncovered, 206)
	passesBefore := len(ciReconcilePasses(intake.Output.String()))
	w.wire.release("delayed covering answer")
	waitForCIReconcilePasses(t, intake, "a pass of the replica under intake that left the covered repository to the processor", func(passes []map[string]string) bool {
		for _, pass := range passes[min(passesBefore, len(passes)):] {
			if covered, _ := strconv.Atoi(pass["heads_covered"]); covered > 0 {
				return true
			}
		}
		return false
	})
	afterReceipt := oneWriterHead(oneWriterCovered, 107)
	w.pushAndAwait(t, oneWriterFallbackMark, "", 0, oneWriterUncovered, 207)
	w.push(t, oneWriterCovered, 107)
	w.pushAndAwait(t, oneWriterFallbackMark, "", 0, oneWriterUncovered, 208)
	testwait.Span(t, 3*time.Second, "a write of the covered repository's head the replica under intake leaves to the processor never comes, so no state of the test marks it: three of the replica's 1-second passes")
	for _, write := range w.writes.all() {
		if write.head == afterReceipt {
			t.Errorf("%s wrote %s, a head of the covered repository pushed after the replica under intake received a covering answer: %+v", writerName(write.Writer), write.Key, write)
		}
	}
	w.requireTheFoldsResult(t)
	if n := processor.conflicts(t); n != 0 {
		t.Errorf("the processor counted %d runs of unmarked changes of envoy_ci_state while only marked writers ran, the delayed fallback among them", n)
	}

	w.at("7. a restart of the processor")
	// The restarted processor covers nothing until its first reconcile under a live read grant
	// finishes, and its reconcile passes every reconcile.Interval with no wake when that grant is
	// served: a first pass that ran before the grant leaves the repository to Dispatch for up to 5
	// minutes, the overlap R11 allows after a restart. So the test does not wait for the restarted
	// processor's coverage; requireEachCoveringAnswerFollowsAReconcile holds each covering answer
	// it does send to the rule.
	processor.Terminate(t)
	processor.WaitExit(t, "SIGTERM")
	processor = w.startProcessor(t)
	w.pushAndAwait(t, oneWriterFallbackMark, "", 0, oneWriterUncovered, 209)
	if n := processor.conflicts(t); n != 0 {
		t.Fatalf("the restarted processor counted %d runs of unmarked changes of envoy_ci_state while only marked writers ran", n)
	}

	w.at("8. a replica outside intake mode started while the record is present")
	w.defaultStarted = time.Now()
	rollback := w.replica(t, "", w.natsURL)
	rollback.waitHealthy(t)
	rollback.WaitForOutput(t, skippedLine(cireconcile.Lease))
	stopReplica(t, intake, syscall.SIGTERM)
	w.intakeExited = time.Now()
	rollback.WaitForOutput(t, ranLine(cireconcile.Lease))
	w.pushAndAwait(t, "", oneWriterCovered, 110, oneWriterUncovered, 210)
	testwait.Until(t, "the processor to count the unmarked writes under envoy_ci_state and log them at ERROR", func() (string, bool) {
		n := processor.conflicts(t)
		logged := slices.ContainsFunc(processor.lines(t, oneWriterReaderLine), func(line map[string]any) bool {
			return line["level"] == "ERROR" && line["bucket"] == bus.CIStateBucket
		})
		return fmt.Sprintf("counted %d, logged at ERROR %t\n%s", n, logged, processor.Output.String()), n >= 1 && logged
	})

	w.requireEachWriteHasItsProvenance(t)
	w.requireEachCoveringAnswerFollowsAReconcile(t)
	w.requireTheSweepRanInOneProgram(t, intake)
}

// oneWriterRig is the one-writer test's running system and what it reads of it.
type oneWriterRig struct {
	database       *store.Store
	natsURL        string
	js             natsgo.JetStreamContext
	wire           *wireHold
	github         *httptest.Server
	cipher         *ciphertest.Rig
	dispatchBinary string
	processorBin   string
	processorEnv   map[string]string
	pem            string
	writes         *ciWrites
	answers        *coverageReplies
	progress       *progressEntries

	// The moments of the hand-over's points: on the test's clock where the test did something,
	// and on the NATS server's where it read a key's write.
	intakeStarted, oldExited, markerAt, recordAt, defaultStarted, intakeExited time.Time
	processorStarts                                                            []time.Time
	processors                                                                 []*oneWriterProcessor
}

func newOneWriterRig(t *testing.T) *oneWriterRig {
	t.Helper()
	w := &oneWriterRig{database: storetest.Open(t)}
	_, w.natsURL = testnats.Start(t)
	conn := testnats.Connect(t, w.natsURL)
	t.Cleanup(conn.Close)
	var err error
	if w.js, err = conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	// The stores of the declaration, the CI fold's bucket and the CI lane's stream, as the hub's
	// provisioning makes them; ENVOY_NOTIFICATIONS is Dispatch's, which its first replica makes.
	intaketest.MakeStores(t, conn)
	makeCIStateBucket(t, w.natsURL)
	testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{
		Name: bus.CIEventsStream, Subjects: []string{bus.CISubjects + ".>"}, Retention: natsgo.LimitsPolicy,
		Storage: natsgo.FileStorage, Replicas: 1, Discard: natsgo.DiscardNew, MaxBytes: 16 << 20,
		Duplicates: contracts.DeliveryDuplicateWindow,
	})
	w.writes = recordCIWrites(t, w.js)
	w.answers = recordCoverageReplies(t, conn)
	w.progress = recordProgress(t, w.js)
	w.wire = startWireHold(t, w.natsURL)
	w.github = startOneWriterGitHub(t)
	_, w.pem = githubapptest.Key(t)
	w.dispatchBinary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch"})
	w.processorBin = cmdtest.BuildCommand(t, cmdtest.Command{Name: oneWriterService, Dir: "../intake-processor"})
	w.cipher, w.processorEnv = startOneWriterCipher(t, w.natsURL)
	return w
}

// at names the point the test is at, which each write read from now on is read at.
func (w *oneWriterRig) at(point string) {
	w.writes.mu.Lock()
	w.writes.point = point
	w.writes.mu.Unlock()
}

// checkTheKeyForm writes one record through cistore itself and reads its key back from the
// bucket's stream: the key form the test reads each write's repository by (oneWriterHeadOf) must
// name the record's repository, pull request and head, a repository name with a dot among them, so
// a change of cistore's form fails the test here rather than misreading a write.
func (w *oneWriterRig) checkTheKeyForm(t *testing.T) {
	t.Helper()
	form := makeCIStateBucket(t, w.natsURL)
	observation := contracts.CIObservation{
		Owner: "Form", Repo: ".github", Number: "1", SHA: oneWriterSHA(1), CheckName: "form", CheckRunID: 1,
		Status: "in_progress", ObservedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if _, err := form.Record(t.Context(), observation); err != nil {
		t.Fatalf("write a record through cistore: %v", err)
	}
	written := w.writes.await(t, "cistore's own write of a record", func(write ciWrite) bool { return write.Point == "the key form" })
	want := oneWriterHead("Form/.github", 1)
	if written.head != want {
		t.Fatalf("cistore wrote the record of %s at the key %q, which the test reads as %+v: the key form changed (cistore.Key)", want.repository, written.Key, written.head)
	}
	w.writes.formKey = written.Key
}

// replica starts an envoy-dispatch process of the head on the rig's database and NATS at natsURL,
// with the stand-in GitHub's App, each loop's interval a second, and loops as its
// DISPATCH_CI_LOOPS, unset where empty.
func (w *oneWriterRig) replica(t *testing.T, loops, natsURL string) *dispatchProcess {
	t.Helper()
	settings := map[string]string{
		"DISPATCH_APP_CLIENT_ID":                   "Iv1.onewriter",
		"DISPATCH_APP_PEM_B64":                     w.pem,
		"DISPATCH_GITHUB_API_BASE":                 w.github.URL,
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":      "1s",
		"DISPATCH_TEST_CI_RECONCILE_AT_START":      "1",
		"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		"DISPATCH_TEST_REDELIVERY_INTERVAL":        "1s",
	}
	if loops != "" {
		settings[ciLoopsSetting] = loops
	}
	if loops == ciLoopsIntake {
		settings["ENVOY_MACHINE_ID"] = ciLoopsMachineID
	}
	return startDispatchProcessWith(t, w.database.Pool.Config().ConnString(), dispatchOptions{
		Binary: w.dispatchBinary, NATSURL: natsURL, SigningKey: ciLoopsSigningKey, Env: settings,
	})
}

// push lands pull request number of repository in Dispatch's pull_request_heads at its own head
// commit (oneWriterSHA), as a pull_request event writes it, its event long past the grace a pass
// leaves a head's webhooks, so the next pass of whichever program runs the loop takes it up.
func (w *oneWriterRig) push(t *testing.T, repository string, number int) {
	t.Helper()
	eventAt := time.Now().Add(-time.Hour)
	read := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), w.database.Pool, nil, delivery.PullRequestHead{
		Repo: repository, Number: number, HeadSHA: oneWriterSHA(number), HeadRef: "topic-" + strconv.Itoa(number), BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + repository + "/pull/" + strconv.Itoa(number), EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("land %s#%d in pull_request_heads: %v", repository, number, err)
	}
}

// pushAndAwait pushes the head of covered numbered c and of uncovered numbered u, each where its
// repository is named, and waits for a write of each carrying writer, the mark of the program that
// runs the loop for it at this point ("" for a replica outside intake mode).
func (w *oneWriterRig) pushAndAwait(t *testing.T, writer, covered string, c int, uncovered string, u int) {
	t.Helper()
	var heads []ciHead
	if covered != "" {
		w.push(t, covered, c)
		heads = append(heads, oneWriterHead(covered, c))
	}
	if uncovered != "" {
		w.push(t, uncovered, u)
		heads = append(heads, oneWriterHead(uncovered, u))
	}
	for _, head := range heads {
		w.writes.await(t, fmt.Sprintf("%s's write of %s#%s", writerName(writer), head.repository, head.number), func(write ciWrite) bool {
			return write.head == head && write.Writer == writer
		})
	}
}

// awaitEntry waits for key of bucket and answers when the server stored its first write, as the
// bucket's stream holds it.
func (w *oneWriterRig) awaitEntry(t *testing.T, bucket, key string) time.Time {
	t.Helper()
	kv, err := w.js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	return testwait.Until(t, fmt.Sprintf("the key %s of %s", key, bucket), func() (time.Time, bool) {
		history, err := kv.History(key)
		if err != nil || len(history) == 0 {
			return time.Time{}, false
		}
		return history[0].Created(), true
	})
}

// requireTheFoldsResult reads the processor's head after both its write and the delayed fallback
// publish: the record is the fold's result in source order, the processor's completed run, never
// the run in progress the replica under intake read before coverage began.
func (w *oneWriterRig) requireTheFoldsResult(t *testing.T) {
	t.Helper()
	kv, err := w.js.KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	key := cistore.Key(oneWriterOwner, oneWriterName, strconv.Itoa(oneWriterHeadPR), oneWriterSHA(oneWriterHeadPR))
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read the processor's head %s: %v", key, err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("decode the processor's head %s: %v", key, err)
	}
	build := state.Checks["build"]
	if uint64(build.CheckRunID) != oneWriterHeadPR || build.Status != "completed" || build.Conclusion != "success" {
		t.Errorf("the head %s after the processor's write and the delayed fallback holds the build run %+v, want the fold's result in source order: run %d completed, success", key, build, oneWriterHeadPR)
	}
}

// requireEachWriteHasItsProvenance holds every write of envoy_ci_state the test read to R11's rule
// of its provenance: the processor's mark at or after the record; Dispatch's fallback mark while
// the replica under intake ran; and no mark only from a replica outside intake mode, before the
// marker and after the replica of the default setting started beside the record.
func (w *oneWriterRig) requireEachWriteHasItsProvenance(t *testing.T) {
	t.Helper()
	counted := map[string]map[string]int{}
	for _, write := range w.writes.all() {
		if write.Key == w.writes.formKey {
			continue
		}
		label := write.head.repository
		if label == "" {
			label = "a key of no head"
		}
		if counted[write.Point] == nil {
			counted[write.Point] = map[string]int{}
		}
		counted[write.Point][writerName(write.Writer)+" of "+label]++
		switch write.Writer {
		case oneWriterProcessorMark:
			if write.At.Before(w.recordAt) {
				t.Errorf("the processor wrote %s at %s, before it wrote the record at %s (%s)", write.Key, write.At, w.recordAt, write.Point)
			}
		case oneWriterFallbackMark:
			if write.At.Before(w.intakeStarted) || write.At.After(w.intakeExited) {
				t.Errorf("a fallback write of %s at %s, outside the replica under intake's run from %s to %s (%s)", write.Key, write.At, w.intakeStarted, w.intakeExited, write.Point)
			}
		case "":
			if !write.At.Before(w.markerAt) && write.At.Before(w.defaultStarted) {
				t.Errorf("an unmarked write of %s at %s, after the marker at %s and before a replica outside intake mode started at %s (%s)", write.Key, write.At, w.markerAt, w.defaultStarted, write.Point)
			}
		default:
			t.Errorf("a write of %s carries %s %q, which no writer of R11 writes (%s)", write.Key, bus.WriterHeader, write.Writer, write.Point)
		}
	}
	for _, point := range slices.Sorted(maps.Keys(counted)) {
		t.Logf("%s: %v", point, counted[point])
	}
}

// requireEachCoveringAnswerFollowsAReconcile holds each answer that names the covered repository
// covered to the processor's coverage rule (R11): it comes after a reconcile of the repository
// that the process answering it finished, the first process after its start, and the restarted one
// after its restart.
func (w *oneWriterRig) requireEachCoveringAnswerFollowsAReconcile(t *testing.T) {
	t.Helper()
	finished := w.progress.finishes()
	covering := 0
	for _, answer := range w.answers.all() {
		if !slices.Contains(answer.Covered, oneWriterCovered) {
			continue
		}
		covering++
		var started time.Time
		for _, start := range w.processorStarts {
			if !start.After(answer.at) {
				started = start
			}
		}
		if !slices.ContainsFunc(finished, func(at time.Time) bool { return !at.Before(started) && !at.After(answer.at) }) {
			t.Errorf("an answer at %s named %s covered before the processor that started at %s finished a reconcile of it (finishes %v)", answer.at, oneWriterCovered, started, finished)
		}
	}
	if covering == 0 {
		t.Error("no answer named the covered repository covered")
	}
}

// requireTheSweepRanInOneProgram holds the redelivery sweep to R11: the replica under intake ran no
// pass of it at any point, and each processor ran its App-hook sweep only once the record was
// written, so beside the old replica's sweep, which ran until the marker, no two ran at one point.
func (w *oneWriterRig) requireTheSweepRanInOneProgram(t *testing.T, intake *dispatchProcess) {
	t.Helper()
	output := intake.Output.String()
	for _, line := range []string{ranLine(webhookRedeliveryLease), `msg="dispatch: redelivering the GitHub App webhook's failed deliveries"`} {
		if strings.Contains(output, line) {
			t.Errorf("the replica under intake ran the redelivery sweep (%s)", line)
		}
	}
	for _, processor := range w.processors {
		for _, line := range processor.lines(t, sweep.PassLine) {
			text, _ := line["time"].(string)
			at, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				t.Errorf("a line of the processor's App-hook sweep names no time: %v", line)
				continue
			}
			if at.Before(w.recordAt) {
				t.Errorf("the processor ran its App-hook sweep at %s, before it wrote the record at %s: %v", at, w.recordAt, line)
			}
		}
	}
}

// ciHead is the head a key of envoy_ci_state names: its repository, its pull request and its
// commit, the zero ciHead for a key of no head.
type ciHead struct{ repository, number, sha string }

// oneWriterHead is pull request number of repository at its head commit (oneWriterSHA).
func oneWriterHead(repository string, number int) ciHead {
	return ciHead{repository: repository, number: strconv.Itoa(number), sha: oneWriterSHA(number)}
}

// oneWriterHeadOf reads the head a key of envoy_ci_state names, by cistore's key form (cistore.Key):
// a record's key is <owner>.<name>.pr<number>.<sha>, each part with each '.' written '=', and a
// request's is a record's key after verify. or read.; any other key names no head.
func oneWriterHeadOf(key string) ciHead {
	parts := strings.Split(key, ".")
	if len(parts) == 5 && (parts[0] == "verify" || parts[0] == "read") {
		parts = parts[1:]
	}
	if len(parts) != 4 || !strings.HasPrefix(parts[2], "pr") {
		return ciHead{}
	}
	unclean := func(part string) string { return strings.ReplaceAll(part, "=", ".") }
	return ciHead{repository: unclean(parts[0]) + "/" + unclean(parts[1]), number: unclean(strings.TrimPrefix(parts[2], "pr")), sha: unclean(parts[3])}
}

// writerName names the writer a mark is the mark of, for a failure.
func writerName(mark string) string {
	switch mark {
	case oneWriterProcessorMark:
		return "the processor"
	case oneWriterFallbackMark:
		return "the replica under intake"
	case "":
		return "a replica outside intake mode"
	default:
		return "the writer " + strconv.Quote(mark)
	}
}

// ciWrite is one write of envoy_ci_state as the bucket's stream stored it: its key, the head the
// key names, its KV operation, its Envoy-Writer header, its stream sequence and time, and the
// point the test was at when it read it.
type ciWrite struct {
	Key, Operation, Writer string
	head                   ciHead
	Sequence               uint64
	At                     time.Time
	Point                  string
}

// ciWrites is every write of envoy_ci_state from the bucket's first, read with an ordered,
// headers-only consumer of its stream: each write the stream stores, in its order, whatever later
// write replaces it.
type ciWrites struct {
	mu      sync.Mutex
	writes  []ciWrite
	point   string
	formKey string
}

func recordCIWrites(t *testing.T, js natsgo.JetStreamContext) *ciWrites {
	t.Helper()
	w := &ciWrites{point: "before the first point"}
	prefix := "$KV." + bus.CIStateBucket + "."
	sub, err := js.Subscribe(prefix+">", func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			return
		}
		operation := msg.Header.Get("KV-Operation")
		if operation == "" {
			operation = "PUT"
		}
		key := strings.TrimPrefix(msg.Subject, prefix)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.writes = append(w.writes, ciWrite{
			Key: key, head: oneWriterHeadOf(key), Operation: operation, Writer: msg.Header.Get(bus.WriterHeader),
			Sequence: meta.Sequence.Stream, At: meta.Timestamp, Point: w.point,
		})
	}, natsgo.BindStream("KV_"+bus.CIStateBucket), natsgo.OrderedConsumer(), natsgo.HeadersOnly(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the writes of %s: %v", bus.CIStateBucket, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return w
}

// all is every write read so far.
func (w *ciWrites) all() []ciWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.writes)
}

// await waits for a write that holds, and answers the first.
func (w *ciWrites) await(t *testing.T, what string, holds func(ciWrite) bool) ciWrite {
	t.Helper()
	var found ciWrite
	testwait.Until(t, what, func() (string, bool) {
		writes := w.all()
		for _, write := range writes {
			if holds(write) {
				found = write
				return "", true
			}
		}
		var read strings.Builder
		for _, write := range writes {
			fmt.Fprintf(&read, "\n%s: %s %s by %s", write.Point, write.Operation, write.Key, writerName(write.Writer))
		}
		return "the writes read:" + read.String(), false
	})
	return found
}

// coverageReply is one answer to a coverage ask as the test heard it on the replies' family: when,
// and what it names covered.
type coverageReply struct {
	at      time.Time
	Covered []string
}

// coverageReplies is every answer to a coverage ask, heard on the test's own subscription of the
// replies' family (envoy.intake.coverage.reply.>), which no grant of a deployment holds.
type coverageReplies struct {
	mu      sync.Mutex
	replies []coverageReply
}

func recordCoverageReplies(t *testing.T, conn *natsgo.Conn) *coverageReplies {
	t.Helper()
	r := &coverageReplies{}
	sub, err := conn.Subscribe(bus.IntakeCoverageReplySubjects+".>", func(msg *natsgo.Msg) {
		var answer coverageAnswer
		if json.Unmarshal(msg.Data, &answer) != nil {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.replies = append(r.replies, coverageReply{at: time.Now(), Covered: answer.Covered})
	})
	if err != nil {
		t.Fatalf("hear the coverage answers: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *coverageReplies) all() []coverageReply {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.replies)
}

// progressEntries is each finish of the processor's reconcile of the covered repository, the
// finished_at of each write of its progress key in envoy_intake_state (reconcile.ProgressKey).
type progressEntries struct {
	mu       sync.Mutex
	finished []time.Time
}

func recordProgress(t *testing.T, js natsgo.JetStreamContext) *progressEntries {
	t.Helper()
	p := &progressEntries{}
	subject := "$KV." + bus.IntakeStateBucket + "." + reconcile.ProgressKey(oneWriterOwner, oneWriterName)
	sub, err := js.Subscribe(subject, func(msg *natsgo.Msg) {
		var progress struct {
			Finished time.Time `json:"finished_at"`
		}
		if json.Unmarshal(msg.Data, &progress) != nil || progress.Finished.IsZero() {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.finished = append(p.finished, progress.Finished)
	}, natsgo.BindStream("KV_"+bus.IntakeStateBucket), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the processor's reconcile progress: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return p
}

func (p *progressEntries) finishes() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.finished)
}

// oneWriterProcessor is one envoy-intake-processor the test runs, with its metrics port.
type oneWriterProcessor struct {
	*cmdtest.Process
	metrics string
}

// startProcessor starts the built processor with the rig's settings, on metrics and admin ports of
// its own, and waits until it answers ready.
func (w *oneWriterRig) startProcessor(t *testing.T) *oneWriterProcessor {
	t.Helper()
	settings := maps.Clone(w.processorEnv)
	metrics := oneWriterAddress(t)
	settings["ENVOY_INTAKE_METRICS_LISTEN"] = metrics
	settings["ENVOY_INTAKE_ADMIN_LISTEN"] = oneWriterAddress(t)
	command := exec.Command(w.processorBin)
	for name, value := range settings {
		command.Env = append(command.Env, name+"="+value)
	}
	slices.Sort(command.Env)
	w.processorStarts = append(w.processorStarts, time.Now())
	p := &oneWriterProcessor{Process: cmdtest.Start(t, oneWriterService, command), metrics: "http://" + metrics}
	w.processors = append(w.processors, p)
	testwait.Until(t, "the processor to answer ready", func() (string, bool) {
		select {
		case <-p.Exited:
			t.Fatalf("the processor exited before it was ready:\n%s", p.Output.String())
		default:
		}
		status, _ := p.get(t, "/readyz")
		return p.Output.String(), status == http.StatusOK
	})
	return p
}

// get is the processor's answer to GET path on its metrics port, 0 where none came.
func (p *oneWriterProcessor) get(t *testing.T, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.metrics+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, ""
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		return 0, ""
	}
	return answer.StatusCode, string(body)
}

// conflicts is the processor's count of runs of unmarked changes of envoy_ci_state
// (envoy_intake_handover_conflicts_total{bucket="envoy_ci_state"}), read on its metrics port.
func (p *oneWriterProcessor) conflicts(t *testing.T) int {
	t.Helper()
	_, body := p.get(t, "/metrics")
	for line := range strings.Lines(body) {
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(line), intakehandover.ConflictsMetric+`{bucket="`+bus.CIStateBucket+`"} %d`, &n); err == nil {
			return n
		}
	}
	return 0
}

// lines is each JSON line the processor wrote whose msg begins with msg.
func (p *oneWriterProcessor) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(p.Output.String()) {
		var decoded map[string]any
		if json.Unmarshal([]byte(line), &decoded) != nil {
			continue
		}
		if text, _ := decoded["msg"].(string); strings.HasPrefix(text, msg) {
			found = append(found, decoded)
		}
	}
	return found
}

// awaitReadGrant waits until Cipher served the processor the read grant of the covered
// repository, so its first reconcile under the grant runs as soon as it holds the record.
func (p *oneWriterProcessor) awaitReadGrant(t *testing.T) {
	t.Helper()
	testwait.Until(t, "Cipher to serve the processor its read grant", func() (string, bool) {
		served := slices.ContainsFunc(p.lines(t, "intake grant"), func(line map[string]any) bool {
			return line["kind"] == "answer" && line["profile"] == oneWriterReadEntry && line["code"] == "granted"
		})
		return p.Output.String(), served
	})
}

// oneWriterAddress is a loopback address no program listens on as it returns.
func oneWriterAddress(t *testing.T) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

// startOneWriterCipher starts Cipher's rig with its airlock and its GitHub stand, which serves
// the covered repository's listing and its head (oneWriterFixtures), the processor's account
// mapped to a person whose agent-tier secret the App is, and a Dispatch of the covered-repositories
// route alone, and answers the rig and the processor's settings (processor.Settings) less its two
// ports. The processor's two tokens each live an hour, one for each of the rig's audiences: the
// pod audience, which AGENT_SECRETS_POD_TOKEN_FILE's token enrolls the processor at, and the
// exchange audience, which AGENT_SECRETS_MACHINE_TOKEN_FILE's token is traded at for its Dispatch
// credential (dispatch://INFRA-8421/comment/bed2f756-3306-4b29-84ff-e6cecba2d371).
func startOneWriterCipher(t *testing.T, natsURL string) (*ciphertest.Rig, map[string]string) {
	t.Helper()
	directory := oneWriterFixtures(t)
	rig := ciphertest.NewRig(t, ciphertest.WithProfiles(oneWriterProfiles), ciphertest.WithAirlockProxy(directory),
		ciphertest.WithPersonPod(oneWriterAccount, oneWriterService, oneWriterPerson))
	rig.Secrets.Put(policytest.Proxied(policytest.TypeSecret(oneWriterRigApp, rig.Operator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
	if err := rig.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("read the rig's App secret: %v", err)
	}
	podToken := rig.MintAccountPodToken(t, oneWriterAccount, oneWriterPod, time.Hour)
	podTokenFile, exchangeTokenFile := filepath.Join(t.TempDir(), "pod-token"), filepath.Join(t.TempDir(), "exchange-token")
	for file, token := range map[string]string{podTokenFile: podToken, exchangeTokenFile: rig.MintSubjectToken(t, oneWriterAccount, oneWriterPod)} {
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The rig's exchange lists the processor's account with no session of its own, so its pod
	// trades only under a session a registrar registered for it: the rig's daemon registers the
	// processor's pod for oneWriterSession, which its Dispatch credential names.
	status, body := rig.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + rig.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
		map[string]string{"pod_token": podToken, "session": oneWriterSession})
	if status != http.StatusOK {
		t.Fatalf("the rig's daemon registers the processor's pod for %s = %d %s; want 200", oneWriterSession, status, body)
	}
	hookList, err := json.Marshal(struct {
		Hooks hooks.List `json:"hooks"`
	}{hooks.List{{Kind: hooks.App, Owner: "rig-app", ID: oneWriterHookID, AppID: oneWriterAppID, Profile: oneWriterAppEntry, Installations: map[string]int64{oneWriterOwner: 1}}}})
	if err != nil {
		t.Fatal(err)
	}
	hookFile := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(hookFile, hookList, 0o600); err != nil {
		t.Fatal(err)
	}
	return rig, map[string]string{
		hooks.ListSetting:                  hookFile,
		"NATS_URLS":                        natsURL,
		"ENVOY_VERDICT_APP_ID":             "7100001",
		cipherclient.BrokerURLVar:          rig.URL,
		cipherclient.IdentityVar:           cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar:   exchangeTokenFile,
		cipherclient.MachineAudienceVar:    "envoy-intake-processor-example",
		"ENVOY_INTAKE_GITHUB_READ_PROFILE": oneWriterReadEntry,
		"DISPATCH_URL":                     startOneWriterDispatch(t, rig).URL,
		"AGENT_SECRETS_POD_TOKEN_FILE":     podTokenFile,
	}
}

// startOneWriterDispatch is the Dispatch the processor reads its covered list from: the
// covered-repositories route (reconcile.CoveredRoute) naming both repositories, as Dispatch tracks
// them, to a caller presenting a live broker token of oneWriterSession, the one the processor's
// exchange token is traded for (oneWriterTradedSession). Any other caller is answered 401.
func startOneWriterDispatch(t *testing.T, rig *ciphertest.Rig) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != reconcile.CoveredRoute {
			http.NotFound(w, r)
			return
		}
		if session, err := oneWriterTradedSession(r, rig); err != nil || session != oneWriterSession {
			http.Error(w, fmt.Sprintf("no live broker token of the session %s: session %q (%v)", oneWriterSession, session, err), http.StatusUnauthorized)
			return
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		items := []map[string]string{}
		if offset == 0 {
			items = []map[string]string{{"repo": oneWriterCovered}, {"repo": oneWriterUncovered}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": 2, "limit": 100, "offset": offset})
	}))
	t.Cleanup(server.Close)
	return server
}

// oneWriterTradedSession is the session of the broker token r presents, `Authorization: DPoP
// <token>` as cipherclient.NewTokenTransport presents one, as the rig's introspection reads it
// back, asked as the listener asks it; an error where r presents none or the token is not live.
// It runs on the server's goroutine, so it fails no test itself.
func oneWriterTradedSession(r *http.Request, rig *ciphertest.Rig) (string, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "DPoP ")
	if !ok || token == "" {
		return "", errors.New("the request presents no DPoP broker token")
	}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, rig.URL+"/v1/oauth/introspect", strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+rig.ListenerToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var read struct {
		Active  bool   `json:"active"`
		Session string `json:"session"`
	}
	if err := json.NewDecoder(response.Body).Decode(&read); err != nil || response.StatusCode != http.StatusOK || !read.Active {
		return "", fmt.Errorf("the broker's introspection = %d, active %t (%v)", response.StatusCode, read.Active, err)
	}
	return read.Session, nil
}

// oneWriterFixtures writes the GitHub stand's routes (proxyrulestest.ReadGitHubFixtures): the
// covered repository's one open pull request at the processor's head, which has one completed,
// successful build run, no suite and no status; and the App hook's deliveries, none failed.
func oneWriterFixtures(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	sha := oneWriterSHA(oneWriterHeadPR)
	repo := "/repos/" + oneWriterCovered
	files := map[string]any{
		"pulls-open.json":   []map[string]any{{"number": oneWriterHeadPR, "state": "open", "head": map[string]string{"sha": sha}, "updated_at": "2026-12-07T11:00:00Z"}},
		"pulls-closed.json": []any{},
		"pull.json":         map[string]any{"number": oneWriterHeadPR, "state": "open", "head": map[string]string{"sha": sha}},
		"check-runs.json": map[string]any{"total_count": 1, "check_runs": []map[string]any{{
			"id": oneWriterHeadPR, "name": "build", "head_sha": sha, "status": "completed", "conclusion": "success",
			"started_at": "2026-12-07T11:00:00Z", "completed_at": "2026-12-07T11:05:00Z", "app": map[string]any{"id": 777},
		}}},
		"check-suites.json": map[string]any{"total_count": 0, "check_suites": []any{}},
		"statuses.json":     []any{},
		"deliveries.json":   []any{},
	}
	for name, body := range files {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name), encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	routes, err := json.Marshal([]map[string]string{
		{"method": "GET", "path": repo + "/pulls", "query": "state=closed", "file": "pulls-closed.json"},
		{"method": "GET", "path": repo + "/pulls", "query": "state=open", "file": "pulls-open.json"},
		{"method": "GET", "path": repo + "/pulls/" + strconv.Itoa(oneWriterHeadPR), "file": "pull.json"},
		{"method": "GET", "path": repo + "/commits/" + sha + "/check-runs", "file": "check-runs.json"},
		{"method": "GET", "path": repo + "/commits/" + sha + "/check-suites", "file": "check-suites.json"},
		{"method": "GET", "path": repo + "/commits/" + sha + "/statuses", "file": "statuses.json"},
		{"method": "GET", "path": "/app/hook/deliveries", "file": "deliveries.json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "routes.json"), routes, 0o600); err != nil {
		t.Fatal(err)
	}
	return directory
}

// startOneWriterGitHub is the GitHub Dispatch's App calls: the installation lookup and the token
// mint every installation token needs, the redelivery sweep's listing, empty, and each head's one
// build run, still in progress, under the id of its pull request (oneWriterSHA), and no suite. A
// head whose runs are all in progress settles nothing, so the processor's summary loop writes
// nothing of a head Dispatch wrote.
func startOneWriterGitHub(t *testing.T) *httptest.Server {
	t.Helper()
	write := func(w http.ResponseWriter, status int, payload any) {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Errorf("encode the stand-in GitHub's answer: %v", err)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "onewriter", "permissions": map[string]string{"checks": "read", "pull_requests": "read", "contents": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusCreated, map[string]any{"token": "ghs_onewriter", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		id, err := strconv.ParseInt(sha, 16, 64)
		if err != nil {
			write(w, http.StatusNotFound, map[string]any{"message": "No commit found for SHA: " + sha})
			return
		}
		write(w, http.StatusOK, map[string]any{"total_count": 1, "check_runs": []map[string]any{{
			"id": id, "name": "build", "head_sha": sha, "status": "in_progress", "started_at": "2026-12-07T11:00:00Z", "app": map[string]any{"id": 777},
		}}})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-suites", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"total_count": 0, "check_suites": []any{}})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/hook/deliveries" {
			write(w, http.StatusOK, []any{})
			return
		}
		write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	})
	return githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

// wireHold relays one program's NATS connections to the test's server, and holds back each frame
// an armed rule names, a publish the program sent or a message the server sent it, while the frames
// after it go on, as a slow path delivers one frame late: release sends the rule's frames on, in
// the order it held them. It never makes a frame of its own.
type wireHold struct {
	url    string
	mu     sync.Mutex
	rules  map[string]func(fromClient bool, msg *natsgo.Msg) bool
	caught map[string]chan struct{}
	held   map[string][]heldFrame
	locks  map[net.Conn]*sync.Mutex
}

// heldFrame is one frame a rule holds and the connection it goes on.
type heldFrame struct {
	to    net.Conn
	frame []byte
}

func startWireHold(t *testing.T, target string) *wireHold {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	w := &wireHold{url: relayed.String(), rules: map[string]func(bool, *natsgo.Msg) bool{}, caught: map[string]chan struct{}{},
		held: map[string][]heldFrame{}, locks: map[net.Conn]*sync.Mutex{}}
	t.Cleanup(func() {
		_ = listener.Close()
		w.mu.Lock()
		defer w.mu.Unlock()
		for conn := range w.locks {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", server.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			w.mu.Lock()
			w.locks[client], w.locks[upstream] = &sync.Mutex{}, &sync.Mutex{}
			w.mu.Unlock()
			go w.relay(client, upstream, true)
			go w.relay(upstream, client, false)
		}
	}()
	return w
}

func (w *wireHold) URL() string { return w.url }

// arm holds each frame rule names from now until release(name), and answers a channel closed at
// the first frame it holds.
func (w *wireHold) arm(name string, rule func(fromClient bool, msg *natsgo.Msg) bool) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rules[name], w.caught[name] = rule, make(chan struct{})
	return w.caught[name]
}

// release holds no more frames under name and sends on each it held, in the order it held them.
func (w *wireHold) release(name string) {
	w.mu.Lock()
	delete(w.rules, name)
	frames := w.held[name]
	delete(w.held, name)
	w.mu.Unlock()
	for _, frame := range frames {
		_ = w.write(frame.to, frame.frame)
	}
}

// write sends frame on to whole, under to's lock, so a released frame never splits another.
func (w *wireHold) write(to net.Conn, frame []byte) error {
	w.mu.Lock()
	lock := w.locks[to]
	w.mu.Unlock()
	if lock == nil {
		return net.ErrClosed
	}
	lock.Lock()
	defer lock.Unlock()
	_, err := to.Write(frame)
	return err
}

// hold reports whether an armed rule holds msg, and holds frame under it.
func (w *wireHold) hold(fromClient bool, msg *natsgo.Msg, to net.Conn, frame []byte) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for name, rule := range w.rules {
		if !rule(fromClient, msg) {
			continue
		}
		if len(w.held[name]) == 0 {
			select {
			case <-w.caught[name]:
			default:
				close(w.caught[name])
			}
		}
		w.held[name] = append(w.held[name], heldFrame{to: to, frame: frame})
		return true
	}
	return false
}

// relay copies the protocol's frames from one end to the other, reading each publish (PUB, HPUB)
// and each message (MSG, HMSG) whole with its headers, so a rule reads its subject, headers and
// payload, as proctest's WireProxy reads them.
func (w *wireHold) relay(from, to net.Conn, fromClient bool) {
	defer func() {
		_ = from.Close()
		_ = to.Close()
		w.mu.Lock()
		delete(w.locks, from)
		delete(w.locks, to)
		w.mu.Unlock()
	}()
	reader := bufio.NewReader(from)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		frame := []byte(line)
		var msg *natsgo.Msg
		if fields := strings.Fields(line); len(fields) >= 3 && slices.Contains([]string{"PUB", "HPUB", "MSG", "HMSG"}, fields[0]) {
			n, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload := make([]byte, n+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			frame = append(frame, payload...)
			msg = &natsgo.Msg{Subject: fields[1], Data: payload[:n]}
			if fields[0] == "HPUB" || fields[0] == "HMSG" {
				h, err := strconv.Atoi(fields[len(fields)-2])
				if err != nil || h > n {
					return
				}
				header := bufio.NewReader(bytes.NewReader(payload[:h]))
				_, _ = header.ReadString('\n')
				values, err := textproto.NewReader(header).ReadMIMEHeader()
				if err != nil && !errors.Is(err, io.EOF) {
					return
				}
				msg.Header, msg.Data = natsgo.Header(values), payload[h:n]
			}
		}
		if msg != nil && w.hold(fromClient, msg, to, frame) {
			continue
		}
		if err := w.write(to, frame); err != nil {
			return
		}
	}
}
