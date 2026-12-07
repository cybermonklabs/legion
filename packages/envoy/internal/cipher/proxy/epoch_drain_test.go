// packages/envoy/internal/cipher/proxy/epoch_drain_test.go
// The airlock's writes of a grant of a Legion epoch, which a raise drains (R2): the profile rig's
// broker, a real requests.Machine on a schema of its own, whose session enrolled under the
// launcher login of a daemon's ServiceAccount, so a request it makes at an epoch stores the epoch
// and the grant's connection carries it (requests.AirlockConnection's Account and Epoch); the
// proxy on a fake clock that the rows move, so a write's 10 s cut and its 3 s renewal run on fake
// time; and behind the bound host a service of these rows' own (epochStand), which counts each
// request that reaches it, reads each body as it comes and answers each path its own way.
package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fence of these rows: the daemon's ServiceAccount, the launcher login every session of the
// rows enrols under, and its account; the project whose fence the rows raise; and the one profile
// the session asks for.
const (
	epochSubject = "system:serviceaccount:legion-system:legion-daemon"
	epochAccount = "legion-system/legion-daemon"
	epochProject = "INFRA"
	epochProfile = "GITHUB_WRITE"
)

// epochAt is epochProject at epoch value.
func epochAt(value int64) *epochfence.Epoch {
	return &epochfence.Epoch{Project: epochProject, Value: value}
}

// epochFile is these rows' profiles file: one profile of profileSource's App, one value token of
// ada's installation, behind profileKind on the bound host with no allow of its own, so every
// method and path of the host is carried.
var epochFile = policytest.KindsFileOf(profileKindsJSON,
	`{"name": "`+epochProfile+`", "source": "`+profileSource+`", "github": {"accounts": ["ada"], "permissions": `+readOnly+`, "value": "token"}}`)

// epochWorld is the world of these rows: the App behind profileKind by its proxy tag, ada's
// session, and the GitHub stand-in the minter reaches.
func epochWorld() profileWorld {
	return profileWorld{
		stored: []memory.Secret{policytest.Proxied(policytest.TypeSecret(profileSource, profileOperator, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), profileKind)},
		person: profileOperator,
		github: proxyrulestest.GitHubOptions{Installations: profileInstallations, DistinctTokens: true},
	}
}

// epochRig is the profile rig of these rows: its proxy on a fake clock with a watch of an hour,
// so no carried call reads its grant again while a row runs, its session under the daemon's
// launcher login with the daemon's fence for epochProject raised to 4, and epochStand behind the
// bound host.
type epochRig struct {
	*profileRig
	fake  *clocktest.Fake
	stand *epochStand
	// pausedFor is how far past the fake's moment the time each deadline check of a write reads
	// stands (Options.BeforeEpochWrite): a row sets it to have the check find the process paused
	// past its deadline, with the cut's timer on the fake left where it was.
	pausedFor atomic.Int64
}

func newEpochRig(t *testing.T) *epochRig {
	t.Helper()
	er := &epochRig{fake: fakeClock()}
	er.profileRig = newProfileRig(t, epochFile, epochWorld(), Options{Clock: er.fake, Watch: time.Hour,
		BeforeEpochWrite: func() time.Time { return er.fake.Now().Add(time.Duration(er.pausedFor.Load())) }})
	if _, err := er.st.Pool.Exec(t.Context(), `update launcher_credentials set service = 'legion-daemon', subject = $1
		where id = (select launcher_credential_id from enrollments where id = $2)`, epochSubject, er.enrollmentID); err != nil {
		t.Fatalf("put the rig's session under the daemon's launcher login: %v", err)
	}
	er.raise(t, 4)
	er.stand = &epochStand{statusLine: make(chan struct{}, 1), chunks: make(chan string, 64)}
	serveBoundHost(t, er.rig, er.stand.serve)
	return er
}

// raise raises the daemon's fence for epochProject to epoch, revoking through the rig's broker as
// the raise route does.
func (er *epochRig) raise(t *testing.T, epoch int64) {
	t.Helper()
	if _, err := epochfence.Raise(context.Background(), er.st.Pool, epochAccount, *epochAt(epoch), er.grants.machine.Load()); err != nil {
		t.Fatalf("the raise of %s to %d: %v", epochProject, epoch, err)
	}
}

// granted is a grant of epochProfile asked at epoch (nil for none), its id, the proxy password its
// release names and the placeholder of its token.
type granted struct {
	id, password, placeholder string
}

func (er *epochRig) grantOf(t *testing.T, epoch *epochfence.Epoch) granted {
	t.Helper()
	id, released := er.grantAt(t, epochProfile, "", epoch)
	return granted{id: id, password: released.ProxyPassword, placeholder: placeholderOf(t, released, epochProfile, requests.SlotValue)}
}

// standURL is the URL of one of epochStand's paths on the bound host.
func standURL(answer string) string {
	return "https://" + boundHost + "/repos/ada/proofs/" + answer
}

// epochWriteRow is one row of legion_epoch_writes.
type epochWriteRow struct {
	grant, account string
	epoch          epochfence.Epoch
	cutBy          time.Time
	answered       bool
}

// epochWrites is every row of legion_epoch_writes, by cut_by.
func (er *epochRig) epochWrites(t *testing.T) []epochWriteRow {
	t.Helper()
	rows, err := er.st.Pool.Query(context.Background(), `select grant_id::text, account, project, epoch, cut_by, answered from legion_epoch_writes order by cut_by, id`)
	if err != nil {
		t.Fatalf("read the epoch writes: %v", err)
	}
	defer rows.Close()
	var out []epochWriteRow
	for rows.Next() {
		var row epochWriteRow
		if err := rows.Scan(&row.grant, &row.account, &row.epoch.Project, &row.epoch.Value, &row.cutBy, &row.answered); err != nil {
			t.Fatalf("read the epoch writes: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the epoch writes: %v", err)
	}
	return out
}

// requireOneWrite fails t unless the table holds one write, of grant at epoch 4 of epochAccount,
// answered or not as answered, and answers it.
func (er *epochRig) requireOneWrite(t *testing.T, grant string, answered bool) epochWriteRow {
	t.Helper()
	rows := er.epochWrites(t)
	if len(rows) != 1 || rows[0].grant != grant || rows[0].account != epochAccount || rows[0].epoch != *epochAt(4) || rows[0].answered != answered {
		t.Fatalf("the epoch writes are %+v; want one, of grant %s at %s/4 of %s, answered %t", rows, grant, epochProject, epochAccount, answered)
	}
	return rows[0]
}

// awaitRenewalStopped waits until the write registered at start has no renewal armed, its first
// one due at start + 3 s: the airlock wrote its request whole (httptrace's WroteRequest), or its
// service answered, and only its cut, at start + 10 s, is left armed.
func (er *epochRig) awaitRenewalStopped(t *testing.T, start time.Time) {
	t.Helper()
	renewal, cut := start.Add(3*time.Second), start.Add(epochfence.CutAfter)
	testwait.Until(t, "the write's renewal to stop and its cut to stay armed at "+cut.String(), func() ([]time.Time, bool) {
		armed := er.fake.Armed()
		return armed, slices.ContainsFunc(armed, cut.Equal) && !slices.ContainsFunc(armed, renewal.Equal)
	})
}

// send makes one request through the proxy on client, as callInBackground does, with body read as
// it comes and nil for none.
func (er *epochRig) send(client *http.Client, method, target string, body io.Reader, headers ...string) <-chan called {
	ctx := testwait.Context(er.t)
	done := make(chan called, 1)
	go func() {
		request, err := http.NewRequestWithContext(ctx, method, target, body)
		if err != nil {
			done <- called{err: err}
			return
		}
		for i := 0; i+1 < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		answer, err := client.Do(request)
		if err != nil {
			done <- called{err: err}
			return
		}
		defer answer.Body.Close()
		read, err := io.ReadAll(answer.Body)
		done <- called{answer: answer, body: string(read), err: err}
	}()
	return done
}

// feed writes part into the body of a request still being written, once the command's client has
// taken it.
func feed(t *testing.T, body *io.PipeWriter, part string) {
	t.Helper()
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(body, part)
		written <- err
	}()
	if err := testwait.Receive(t, "the command's client to take "+strings.TrimSpace(part), written); err != nil {
		t.Fatalf("write %q into the request's body: %v", part, err)
	}
}

// requireCut fails t unless got is the 504 EPOCH_WRITE_CUT of a write its airlock cut, answered
// Cipher-Proxy-Forwarded: unknown, and its call line names it unknown.
func (er *epochRig) requireCut(t *testing.T, got called) {
	t.Helper()
	if got.err != nil || got.answer.StatusCode != http.StatusGatewayTimeout || got.answer.Header.Get(codeHeader) != codeEpochWriteCut || got.answer.Header.Get(forwardedHeader) != "unknown" {
		var status int
		var header http.Header
		if got.answer != nil {
			status, header = got.answer.StatusCode, got.answer.Header
		}
		t.Fatalf("the write was answered %d %v %q (%v); want 504 %s with %s: unknown", status, header, got.body, got.err, codeEpochWriteCut, forwardedHeader)
	}
	lines := er.logs.calls()
	if len(lines) == 0 || lines[len(lines)-1].fields["status"] != int64(http.StatusGatewayTimeout) || lines[len(lines)-1].fields["forwarded"] != "unknown" {
		t.Errorf("the cut write's call line is %+v; want status 504 and forwarded unknown", lines)
	}
}

// epochStand is the service behind the bound host in these rows: it records each request that
// reaches it, and the body as each read of it comes, and answers by the last segment of the path:
// answer at once once the body has ended; never answer; close the call (a transport error); write
// its status line once a row sends on statusLine and then each chunk a row sends, until the row
// closes chunks (streamed); or answer once the body has ended, with its length (upload).
type epochStand struct {
	mu   sync.Mutex
	seen []*standCall

	statusLine chan struct{}
	chunks     chan string
}

// standCall is one request that reached the stand.
type standCall struct {
	method string
	body   bytes.Buffer
	// ended is whether its body reached its end, and failed the error a read of it ended with
	// instead.
	ended  bool
	failed error
}

func (s *epochStand) serve(w http.ResponseWriter, r *http.Request) {
	call := &standCall{method: r.Method}
	s.mu.Lock()
	s.seen = append(s.seen, call)
	s.mu.Unlock()
	buffer := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buffer)
		s.mu.Lock()
		call.body.Write(buffer[:n])
		switch {
		case errors.Is(err, io.EOF):
			call.ended = true
		case err != nil:
			call.failed = err
		}
		s.mu.Unlock()
		if err != nil {
			break
		}
	}
	s.mu.Lock()
	ended, length := call.ended, call.body.Len()
	s.mu.Unlock()
	if !ended {
		return
	}
	switch path.Base(r.URL.Path) {
	case "never":
		<-r.Context().Done()
	case "close":
		panic(http.ErrAbortHandler)
	case "streamed":
		select {
		case <-s.statusLine:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		for {
			select {
			case chunk, open := <-s.chunks:
				if !open {
					return
				}
				_, _ = io.WriteString(w, chunk)
				_ = http.NewResponseController(w).Flush()
			case <-r.Context().Done():
				return
			}
		}
	default:
		fmt.Fprintf(w, "the service answered %s with %d bytes", r.Method, length)
	}
}

// calls is what the stand has been sent: each request's method, the body it read and whether
// that body ended.
func (s *epochStand) calls() []standCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]standCall, len(s.seen))
	for i, call := range s.seen {
		out[i] = standCall{method: call.method, ended: call.ended, failed: call.failed}
		out[i].body.Write(call.body.Bytes())
	}
	return out
}

// awaitBody waits until the latest request to reach the stand has read want of its body, and
// whether that body ended.
func (s *epochStand) awaitBody(t *testing.T, want string, ended bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the service to read %q of the request's body, ended %t", want, ended), func() (string, bool) {
		calls := s.calls()
		if len(calls) == 0 {
			return "no request", false
		}
		last := &calls[len(calls)-1]
		return last.body.String(), last.body.String() == want && last.ended == ended
	})
}

// TestAnOlderEpochWriteIsRefusedBeforeAByteGoesUpstream: a POST of a grant at epoch 4, whose
// grant the proxy read while the fence held 4, and a raise to 5 that commits after those reads and
// before the write registers: the registration reads the raised fence, so the write is refused 409
// STALE_EPOCH, Cipher-Proxy-Forwarded: false, the service is sent nothing and no write is
// registered.
func TestAnOlderEpochWriteIsRefusedBeforeAByteGoesUpstream(t *testing.T) {
	er := newEpochRig(t)
	grant := er.grantOf(t, epochAt(4))
	raise := func() { er.raise(t, 5) }
	er.grants.beforeRegistration.Store(&raise)
	answer, body := er.do(er.client(grant.password), http.MethodPost, standURL("answer"), `{"title": "a write of epoch 4"}`, "Authorization", "Bearer "+grant.placeholder)
	if answer.StatusCode != http.StatusConflict || answer.Header.Get(codeHeader) != codeStaleEpoch || answer.Header.Get(forwardedHeader) != "false" {
		t.Fatalf("the write of epoch 4 after the raise to 5 = %d %v %q; want 409 %s with %s: false", answer.StatusCode, answer.Header, body, codeStaleEpoch, forwardedHeader)
	}
	if !strings.Contains(body, "below the fence of project "+epochProject) {
		t.Errorf("the refusal reads %q; want it to name the fence it is below", body)
	}
	if calls := er.stand.calls(); len(calls) != 0 {
		t.Errorf("the service was sent %d requests; want none", len(calls))
	}
	if rows := er.epochWrites(t); len(rows) != 0 {
		t.Errorf("the refused write left the epoch writes %+v; want none", rows)
	}
	if refusals := er.logs.refusals(); len(refusals) != 1 || refusals[0].fields["code"] != codeStaleEpoch {
		t.Errorf("the refusal logged %+v; want one line, %s", refusals, codeStaleEpoch)
	}
}

// TestARegisteredWriteIsCutAtTenSeconds: each call of a grant at an epoch whose method is not
// GET, HEAD or OPTIONS registers before it goes upstream, and is held to a cut 10 s after the
// registration, on the proxy's clock.
//
//   - The service answers at once: the row is answered and the body arrives, for POST, PATCH, PUT
//     and DELETE.
//   - The service never answers: at 10 s the call is 504 EPOCH_WRITE_CUT with
//     Cipher-Proxy-Forwarded: unknown, and its row stays unanswered.
//   - The process is paused past its deadline before the write (Options.BeforeEpochWrite moves the
//     time the check reads alone): the service is sent nothing, and the row stays.
//   - The transport fails (the service closes the call): the row stays.
//   - The service answers its status line at 2 s and streams its body for 15 s: the cut ends at the
//     status line, so the call ends whole, and its row is answered.
//   - A POST carried under another live grant of the same enrollment registers with that grant's
//     epoch.
//
// The named control: remove the deadline check just before the transport write, and the paused
// row fails, since the service is sent the write.
func TestARegisteredWriteIsCutAtTenSeconds(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete} {
		t.Run("a "+method+" the service answers at once is answered and its body arrives", func(t *testing.T) {
			er := newEpochRig(t)
			grant := er.grantOf(t, epochAt(4))
			sent := `{"title": "a write"}`
			answer, body := er.do(er.client(grant.password), method, standURL("answer"), sent, "Authorization", "Bearer "+grant.placeholder)
			if want := fmt.Sprintf("the service answered %s with %d bytes", method, len(sent)); answer.StatusCode != http.StatusOK || body != want || answer.Header.Get(forwardedHeader) != "true" {
				t.Fatalf("%s through the proxy = %d %q (%s %q); want 200 %q, the service's", method, answer.StatusCode, body, forwardedHeader, answer.Header.Get(forwardedHeader), want)
			}
			er.requireOneWrite(t, grant.id, true)
		})
	}

	t.Run("a write the service never answers is cut at 10 s and its row stays", func(t *testing.T) {
		er := newEpochRig(t)
		grant := er.grantOf(t, epochAt(4))
		start := er.fake.Now()
		done := er.send(er.client(grant.password), http.MethodPost, standURL("never"), strings.NewReader("held"), "Authorization", "Bearer "+grant.placeholder)
		er.stand.awaitBody(t, "held", true)
		er.awaitRenewalStopped(t, start)
		er.fake.Advance(epochfence.CutAfter)
		er.requireCut(t, testwait.Receive(t, "the held write's answer once its cut passed", done))
		er.requireOneWrite(t, grant.id, false)
	})

	t.Run("a process paused past its deadline before the write sends nothing and its row stays", func(t *testing.T) {
		er := newEpochRig(t)
		grant := er.grantOf(t, epochAt(4))
		er.pausedFor.Store(int64(epochfence.CutAfter + time.Second))
		er.requireCut(t, testwait.Receive(t, "the paused write's answer", er.send(er.client(grant.password), http.MethodPost, standURL("answer"), nil, "Authorization", "Bearer "+grant.placeholder)))
		if calls := er.stand.calls(); len(calls) != 0 {
			t.Errorf("the service was sent %d requests by a process paused past its deadline; want none", len(calls))
		}
		er.requireOneWrite(t, grant.id, false)
	})

	t.Run("a transport error leaves the row", func(t *testing.T) {
		er := newEpochRig(t)
		grant := er.grantOf(t, epochAt(4))
		answer, body := er.do(er.client(grant.password), http.MethodPost, standURL("close"), "closed", "Authorization", "Bearer "+grant.placeholder)
		if answer.StatusCode != http.StatusBadGateway || answer.Header.Get(codeHeader) != codeUpstream {
			t.Fatalf("a write whose service closed the call = %d %q; want 502 %s", answer.StatusCode, body, codeUpstream)
		}
		er.requireOneWrite(t, grant.id, false)
	})

	t.Run("an answer whose status line comes at 2 s and whose body streams for 15 s ends whole", func(t *testing.T) {
		er := newEpochRig(t)
		grant := er.grantOf(t, epochAt(4))
		start := er.fake.Now()
		done := er.send(er.client(grant.password), http.MethodPost, standURL("streamed"), strings.NewReader("streamed"), "Authorization", "Bearer "+grant.placeholder)
		er.stand.awaitBody(t, "streamed", true)
		er.awaitRenewalStopped(t, start)
		er.fake.Advance(2 * time.Second)
		er.stand.statusLine <- struct{}{}
		testwait.Until(t, "the write's row to be answered at its status line", func() ([]epochWriteRow, bool) {
			rows := er.epochWrites(t)
			return rows, len(rows) == 1 && rows[0].answered
		})
		var want strings.Builder
		for i := range 15 {
			er.fake.Advance(time.Second)
			chunk := fmt.Sprintf("second %d of the answer\n", i+3)
			want.WriteString(chunk)
			er.stand.chunks <- chunk
		}
		close(er.stand.chunks)
		got := testwait.Receive(t, "the streamed answer to end", done)
		if got.err != nil || got.answer.StatusCode != http.StatusOK || got.body != want.String() {
			t.Fatalf("the streamed answer = %v %q (%v); want 200 and its whole body %q", got.answer, got.body, got.err, want.String())
		}
		er.requireOneWrite(t, grant.id, true)
	})

	t.Run("a POST carried under another live grant of the enrollment registers with that grant's epoch", func(t *testing.T) {
		er := newEpochRig(t)
		own, sibling := er.grantOf(t, nil), er.grantOf(t, epochAt(4))
		if own.id == sibling.id {
			t.Fatalf("the grants of no epoch and of epoch 4 are one grant, %s", own.id)
		}
		answer, body := er.do(er.client(own.password), http.MethodPost, standURL("answer"), "sibling", "Authorization", "Bearer "+sibling.placeholder)
		if answer.StatusCode != http.StatusOK {
			t.Fatalf("a POST carrying the sibling grant's placeholder = %d %q; want 200", answer.StatusCode, body)
		}
		er.requireOneWrite(t, sibling.id, true)
	})
}

// TestAReadOfAnEpochGrantRegistersNothing: a GET, a HEAD and an OPTIONS of a grant at an epoch go
// upstream with no registration, and so does a POST of a grant of no epoch.
func TestAReadOfAnEpochGrantRegistersNothing(t *testing.T) {
	er := newEpochRig(t)
	grant := er.grantOf(t, epochAt(4))
	client := er.client(grant.password)
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if answer, body := er.do(client, method, standURL("answer"), "", "Authorization", "Bearer "+grant.placeholder); answer.StatusCode != http.StatusOK {
			t.Errorf("%s of the grant at epoch 4 = %d %q; want 200", method, answer.StatusCode, body)
		}
	}
	plain := er.grantOf(t, nil)
	if answer, body := er.do(er.client(plain.password), http.MethodPost, standURL("answer"), "no epoch", "Authorization", "Bearer "+plain.placeholder); answer.StatusCode != http.StatusOK {
		t.Errorf("POST of the grant of no epoch = %d %q; want 200", answer.StatusCode, body)
	}
	if calls := er.stand.calls(); len(calls) != 4 {
		t.Errorf("the service was sent %d requests; want the four", len(calls))
	}
	if rows := er.epochWrites(t); len(rows) != 0 {
		t.Errorf("the reads and the write of no epoch registered %+v; want nothing", rows)
	}
}

// TestALongWriteIsCutOnlyAfterARaise: while the airlock still writes a request, every 3 s on its
// clock it renews the write's cut, and only a renewal that commits moves the call's deadline.
//
//   - A POST whose body streams for 30 s with no raise ends whole, and its row's cut_by moves at
//     every 3 s.
//   - After a raise no renewal commits, and the call is cut 10 s after its last renewal that did,
//     504 EPOCH_WRITE_CUT.
//   - A process paused past its local deadline sends no byte of the body after it.
//
// The named control: renew the cut time without reading the fence row, and the after-raise row
// fails, since each renewal commits and the call is never cut.
func TestALongWriteIsCutOnlyAfterARaise(t *testing.T) {
	// upload starts a POST of a body that streams, sends its first part, and answers the body's
	// writer and the call, once the service has read that part.
	upload := func(t *testing.T, er *epochRig, grant granted) (*io.PipeWriter, <-chan called) {
		t.Helper()
		body, writer := io.Pipe()
		t.Cleanup(func() { _ = writer.Close() })
		done := er.send(er.client(grant.password), http.MethodPost, standURL("upload"), body, "Authorization", "Bearer "+grant.placeholder)
		feed(t, writer, "part 0\n")
		er.stand.awaitBody(t, "part 0\n", false)
		return writer, done
	}
	// renewal moves the fake past the renewal due at due, once it is armed, and waits for the
	// renewal after it to be armed, which the renewal arms once it has answered.
	renewal := func(t *testing.T, er *epochRig, due time.Time) {
		t.Helper()
		er.fake.AwaitArmedAt(t, "the write's renewal", due)
		er.fake.Advance(due.Sub(er.fake.Now()))
		er.fake.AwaitArmedAt(t, "the write's next renewal, armed once this one answered", due.Add(3*time.Second))
	}

	t.Run("a write that streams for 30 s with no raise ends whole and its cut moves every 3 s", func(t *testing.T) {
		er := newEpochRig(t)
		grant := er.grantOf(t, epochAt(4))
		start := er.fake.Now()
		writer, done := upload(t, er, grant)
		cutBy := er.requireOneWrite(t, grant.id, false).cutBy
		sent := "part 0\n"
		for i := 1; i <= 10; i++ {
			renewal(t, er, start.Add(time.Duration(i)*3*time.Second))
			moved := er.requireOneWrite(t, grant.id, false).cutBy
			if !moved.After(cutBy) {
				t.Fatalf("the renewal at %d s left the row's cut_by at %s; want it moved past %s", 3*i, moved, cutBy)
			}
			cutBy = moved
			part := fmt.Sprintf("part %d\n", i)
			feed(t, writer, part)
			sent += part
			er.stand.awaitBody(t, sent, false)
		}
		_ = writer.Close()
		got := testwait.Receive(t, "the 30 s write's answer", done)
		if want := fmt.Sprintf("the service answered POST with %d bytes", len(sent)); got.err != nil || got.answer.StatusCode != http.StatusOK || got.body != want {
			t.Fatalf("the 30 s write = %v %q (%v); want 200 %q, its whole body read", got.answer, got.body, got.err, want)
		}
		er.requireOneWrite(t, grant.id, true)
	})

	t.Run("after a raise no renewal commits and the write is cut 10 s after its last renewal", func(t *testing.T) {
		er := newEpochRig(t)
		grant := er.grantOf(t, epochAt(4))
		start := er.fake.Now()
		_, done := upload(t, er, grant)
		before := er.requireOneWrite(t, grant.id, false).cutBy
		lastRenewal := start.Add(3 * time.Second)
		renewal(t, er, lastRenewal)
		renewed := er.requireOneWrite(t, grant.id, false).cutBy
		if !renewed.After(before) {
			t.Fatalf("the renewal at 3 s before any raise left the row's cut_by at %s; want it moved", renewed)
		}
		er.raise(t, 5)
		for _, due := range []time.Time{start.Add(6 * time.Second), start.Add(9 * time.Second), start.Add(12 * time.Second)} {
			renewal(t, er, due)
			if cutBy := er.requireOneWrite(t, grant.id, false).cutBy; !cutBy.Equal(renewed) {
				t.Fatalf("the renewal at %s after the raise moved the row's cut_by to %s; want it left at %s", due.Sub(start), cutBy, renewed)
			}
		}
		cut := lastRenewal.Add(epochfence.CutAfter)
		if armed := er.fake.Armed(); !slices.ContainsFunc(armed, cut.Equal) {
			t.Fatalf("the fake holds %v armed; want the write's cut at %s, 10 s after its last renewal", armed, cut)
		}
		select {
		case got := <-done:
			t.Fatalf("the write was answered %v %q (%v) before its cut at %s", got.answer, got.body, got.err, cut)
		default:
		}
		er.fake.Advance(cut.Sub(er.fake.Now()))
		er.requireCut(t, testwait.Receive(t, "the write's answer once its cut passed", done))
		er.requireOneWrite(t, grant.id, false)
	})

	t.Run("a process paused past its local deadline sends no byte after it", func(t *testing.T) {
		er := newEpochRig(t)
		grant := er.grantOf(t, epochAt(4))
		writer, done := upload(t, er, grant)
		er.pausedFor.Store(int64(epochfence.CutAfter + time.Second))
		feed(t, writer, "part 1, after the deadline\n")
		er.requireCut(t, testwait.Receive(t, "the paused write's answer", done))
		calls := er.stand.calls()
		if len(calls) != 1 || calls[0].body.String() != "part 0\n" || calls[0].ended {
			t.Fatalf("the service read %d requests: %+v; want one, whose body holds the part sent before the deadline alone and did not end", len(calls), calls)
		}
		er.requireOneWrite(t, grant.id, false)
	})
}
