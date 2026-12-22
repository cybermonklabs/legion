// Command publishcapture sends one owner-step notice through the daemon's Publish or
// PublishKeptNotice at the commit this program is built at, and
// saves the listener's answer beside the request that publish sent, as one fixture of the publish
// route's answers, which publishfixture.Write writes in the one format publishfixture.Read reads
// (../testdata/publish/README.md says the layout, ../testdata/publish/capture.sh, which builds and
// runs this program, how each answer is made).
//
// The request is recorded by an http.RoundTripper of this program's own, which Publish reaches as
// http.DefaultTransport, so the bytes saved are the bytes Publish sent and the listener read. The
// program writes the fixture whatever the listener answered, and exits 1 only where no answer came
// back at all; capture.sh judges whether the answer is the one the fixture is named for.
//
// With -print-role it publishes nothing and prints the role token of the owner of -issue's
// acceptance, the topic its publish names after notify.RoleTopicPrefix, which capture.sh claims
// for the session that is to hold it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// project is the Dispatch project of every issue the program publishes for. Its claim project
// token, acme, is the project capture.sh's registry calls name.
const project = "ACME"

// keptProject is the project of ciphertest.DaemonExchangeAccount, the scratch broker's daemon.
const keptProject = "EXAMPLE"

// redactedAuthorization is the Authorization header as a fixture saves it: the scheme alone. The
// tokens capture.sh uses are its own and grant nothing, but one is JWT-shaped, so none is saved.
const redactedAuthorization = "Bearer <redacted>"

func main() {
	var (
		listener       = flag.String("listener", "", "the listener's base URL, as the daemon's envoy_url")
		tokenFile      = flag.String("token-file", "", "the file holding the bearer the publish sends, read as the daemon reads its envoy_token_file; none sends no bearer")
		host           = flag.String("host", "", "the Host the publish names in place of the listener URL's host, whose address it still connects to")
		answer         = flag.String("answer", "", "the id of the answer, which names the fixture (<id>.json)")
		out            = flag.String("out", ".", "the directory the fixture is written to")
		issue          = flag.String("issue", "ACME-9001", "the issue whose owner the notice tells; its architect's role is the topic")
		row            = flag.Int64("row", 1, "the outbox row the notice is, whose key is the publish's dedupe key")
		taskBytes      = flag.Int("task-bytes", 0, "pad the notice's task to this many bytes (0 keeps it as it is)")
		deliveryMode   = flag.String("delivery-mode", "", "add a top-level delivery.mode to the payload")
		listenerCommit = flag.String("listener-commit", "", "the commit of the listener that answers")
		baseCommit     = flag.String("base-commit", "", "the commit this program and its Publish are built at")
		command        = flag.String("command", "", "the capture.sh command that made the fixture")
		run            = flag.String("run", "", "the Job or run that made the fixture")
		printRole      = flag.Bool("print-role", false, "print the role token of -issue's owner, the publish's topic after its prefix, and publish nothing")
		kept           = flag.Bool("kept", false, "capture a kept notice using the loopback scratch broker and CAPTURE_DAEMON_TOKEN_FILE")
	)
	flag.Parse()
	projectKey := project
	if *kept {
		projectKey = keptProject
	}
	if *printRole {
		owner, err := ownerRole(projectKey, *issue)
		if err != nil {
			fail(err)
		}
		if *kept {
			fmt.Printf("%s.%s\n", projectKey, owner)
		} else {
			fmt.Println(owner)
		}
		return
	}
	if *listener == "" || *answer == "" {
		fail(errors.New("-listener and -answer are required"))
	}
	var token string
	if *tokenFile != "" {
		read, err := config.ReadSecretPointer("-token-file", *tokenFile)
		if err != nil {
			fail(err)
		}
		token = read
	}
	topic, message, payload, key, err := ownerStep(projectKey, *issue, *row, *taskBytes, *deliveryMode)
	if err != nil {
		fail(err)
	}
	seen := &recorder{next: http.DefaultTransport, host: *host}
	var publishErr error
	if *kept {
		if *tokenFile != "" || *host != "" {
			fail(errors.New("-kept takes neither -token-file nor -host"))
		}
		broker := os.Getenv("CAPTURE_BROKER_URL")
		if !loopbackHTTP(*listener) || !loopbackHTTP(broker) {
			fail(errors.New("kept capture requires a listener and a scratch broker on 127.0.0.1"))
		}
		publisher, err := keptPublisher(*listener, broker, seen)
		if err != nil {
			fail(err)
		}
		topic = notify.RoleTopicPrefix + projectKey + "." + strings.TrimPrefix(topic, notify.RoleTopicPrefix)
		_, publishErr = publisher.PublishKeptNotice(context.Background(), topic, message, payload, key, roleholder.KeptRoleWindow)
	} else {
		http.DefaultTransport = seen
		_, publishErr = notify.New(*listener, token).Publish(context.Background(), topic, message, payload, key)
	}
	exchanged, err := seen.one()
	if err != nil {
		fail(fmt.Errorf("%s: %w (Publish answered %v)", *answer, err, publishErr))
	}
	fixture := publishfixture.Fixture{
		Answer:   *answer,
		Listener: *listenerCommit,
		Base:     *baseCommit,
		Command:  *command,
		Run:      *run,
		Request:  exchanged.sent,
		Response: exchanged.answered,
	}
	if err := publishfixture.Write(*out, fixture, exchanged.body); err != nil {
		fail(err)
	}
	fmt.Printf("%s: %d %s\n", *answer, fixture.Response.Status, oneLine(fixture.Response.Body))
}

func loopbackHTTP(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1" && u.Port() != "" && u.User == nil &&
		u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}

func keptPublisher(listener, broker string, transport http.RoundTripper) (*notify.HTTPPublisher, error) {
	env := func(name string) string {
		switch name {
		case cipherclient.IdentityVar:
			return cipherclient.IdentityKubernetes
		case cipherclient.MachineTokenFileVar:
			return os.Getenv("CAPTURE_DAEMON_TOKEN_FILE")
		}
		return ""
	}
	subject, err := cipherclient.MachineIdentity(env)
	if err != nil {
		return nil, err
	}
	key, err := cipherclient.MachineKey(env)
	if err != nil {
		return nil, err
	}
	session := "legion-daemon:" + keptProject
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker), Key: key, Subject: subject, Session: session,
		NoLauncherCredential: true, HTTP: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	})
	if err != nil {
		return nil, err
	}
	return notify.NewWithTransport(listener, cipherclient.NewTokenTransport(client, transport)).WithSourceSession(session), nil
}

// ownerRole is the role of the owner of issue's acceptance by rule (record.OwnerClaim): the
// architect claim of issue itself.
func ownerRole(project, issue string) (claim.Token, error) {
	return record.OwnerClaim(record.Issue{Key: issue, Project: project})
}

// ownerStep is the owner-step notice of issue's acceptance as the daemon's outbox publishes it
// (deliverNotice in internal/daemon/outbox.go): its topic is the role of the issue's owner
// (ownerRole), its message the notice's summary, its payload the notice as Published gives it,
// and its key the undated record.OutboxKey. The tool has no stored row with a created_at, and
// the listener uses the full dedupe key without interpreting its format, so the captured answers
// also apply to the daemon's dated keys.
func ownerStep(project, issue string, row int64, taskBytes int, deliveryMode string) (topic, message string, payload any, key string, err error) {
	owner, err := ownerRole(project, issue)
	if err != nil {
		return "", "", nil, "", err
	}
	task := "Accept " + issue + ": read the pull request's checks against the issue's verification, then sign off or ask for changes."
	if taskBytes > len(task) {
		task += " " + strings.Repeat("x", taskBytes-len(task)-1)
	}
	notice, key := record.Notice{
		Kind:      record.OwnerStepNotice,
		Role:      claim.RoleArchitect,
		Phase:     phase.Accepting,
		Reason:    task,
		OwnerStep: &record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1},
	}.Published(row)
	payload = notice
	if deliveryMode != "" {
		// The payload of a targeted delivery names its mode at the top level, where the
		// listener reads it before it forwards (deliveryModeVerdict in
		// packages/envoy/cmd/listener/api.go); a notice carries none of its own.
		encoded, err := json.Marshal(notice)
		if err != nil {
			return "", "", nil, "", err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			return "", "", nil, "", err
		}
		fields["delivery"], err = json.Marshal(map[string]string{"mode": deliveryMode})
		if err != nil {
			return "", "", nil, "", err
		}
		payload = fields
	}
	return notify.RoleTopicPrefix + string(owner), string(notice.Kind) + " on " + issue, payload, key, nil
}

// recorder is the program's own http.RoundTripper: it hands each request to next, with the Host
// host names where it names one and otherwise unchanged, and keeps the bytes of the request's
// body and of the answer's.
type recorder struct {
	next http.RoundTripper
	// host is the Host every request is sent with in place of its URL's host, "" for that host.
	// The connection still goes to the URL's address, so a listener on loopback is reached with a
	// Host that is not loopback.
	host string

	mu   sync.Mutex
	seen []exchange
}

// exchange is one request the recorder passed on and what came back: the answer, or err where
// none did.
type exchange struct {
	sent     publishfixture.Request
	body     []byte
	answered publishfixture.Response
	err      error
}

func (r *recorder) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		read, err := io.ReadAll(request.Body)
		request.Body.Close()
		if err != nil {
			return nil, err
		}
		body = read
	}
	passed := request.Clone(request.Context())
	passed.Body = io.NopCloser(bytes.NewReader(body))
	passed.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	passed.ContentLength = int64(len(body))
	headers := flatten(request.Header, "")
	headers["Host"] = request.URL.Host
	if r.host != "" {
		passed.Host = r.host
		headers["Host"] = r.host
	}
	for name, value := range headers {
		switch {
		case strings.EqualFold(name, "Authorization"):
			delete(headers, name)
			headers["Authorization"] = redactedAuthorization
			if strings.HasPrefix(value, "DPoP ") {
				headers["Authorization"] = "DPoP <redacted>"
			}
		case strings.EqualFold(name, "DPoP"):
			delete(headers, name)
		}
	}
	seen := exchange{sent: publishfixture.Request{Method: request.Method, Path: request.URL.Path, Headers: headers}, body: body}
	response, err := r.next.RoundTrip(passed)
	if err == nil {
		var answered []byte
		answered, err = io.ReadAll(response.Body)
		response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(answered))
		seen.answered = publishfixture.Response{Status: response.StatusCode, Headers: flatten(response.Header, "Date"), Body: string(answered)}
	}
	seen.err = err
	r.mu.Lock()
	r.seen = append(r.seen, seen)
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return response, nil
}

// one is the one exchange a publish makes, or why there is none to save.
func (r *recorder) one() (exchange, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case len(r.seen) != 1:
		return exchange{}, fmt.Errorf("the publish made %d requests, not one", len(r.seen))
	case r.seen[0].err != nil:
		return exchange{}, fmt.Errorf("the listener's answer did not come back: %w", r.seen[0].err)
	}
	return r.seen[0], nil
}

// flatten is header with each name's values joined by ", ", leaving out the header skip names.
func flatten(header http.Header, skip string) map[string]string {
	flat := make(map[string]string, len(header))
	for name, values := range header {
		if name != skip {
			flat[name] = strings.Join(values, ", ")
		}
	}
	return flat
}

// oneLine is body cut to one line of at most 200 bytes, for the program's log line.
func oneLine(body string) string {
	line := strings.Join(strings.Fields(body), " ")
	if len(line) > 200 {
		line = line[:200] + "..."
	}
	return line
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "capture:", err)
	os.Exit(1)
}
