// Package assignees is the broker's read of whom a Dispatch issue is assigned to: the broker lists
// a Legion pod's request for a shared human-tier secret in that person's Inbox, the pod's claim
// naming the issue (requests.Machine.Assignees). It links ciphertoken and net/http alone, beside
// the standard library, so the broker reads an assignee without any of the model judge's code,
// which runs as cipher-judge, a program of its own with its own reader of Dispatch.
package assignees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// ErrNoIssue is Dispatch answering 404 for the issue key asked: no issue carries it.
var ErrNoIssue = errors.New("dispatch holds no issue with this key")

// maxAnswer bounds what one answer is read of: an issue read is a few KiB, and an answer past a
// megabyte fails the read rather than being held in memory.
const maxAnswer = 1 << 20

// program is the name every read gives in its User-Agent, before the broker's build
// (Reader.Commit).
const program = "envoy-broker-assignees"

// Reader reads an issue's assignee from Dispatch, and it is a read alone: one GET of the issue,
// GET /api/v1/issues/{key}, an authAny route, under the broker's own projected ServiceAccount
// token, which authenticates as a service actor holding no scope. It writes nothing and reads
// nothing that belongs to a person.
type Reader struct {
	// BaseURL is the root Dispatch's /api/v1 paths hang off (BROKER_JUDGE_DISPATCH_URL).
	BaseURL string
	// Account is the broker's own projected ServiceAccount token for Dispatch, read at call time,
	// so a rotated token reaches the broker with no restart; cmd/cipherd wires
	// ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", the file that setting names).
	Account ciphertoken.Account
	// HTTP is the client every read is made with; a nil client is http.DefaultClient.
	HTTP *http.Client
	// Commit is the commit the broker was built from (cmd/cipherd's buildRelease), which every
	// read names in its User-Agent, `envoy-broker-assignees/<commit>`, so Dispatch's access log
	// tells these reads from other callers'; empty names `(devel)`, a build that holds none.
	Commit string
}

// Assignee is the person the issue key names is assigned to, "" for an issue nobody is. It reads
// the issue alone, one GET under the token Account reads, which is read before the call, so a
// broker whose token cannot be read makes no call at all. It decodes the assignee and nothing
// else, so the issue's other members, whatever their shape, are not read. A 404 is ErrNoIssue;
// every other answer that is not 200, an answer past maxAnswer, and one whose assignee is neither
// a string nor null is an error. A null assignee decodes as "".
func (r Reader) Assignee(ctx context.Context, key string) (string, error) {
	token, err := r.Account.Read()
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimSuffix(r.BaseURL, "/") + "/api/v1/issues/" + url.PathEscape(key)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("the broker's assignee read could not be built: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	commit := r.Commit
	if commit == "" {
		commit = "(devel)"
	}
	request.Header.Set("User-Agent", program+"/"+commit)
	client := r.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	answer, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("dispatch did not answer: %w", err)
	}
	defer answer.Body.Close()
	body := io.LimitReader(answer.Body, maxAnswer)
	switch answer.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		_, _ = io.Copy(io.Discard, body)
		return "", fmt.Errorf("%w: %s", ErrNoIssue, key)
	default:
		// A refusal's body says nothing the read acts on. It is drained to the same bound rather
		// than read, so the connection goes back to the pool.
		_, _ = io.Copy(io.Discard, body)
		return "", fmt.Errorf("dispatch answered %d for issue %s", answer.StatusCode, key)
	}
	var row struct {
		Assignee string `json:"assignee"`
	}
	if err := json.NewDecoder(body).Decode(&row); err != nil {
		return "", fmt.Errorf("dispatch's answer for issue %s could not be read: %w", key, err)
	}
	return row.Assignee, nil
}
