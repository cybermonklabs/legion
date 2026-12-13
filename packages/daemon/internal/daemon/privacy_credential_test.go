package daemon

import (
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type privacyBlockedLog struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *privacyBlockedLog) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

type privacyRecordedTransport struct{ calls atomic.Int64 }

func (r *privacyRecordedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return nil, errors.New("the privacy read reached the process-wide stderr recorder")
}

// A main-client trade holds its token mutex while logging. A state read must neither take that
// mutex nor capture the process-wide TLS-timeout recorder, even if constructed after the main
// client. The latter ordering occurs in multiple daemon boots within one regression process.
func TestThePrivacyReaderNeverWaitsForTheGatedCredentialLog(t *testing.T) {
	// Not parallel: it replaces cipherclient's process-wide HTTP transport factory.
	previous := cipherclient.HTTPClient().Transport
	defer cipherclient.SetTransport(previous)
	broker := newCredentialBroker(t, mintsTheDaemonsToken)
	server := newCredentialDispatch(t, daemonWhoami("EXAMPLE"))
	cfg := brokerConfig(server.URL)
	env := getenvOf(podIdentity(t, broker.url))
	blocked := &privacyBlockedLog{entered: make(chan struct{}), release: make(chan struct{})}
	client, _, err := daemonBrokerClient(cfg, brokerReason(cfg), env, slog.New(slog.NewJSONHandler(blocked, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	finished := make(chan error, 1)
	go func() { _, err := client.Token(ctx); finished <- err }()
	release := sync.OnceFunc(func() { close(blocked.release) })
	defer release()
	testwait.Receive(t, "the main broker trade blocked inside its log write", blocked.entered)
	recorded := &privacyRecordedTransport{}
	cipherclient.SetTransport(recorded)
	transport, err := privacyCredential(cfg, "", env)
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		answer, err := daemonDispatchClient(cfg, transport, "", nil).ProjectPrivacy(ctx, cfg.Project)
		if err == nil && answer.State != dispatch.PrivacyPublic {
			err = errors.New("the independent read did not answer public")
		}
		read <- err
	}()
	if err := testwait.Receive(t, "a privacy read while the main token lock and stderr are blocked", read); err != nil {
		t.Fatal(err)
	}
	if got := recorded.calls.Load(); got != 0 {
		t.Fatalf("privacy read used the stderr-recording transport %d times", got)
	}
	release()
	if err := testwait.Receive(t, "the main trade after its log is drained", finished); err != nil {
		t.Fatal(err)
	}
}

func TestTheSilentPrivacyCredentialPreservesTheNoDispatchCase(t *testing.T) {
	t.Parallel()
	transport, err := privacyCredential(brokerConfig(""), "unused", func(string) string { t.Error("no Dispatch URL read an identity variable"); return "" })
	if err != nil || transport != nil {
		t.Fatalf("no Dispatch URL = %v, %v; want no transport", transport, err)
	}
}
