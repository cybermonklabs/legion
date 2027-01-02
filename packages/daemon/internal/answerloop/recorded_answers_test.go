package answerloop

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type recordedAnswer struct {
	Method     string          `json:"method"`
	Path       string          `json:"path"`
	Status     int             `json:"status"`
	Connection string          `json:"connection"`
	Body       json.RawMessage `json:"body"`
}

func (a recordedAnswer) serve(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	if a.Connection != "" {
		w.Header().Set("Connection", a.Connection)
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

func recordedReleaseOneAnswers(t *testing.T) (base, head []recordedAnswer) {
	t.Helper()
	var recorded struct {
		Base []recordedAnswer `json:"base"`
		Head []recordedAnswer `json:"head"`
	}
	if err := json.Unmarshal([]byte(fileContent(t, filepath.Join("..", "..", "..", "contracts", "fixtures", "no_route_answers.json"))), &recorded); err != nil {
		t.Fatal(err)
	}
	atV2 := slices.DeleteFunc(recorded.Base, func(row recordedAnswer) bool { return !strings.HasPrefix(row.Path, "/api/v2/") })
	return atV2, recorded.Head
}

func recordedDefineFrame(t *testing.T) string {
	t.Helper()
	var corpus []struct {
		Kind  string          `json:"kind"`
		Frame json.RawMessage `json:"frame"`
	}
	if err := json.Unmarshal([]byte(fileContent(t, filepath.Join("..", "..", "..", "envoy", "cmd", "listener", "testdata", "release_one_direct_post_frames.json"))), &corpus); err != nil {
		t.Fatal(err)
	}
	for _, entry := range corpus {
		if entry.Kind == "Define side question" {
			return string(entry.Frame)
		}
	}
	t.Fatal("the release-one frame corpus holds no Define side question")
	return ""
}

func serveRecorded(t *testing.T, r *rig, route string, answer func(send int) recordedAnswer) *atomic.Int64 {
	t.Helper()
	sends := new(atomic.Int64)
	r.dispatch = newStandIn(t, func(w http.ResponseWriter, req request) {
		send := int(sends.Add(1))
		if req.Method != http.MethodPost || req.Path != route {
			t.Errorf("Dispatch took %s %s; want POST %s", req.Method, req.Path, route)
		}
		answer(send).serve(w)
	})
	r.cfg.Dispatch = dispatch.New(r.dispatch.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
	return sends
}

func controllerHandoffs(r *rig) string {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	if len(r.rec.passed) == 0 && len(r.rec.wakes) == 0 && len(r.rec.decisions) == 0 {
		return ""
	}
	return fmt.Sprintf("passed on %+v, wakes %+v, decisions %+v", r.rec.passed, r.rec.wakes, r.rec.decisions)
}

func isDirectReplyTo(post request, attempt int) bool {
	return reflect.DeepEqual(post.Body["actor"], map[string]any{"kind": "session", "id": "ses_tester"}) &&
		post.Body["target"] == "session:ses_tester" && post.Body["attempt"] == float64(attempt)
}

func TestTheLoopReadsTheRecordedReleaseOneAnswers(t *testing.T) {
	base, head := recordedReleaseOneAnswers(t)
	schedule := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

	heads := []struct {
		name    string
		attempt int
		extra   map[string]any
		want    store.QuestionState
	}{
		{"direct post answered 201", 1, nil, store.QuestionPosted},
		{"broadcast copy answered 201", 2, map[string]any{"broadcast_id": "b-1"}, store.QuestionPosted},
		{"Ask Rewrite side question answered 201", 1, map[string]any{"reply_to": "d-0", "thread_root_id": "d-0"}, store.QuestionPosted},
		{"direct post sent again answered 200", 1, nil, store.QuestionPosted},
		{"missing comment answered 404 COMMENT_NOT_FOUND", 1, nil, store.QuestionDropped},
	}
	if len(base) != 15 || len(head) != len(heads) {
		t.Fatalf("recorded answers = %d base and %d head; want the 15 base answers at /api/v2 and %d head answers", len(base), len(head), len(heads))
	}

	t.Run("a base no-route answer is a wait on the 1, 2, 4 second schedule and never final", func(t *testing.T) {
		r := newRig(t)
		r.conversation("ses_tester", testerToken, 0)
		r.factor = 0.5
		sleep := r.cfg.Sleep
		for i, row := range base {
			t.Run(fmt.Sprintf("%02d %s", i, row.Method), func(t *testing.T) {
				t.Logf("recorded answer to %s %s: %d", row.Method, row.Path, row.Status)
				parent := r.t
				r.t = t
				defer func() { r.t = parent }()
				beforeAnswers, beforeWaits := r.answerCount(), len(waited(r))
				commentID := fmt.Sprintf("recorded-base-%02d", i)
				asked, route := noRouteAsked(commentID)
				id := QuestionID(project, directIdentity(commentID, 1), string(testerToken))
				sends := serveRecorded(t, r, route, func(send int) recordedAnswer {
					if send > len(schedule) {
						return head[0]
					}
					return row
				})
				r.cfg.Sleep = func(ctx context.Context, delay time.Duration) error {
					if err := sleep(ctx, delay); err != nil {
						return err
					}
					waits := waited(r)[beforeWaits:]
					q, _, err := r.st.Question(ctx, id)
					if err != nil {
						return err
					}
					if len(waits) > len(schedule) || delay != schedule[len(waits)-1] || sends.Load() != int64(len(waits)) {
						t.Errorf("wait %d of %v after %d sends; want the next of %v after one no-route answer each", len(waits), waits, sends.Load(), schedule)
					}
					if q.State != store.QuestionAppended || q.PassReason != "" || q.ReplyText == "" {
						t.Errorf("at wait %d the question = %s, pass_reason %q, reply %q; want its reply kept and the question not final", len(waits), q.State, q.PassReason, q.ReplyText)
					}
					if handed := controllerHandoffs(r); handed != "" {
						t.Errorf("at wait %d: %s; want nothing handed on while the answer waits", len(waits), handed)
					}
					return nil
				}
				r.restart()
				r.receive(asked)
				r.drain()

				q, found, err := r.st.Question(r.ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				posts := r.dispatch.posts()
				if !found || q.State != store.QuestionPosted || q.PassReason != "" {
					t.Errorf("question found %t, %s, pass_reason %q; want it posted once the head answers", found, q.State, q.PassReason)
				}
				if len(posts) != len(schedule)+1 {
					t.Errorf("posts = %s; want %d sends: the recorded no-route answer 3 times, then the recorded 201", describe(posts), len(schedule)+1)
				}
				if waits := waited(r)[beforeWaits:]; !slices.Equal(waits, schedule) {
					t.Errorf("waits = %v; want %v", waits, schedule)
				}
				if got := r.answerCount() - beforeAnswers; got != 1 {
					t.Errorf("model answers = %d; want the one answer sent every time", got)
				}
				for _, post := range posts {
					if !isDirectReplyTo(post, 1) || !reflect.DeepEqual(post.Body, posts[0].Body) || !strings.Contains(fmt.Sprint(post.Body["body"]), id) {
						t.Errorf("post = %s; want the same marked answer to attempt 1 each time", describe([]request{post}))
					}
				}
				if handed := controllerHandoffs(r); handed != "" {
					t.Errorf("%s; want nothing handed to the controller", handed)
				}
			})
		}
	})

	t.Run("a head answer is final or answered and never a wait", func(t *testing.T) {
		for i, tc := range heads {
			t.Run(tc.name, func(t *testing.T) {
				row := head[i]
				t.Logf("recorded answer to %s %s: %d", row.Method, row.Path, row.Status)
				commentID := strings.TrimSuffix(strings.TrimPrefix(row.Path, "/api/v2/comments/"), "/direct-replies")
				asked, route := directPost("ses_tester", "ses_tester", commentID, 7, tc.attempt, "Why "+commentID+"?", tc.extra)
				if route != row.Path || row.Method != http.MethodPost {
					t.Fatalf("the loop answers %s; want the recorded POST %s", route, row.Path)
				}
				id := QuestionID(project, directIdentity(commentID, tc.attempt), string(testerToken))
				r := newRig(t)
				r.conversation("ses_tester", testerToken, 0)
				sends := serveRecorded(t, r, route, func(int) recordedAnswer { return row })
				r.restart()
				r.receive(asked)
				r.drain()

				q, found, err := r.st.Question(r.ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				posts := r.dispatch.posts()
				if !found || q.State != tc.want {
					t.Errorf("question found %t, %s, pass_reason %q; want %s", found, q.State, q.PassReason, tc.want)
				}
				if sends.Load() != 1 || len(posts) != 1 || !isDirectReplyTo(posts[0], tc.attempt) {
					t.Errorf("posts = %s; want one answer to attempt %d", describe(posts), tc.attempt)
				}
				if waits := waited(r); len(waits) != 0 {
					t.Errorf("waits = %v; want none", waits)
				}
				if r.answerCount() != 1 || q.ReplyText == "" {
					t.Errorf("model answers = %d, reply = %q; want one generated answer kept", r.answerCount(), q.ReplyText)
				}
				if tc.want == store.QuestionPosted && q.PassReason != "" {
					t.Errorf("pass_reason = %q; want none for an answer Dispatch took", q.PassReason)
				}
				if tc.want == store.QuestionDropped {
					r.rec.mu.Lock()
					if q.PassReason != string(ReasonPostRefused) || len(r.rec.passed) != 1 || r.rec.passed[0].ID != id ||
						r.rec.passed[0].Reason != string(ReasonPostRefused) || len(r.rec.wakes) != 0 || len(r.rec.decisions) != 0 {
						t.Errorf("pass_reason = %q, passed on %+v, wakes %+v, decisions %+v; want the refused question passed to the controller once as post_refused",
							q.PassReason, r.rec.passed, r.rec.wakes, r.rec.decisions)
					}
					r.rec.mu.Unlock()
				} else if handed := controllerHandoffs(r); handed != "" {
					t.Errorf("%s; want nothing handed to the controller for the recorded %d", handed, row.Status)
				}
			})
		}
	})

	t.Run("a Define side question that lists no delivery is not answered", func(t *testing.T) {
		r := newRig(t)
		r.conversation("s-writer", testerToken, 0)
		r.dispatch = newStandIn(t, func(w http.ResponseWriter, _ request) { head[0].serve(w) })
		r.cfg.Dispatch = dispatch.New(r.dispatch.URL, dispatchtest.Contract, dispatch.BearerTransport("dispatch-token", nil))
		r.restart()
		r.receive(dispatchHandoff("s-writer", recordedDefineFrame(t)))
		r.drain()
		if len(r.questions()) != 0 || r.answerCount() != 0 {
			t.Errorf("questions = %+v, model answers = %d; want none", r.questions(), r.answerCount())
		}
		if len(r.dispatch.posts()) != 0 || len(waited(r)) != 0 {
			t.Errorf("posts = %s, waits = %v; want no answer and no wait", describe(r.dispatch.posts()), waited(r))
		}
		if handed := controllerHandoffs(r); handed != "" {
			t.Errorf("%s; want nothing handed on", handed)
		}
	})
}
