package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type actorDeleteRuntime struct {
	err   error
	mu    sync.Mutex
	asked []string
}

func (*actorDeleteRuntime) CleanupTree(context.Context, string) error { return nil }

func (r *actorDeleteRuntime) DeleteRescuedIssueActor(_ context.Context, issue string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, issue)
	return r.err
}

func (r *actorDeleteRuntime) askedIssues() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asked...)
}

func actorDeleteDaemon(t *testing.T, err error) (*operatorDaemon, *actorDeleteRuntime) {
	t.Helper()
	deleter := &actorDeleteRuntime{err: err}
	return newOperatorDaemon(t, func(o *api.Options) { o.Releaser = deleter }), deleter
}

func (d *operatorDaemon) actorDelete(args ...string) (int, string, string) {
	d.t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"legion", "actor", "delete"}, args...), &out, &errb)
	for name, stream := range map[string]string{"stdout": out.String(), "stderr": errb.String()} {
		if strings.Contains(stream, claimsOperatorToken) {
			d.t.Fatalf("legion actor delete %v printed the operator token on %s: %q", args, name, stream)
		}
	}
	return code, out.String(), errb.String()
}

func TestActorDeleteCommand(t *testing.T) {
	t.Parallel()
	t.Run("without --rescued it refuses and reaches no daemon", func(t *testing.T) {
		t.Parallel()
		d, deleter := actorDeleteDaemon(t, nil)
		code, _, errb := d.actorDelete(append([]string{"--issue", "LEGION-7"}, d.reach()...)...)
		if code != 2 || !strings.Contains(errb, "--rescued is required") {
			t.Fatalf("legion actor delete with no --rescued = %d, stderr %q; want 2 naming --rescued", code, errb)
		}
		d.wantNothingReached()
		if asked := deleter.askedIssues(); len(asked) != 0 {
			t.Fatalf("the runtime was asked %v, want no call", asked)
		}
	})
	t.Run("without --issue it refuses and reaches no daemon", func(t *testing.T) {
		t.Parallel()
		d, _ := actorDeleteDaemon(t, nil)
		code, _, errb := d.actorDelete(append([]string{"--rescued"}, d.reach()...)...)
		if code != 2 || !strings.Contains(errb, "--issue is required") {
			t.Fatalf("legion actor delete with no --issue = %d, stderr %q; want 2 naming --issue", code, errb)
		}
		d.wantNothingReached()
	})
	t.Run("a rescued issue's actor is deleted", func(t *testing.T) {
		t.Parallel()
		d, deleter := actorDeleteDaemon(t, nil)
		code, out, errb := d.actorDelete(append([]string{"--issue", "LEGION-7", "--rescued"}, d.reach()...)...)
		if code != 0 || errb != "" || out != "actor of LEGION-7 deleted, with its volume\n" {
			t.Fatalf("legion actor delete = %d, stdout %q, stderr %q; want 0 and the deleted line", code, out, errb)
		}
		seen := d.lastOperatorRequest()
		if seen.Method != http.MethodPost || seen.Path != api.OperatorActorDeleteRoute {
			t.Fatalf("request = %s %s, want POST %s", seen.Method, seen.Path, api.OperatorActorDeleteRoute)
		}
		var sent api.OperatorActorDeleteRequest
		if err := json.Unmarshal(seen.Body, &sent); err != nil || sent != (api.OperatorActorDeleteRequest{Issue: "LEGION-7", Rescued: true}) {
			t.Fatalf("body %s (%v), want LEGION-7 with rescued true", seen.Body, err)
		}
		if asked := deleter.askedIssues(); len(asked) != 1 || asked[0] != "LEGION-7" {
			t.Fatalf("the runtime was asked %v, want LEGION-7 once", asked)
		}
	})
	t.Run("--json prints the daemon's answer", func(t *testing.T) {
		t.Parallel()
		d, _ := actorDeleteDaemon(t, nil)
		code, out, errb := d.actorDelete(append([]string{"--issue", "LEGION-7", "--rescued", "--json"}, d.reach()...)...)
		var answer api.OperatorActorDeleteResponse
		if code != 0 || errb != "" || json.Unmarshal([]byte(out), &answer) != nil || answer != (api.OperatorActorDeleteResponse{Issue: "LEGION-7", Deleted: true}) {
			t.Fatalf("legion actor delete --json = %d, stdout %q, stderr %q; want 0 and the answer", code, out, errb)
		}
	})
	t.Run("a held actor is refused with its keys", func(t *testing.T) {
		t.Parallel()
		d, _ := actorDeleteDaemon(t, &runtime.ActorHeldError{Issue: "LEGION-7", Keys: []string{"report-a"}, Unread: []string{"request-b"}})
		code, out, errb := d.actorDelete(append([]string{"--issue", "LEGION-7", "--rescued"}, d.reach()...)...)
		if code != 1 || out != "" {
			t.Fatalf("legion actor delete of a held actor = %d, stdout %q; want 1 and no stdout", code, out)
		}
		for _, want := range []string{"409", api.ActorDeleteHeld, "report-a", "request-b"} {
			if !strings.Contains(errb, want) {
				t.Fatalf("stderr %q does not name %q", errb, want)
			}
		}
	})
	t.Run("an issue with no actor is refused, not reported deleted", func(t *testing.T) {
		t.Parallel()
		d, _ := actorDeleteDaemon(t, fmt.Errorf("find LEGION-21's actor: %w", runtime.ErrNoActor))
		code, out, errb := d.actorDelete(append([]string{"--issue", "LEGION-21", "--rescued"}, d.reach()...)...)
		if code != 1 || out != "" {
			t.Fatalf("legion actor delete of an issue with no actor = %d, stdout %q; want 1 and no stdout", code, out)
		}
		for _, want := range []string{"404", api.ActorDeleteNone, "LEGION-21"} {
			if !strings.Contains(errb, want) {
				t.Fatalf("stderr %q does not name %q", errb, want)
			}
		}
	})
	t.Run("a refusal's control characters are shown, not sent to the terminal", func(t *testing.T) {
		t.Parallel()
		d, _ := actorDeleteDaemon(t, &runtime.ActorHeldError{Issue: "LEGION-7", Keys: []string{"report-\x1b]0;owned\a"}})
		code, _, errb := d.actorDelete(append([]string{"--issue", "LEGION-7", "--rescued"}, d.reach()...)...)
		if code != 1 || strings.ContainsAny(errb, "\x1b\a") || !strings.Contains(errb, `report-\x1b]0;owned\a`) {
			t.Fatalf("legion actor delete of a held actor = %d, stderr %q; want 1 and the report's name with its control characters escaped", code, errb)
		}
	})
}
