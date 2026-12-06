package collect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/backoff"
)

// errUnanswered is a request a server gave no whole answer to: a read a later attempt may clear.
var errUnanswered = errors.New("the server gave no answer")

// serverRefusal is a request a server answered with a status other than 2xx: what it was, the
// route, the status, the start of what the server said, and the headers it sent, which a rate
// limit's wait reads.
type serverRefusal struct {
	what, target string
	status       int
	body         string
	header       http.Header
}

func (e *serverRefusal) Error() string {
	return fmt.Sprintf("%s answered %d %s for %s: %s", e.what, e.status, http.StatusText(e.status), e.target, e.body)
}

// retryAttempts is how many times a read that a server refuses for now is made before its
// refusal is the answer, and retryFirstWait and retryLongestWait bound the wait before each next
// attempt, which doubles from the first: about a minute in all.
const (
	retryAttempts    = 7
	retryFirstWait   = time.Second
	retryLongestWait = 30 * time.Second
)

// retry runs attempt until it succeeds, it fails with an error retryable does not call one a
// later attempt may clear, or retryAttempts attempts have failed, waiting with wait before each
// next attempt.
func retry(ctx context.Context, wait func(context.Context, time.Duration) error, retryable func(error) bool,
	attempt func() error,
) error {
	delay := retryFirstWait
	for n := 1; ; n++ {
		err := attempt()
		if err == nil || n == retryAttempts || !retryable(err) {
			return err
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
		delay = min(2*delay, retryLongestWait)
	}
}

// waitOf is how a reader of the collection waits: the wait the configuration gave, and a timer
// where it gave none.
func waitOf(cfg Config) func(context.Context, time.Duration) error {
	if cfg.Wait != nil {
		return cfg.Wait
	}
	return backoff.Sleep
}

// stderrOf is where the collection tells what it does beside reading: the writer the
// configuration gave, and os.Stderr where it gave none.
func stderrOf(cfg Config) io.Writer {
	if cfg.Stderr != nil {
		return cfg.Stderr
	}
	return os.Stderr
}

// trimBody is the start of what a server said, for a refusal's message: a body no longer than
// 300 bytes, with no white space at either end.
func trimBody(body []byte) []byte {
	return bytes.TrimSpace(body[:min(len(body), 300)])
}
