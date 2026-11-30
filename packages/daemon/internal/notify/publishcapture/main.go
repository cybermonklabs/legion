// Command publishcapture makes one publish of an owner-step notice to an Envoy listener through
// notify.HTTPPublisher.Publish, the daemon's own client at the commit this program is built at, and
// saves the listener's answer beside the request that publish sent, as one fixture of the publish
// route's answers (../testdata/publish/README.md says the layout, ../testdata/publish/capture.sh,
// which builds and runs this program, how each answer is made).
//
// The request is recorded by an http.RoundTripper of this program's own, which Publish reaches as
// http.DefaultTransport, so the bytes saved are the bytes Publish sent and the listener read. The
// program writes the fixture whatever the listener answered, and exits 1 only where no answer came
// back at all; capture.sh judges whether the answer is the one the fixture is named for.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// inlineBodyLimit is the largest request body a fixture holds inline. A larger one, the 4.5 MiB
// and 1.5 MiB publishes of 413-body and 413-forward-too-large, is saved gzipped in a file of its
// own beside the fixture, which keeps every fixture under the repository's 2 MiB file bound.
const inlineBodyLimit = 256 << 10

// redactedAuthorization is the Authorization header as a fixture saves it: the scheme alone. The
// tokens capture.sh uses are its own and grant nothing, but one is JWT-shaped, so none is saved.
const redactedAuthorization = "Bearer <redacted>"

func main() {
	var (
		listener       = flag.String("listener", "", "the listener's base URL, as the daemon's envoy_url")
		token          = flag.String("token", "", "the bearer the publish sends, as the daemon's envoy_token_file")
		answer         = flag.String("answer", "", "the id of the answer, which names the fixture (<id>.json)")
		out            = flag.String("out", ".", "the directory the fixture is written to")
		issue          = flag.String("issue", "INFRA-9001", "the issue whose owner the notice tells; its architect's role is the topic")
		project        = flag.String("project", "INFRA", "the issue's project")
		row            = flag.Int64("row", 1, "the outbox row the notice is, whose key is the publish's dedupe key")
		taskBytes      = flag.Int("task-bytes", 0, "pad the notice's task to this many bytes (0 keeps it as it is)")
		deliveryMode   = flag.String("delivery-mode", "", "add a top-level delivery.mode to the payload")
		listenerCommit = flag.String("listener-commit", "", "the commit of the listener that answers")
		baseCommit     = flag.String("base-commit", "", "the commit this program and its Publish are built at")
		command        = flag.String("command", "", "the capture.sh command that made the fixture")
		run            = flag.String("run", "", "the Job or run that made the fixture")
		timeout        = flag.Duration("timeout", 30*time.Second, "the bound of the whole publish")
	)
	flag.Parse()
	if *listener == "" || *answer == "" {
		fail(errors.New("-listener and -answer are required"))
	}
	topic, message, payload, key, err := ownerStep(*project, *issue, *row, *taskBytes, *deliveryMode)
	if err != nil {
		fail(err)
	}
	seen := &recorder{next: http.DefaultTransport}
	http.DefaultTransport = seen
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	holder, published := notify.New(*listener, *token).Publish(ctx, topic, message, payload, key)
	exchanged, err := seen.one()
	if err != nil {
		fail(fmt.Errorf("%s: %w (Publish answered %v)", *answer, err, published))
	}
	fixture := capturedAnswer{
		Answer:    *answer,
		Listener:  *listenerCommit,
		Base:      *baseCommit,
		Command:   *command,
		Run:       *run,
		Request:   exchanged.sent,
		Response:  exchanged.answered,
		Published: publishAnswer{Holder: holder},
	}
	if published != nil {
		fixture.Published.Error = published.Error()
	}
	if err := fixture.write(*out, exchanged.body); err != nil {
		fail(err)
	}
	fmt.Printf("%s: %d %s\n", *answer, fixture.Response.Status, oneLine(fixture.Response.Body))
}

// ownerStep is the owner-step notice of issue's acceptance as the daemon's outbox publishes it
// (deliverNotice in internal/daemon/outbox.go): its topic is the role of the issue's owner by rule
// (record.OwnerClaim), its message the notice's summary, its payload the notice as Published gives
// it, and its key the outbox row's.
func ownerStep(project, issue string, row int64, taskBytes int, deliveryMode string) (topic, message string, payload any, key string, err error) {
	owner, err := record.OwnerClaim(record.Issue{Key: issue, Project: project})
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

// capturedAnswer is one fixture: the answer the listener gave, the request the publish sent, and
// where both came from.
type capturedAnswer struct {
	Answer    string         `json:"answer"`
	Listener  string         `json:"listener"`
	Base      string         `json:"base"`
	Command   string         `json:"command"`
	Run       string         `json:"run"`
	Request   sentRequest    `json:"request"`
	Response  listenerAnswer `json:"response"`
	Published publishAnswer  `json:"published"`
}

// sentRequest is the request the publish sent: Body is its JSON body where it is no larger than
// inlineBodyLimit, else BodyGzip names the file beside the fixture that holds it gzipped.
// BodySHA256 is the digest of the exact bytes sent, either way.
type sentRequest struct {
	Method     string            `json:"method"`
	Path       string            `json:"path"`
	Headers    map[string]string `json:"headers"`
	Body       json.RawMessage   `json:"body,omitempty"`
	BodyGzip   string            `json:"body_gzip,omitempty"`
	BodySHA256 string            `json:"body_sha256"`
}

// listenerAnswer is the listener's answer: its status, every header but Date, and its body as it
// came.
type listenerAnswer struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// publishAnswer is what Publish returned for the answer: the holder, and its error's text.
type publishAnswer struct {
	Holder string `json:"holder"`
	Error  string `json:"error,omitempty"`
}

// write writes the fixture to dir as <answer>.json, with body, the request's exact bytes, inline
// or in <answer>.request.json.gz beside it.
func (f capturedAnswer) write(dir string, body []byte) error {
	digest := sha256.Sum256(body)
	f.Request.BodySHA256 = hex.EncodeToString(digest[:])
	if len(body) > inlineBodyLimit {
		f.Request.BodyGzip = f.Answer + ".request.json.gz"
		var zipped bytes.Buffer
		writer := gzip.NewWriter(&zipped)
		if _, err := writer.Write(body); err != nil {
			return err
		}
		if err := writer.Close(); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, f.Request.BodyGzip), zipped.Bytes(), 0o644); err != nil {
			return err
		}
	} else {
		f.Request.Body = body
	}
	// Written with no HTML escaping, so a body's "<" and "&" read as the listener wrote them; the
	// request's body keeps the escapes Publish's own encoding gave it, which compacting leaves.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(f); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, f.Answer+".json"), encoded.Bytes(), 0o644)
}

// recorder is the program's own http.RoundTripper: it hands each request to next unchanged and
// keeps the bytes of the request's body and of the answer's.
type recorder struct {
	next http.RoundTripper

	mu   sync.Mutex
	seen []exchange
}

// exchange is one request the recorder passed on and what came back: the answer, or err where
// none did.
type exchange struct {
	sent     sentRequest
	body     []byte
	answered listenerAnswer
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
	if _, ok := headers["Authorization"]; ok {
		headers["Authorization"] = redactedAuthorization
	}
	seen := exchange{sent: sentRequest{Method: request.Method, Path: request.URL.Path, Headers: headers}, body: body}
	response, err := r.next.RoundTrip(passed)
	if err == nil {
		var answered []byte
		answered, err = io.ReadAll(response.Body)
		response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(answered))
		seen.answered = listenerAnswer{Status: response.StatusCode, Headers: flatten(response.Header, "Date"), Body: string(answered)}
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
