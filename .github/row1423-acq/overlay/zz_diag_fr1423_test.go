//go:build unix

package natscallout

import (
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testnats"
)

type fr1423Event struct {
	When     string       `json:"when"`
	Kind     string       `json:"kind"`
	Replica  string       `json:"replica,omitempty"`
	Session  string       `json:"session,omitempty"`
	ServerID string       `json:"server_id,omitempty"`
	Nonce    string       `json:"nonce,omitempty"`
	Reply    string       `json:"reply,omitempty"`
	Detail   string       `json:"detail,omitempty"`
	Err      string       `json:"err,omitempty"`
	Elapsed  string       `json:"elapsed,omitempty"`
	Probe    *fr1423Probe `json:"probe,omitempty"`
}

// fr1423Probe is what a loop_start or connect_refused record reads of the hub and of both
// replicas' connections. Each read is taken outside the timed connect window.
type fr1423Probe struct {
	Connz         string `json:"connz"`
	ConnzErr      string `json:"connz_err,omitempty"`
	ClosingInMsgs uint64 `json:"closing_in_msgs"`
	StayingInMsgs uint64 `json:"staying_in_msgs"`
	ClosingCID    uint64 `json:"closing_cid"`
	ClosingCIDErr string `json:"closing_cid_err,omitempty"`
	StayingCID    uint64 `json:"staying_cid"`
	StayingCIDErr string `json:"staying_cid_err,omitempty"`
	// HubLog and HubGaveUps are set on a refused connect only: the hub's log since the mark taken
	// before that connect, and hubGaveUpsIn of that slice.
	HubLog     string `json:"hub_log,omitempty"`
	HubGaveUps *int   `json:"hub_gave_ups,omitempty"`
}

type fr1423Recorder struct {
	mu      sync.Mutex
	roles   map[*answerer]string
	events  []fr1423Event
	dropped int
}

var (
	fr1423ActiveMu sync.RWMutex
	fr1423Active   *fr1423Recorder
)

func newFR1423Recorder(t *testing.T) *fr1423Recorder {
	t.Helper()
	r := &fr1423Recorder{roles: make(map[*answerer]string), events: make([]fr1423Event, 0, 256)}
	fr1423ActiveMu.Lock()
	fr1423Active = r
	fr1423ActiveMu.Unlock()
	t.Cleanup(func() {
		fr1423ActiveMu.Lock()
		if fr1423Active == r {
			fr1423Active = nil
		}
		fr1423ActiveMu.Unlock()
		r.dump(t)
	})
	r.record(fr1423Event{
		Kind:   "env",
		Detail: runtime.GOOS + "/" + runtime.GOARCH + " cpus=" + string(rune('0'+min(runtime.NumCPU(), 9))),
	})
	return r
}

func (r *fr1423Recorder) tag(role string, s *Service) {
	if r == nil || s == nil || s.answer == nil {
		return
	}
	r.mu.Lock()
	r.roles[s.answer] = role
	r.mu.Unlock()
}

func (r *fr1423Recorder) roleOf(a *answerer) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if role, ok := r.roles[a]; ok {
		return role
	}
	return "unknown"
}

func (r *fr1423Recorder) record(e fr1423Event) {
	if r == nil {
		return
	}
	e.When = time.Now().UTC().Format(time.RFC3339Nano)
	r.mu.Lock()
	if len(r.events) < 4096 {
		r.events = append(r.events, e)
	} else {
		r.dropped++
	}
	r.mu.Unlock()
}

func fr1423NoteAnswer(a *answerer, kind, serverID, nonce, reply, detail, errStr string) {
	fr1423ActiveMu.RLock()
	r := fr1423Active
	fr1423ActiveMu.RUnlock()
	if r == nil {
		return
	}
	r.record(fr1423Event{
		Kind:     kind,
		Replica:  r.roleOf(a),
		ServerID: serverID,
		Nonce:    nonce,
		Reply:    reply,
		Detail:   detail,
		Err:      errStr,
	})
}

func (r *fr1423Recorder) dump(t *testing.T) {
	r.mu.Lock()
	ev := append([]fr1423Event(nil), r.events...)
	dropped := r.dropped
	r.mu.Unlock()
	t.Logf("diag-fr1423-summary failed=%v events=%d dropped=%d numcpu=%d gomaxprocs=%d",
		t.Failed(), len(ev), dropped, runtime.NumCPU(), runtime.GOMAXPROCS(0))
	for _, e := range ev {
		b, _ := json.Marshal(e)
		t.Logf("diag-fr1423-event %s", b)
	}
}

// fr1423Snapshot reads the body of the hub's /connz?subs=detail and both replicas' InMsgs and
// client ids. A read that fails is recorded beside the field it would have set.
func fr1423Snapshot(server *testnats.Server, closing, staying *Service) *fr1423Probe {
	p := &fr1423Probe{
		ClosingInMsgs: closing.conn.Stats().InMsgs,
		StayingInMsgs: staying.conn.Stats().InMsgs,
	}
	var err error
	if p.ClosingCID, err = closing.conn.GetClientID(); err != nil {
		p.ClosingCIDErr = err.Error()
	}
	if p.StayingCID, err = staying.conn.GetClientID(); err != nil {
		p.StayingCIDErr = err.Error()
	}
	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(server.MonitorURL() + "/connz?subs=detail")
	if err != nil {
		p.ConnzErr = err.Error()
		return p
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	p.Connz = string(body)
	if err != nil {
		p.ConnzErr = err.Error()
	} else if response.StatusCode != http.StatusOK {
		p.ConnzErr = response.Status
	}
	return p
}

// fr1423ConnectSession is connectSession (callout_test.go) whose sign callback also stores the
// nonce the server sent this connection in nonce. The caller reads nonce once the connect has
// returned.
func fr1423ConnectSession(t *testing.T, url string, s *session, errs chan<- error, nonce *string) (*nats.Conn, error) {
	t.Helper()
	sign := func(sent []byte) ([]byte, error) {
		*nonce = string(sent)
		proof, err := cipherclient.ConnectionProof(s.key, s.token, string(sent))
		return []byte(proof), err
	}
	options := []nats.Option{
		nats.UserJWT(func() (string, error) { return "-", nil }, sign),
		nats.Token(s.token),
		nats.Timeout(10 * time.Second),
		nats.NoReconnect(),
	}
	if errs != nil {
		options = append(options, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case errs <- err:
			default:
			}
		}))
	}
	nc, err := nats.Connect(url, options...)
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}
