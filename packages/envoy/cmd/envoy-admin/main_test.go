package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/sessionmail"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsconn"
)

const privateMessage = "the message body is confidential 6e811ef5"
const privateTopic = "topics.must.not.be.printed.6e811ef5"
const privateSender = "sender-must-not-be-printed-6e811ef5"
const mailID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var reportArgs = []string{"session", "report", "session-a"}
var giveArgs = []string{"session", "give-again", "session-a", "--since", "2026-12-28T00:00:00Z"}
var placeArgs = []string{"session", "set-place", "session-a"}

func reportWith(reason string) string {
	return fmt.Sprintf(`{"status":"report","session":"session-a","at":1798525800000,"mailbox_id":"mailbox-1","log_id":"log-1","unread":[],"reasons":[{"code":%q,"since":1798525100000,"by":"session-b","session":"session-before","change":8,"seq":48212,"log_seq":19205,"lag_ms":70100,"log_behind":9,"why":"loss_look","direct_mail":true}],"mailboxes":[{"session":"session-a","place":{"seq":48210,"log_seq":19200},"newest":48213,"waiting":2,"waiting_is_least":true,"log_may_hold_more":true,"oldest":{"seq":48212,"log_seq":19205,"first_at":1798524900000},"withheld_newest":48211,"passed_unseen":48209}],"mailboxes_left_out":3,"at_host":[{"session":"session-a","seq":48212,"log_seq":19205,"message_id":%q,"first_at":1798524900000},{"session":"session-before","seq":48213}],"at_host_left_out":4,"refused_above_place":[{"seq":48214,"notice":"0123456789abcdef0123456789abcdef"}],"refused_left_out":6,"gaps":[{"kind":"lost","session":"session-a","mailbox_id":"mailbox-1","since":1798524900000,"noted":false,"reason":"future_gap_reason"}],"given_again":[{"session":"session-a","since":1798416000000,"given_at":1798525800000,"next":48002,"to":48210},{"session":"session-before","since":1798416000000,"given_at":1798525700000,"next":32011,"to":33000}],"late":5,"fanout":[{"slice":3,"sessions":["session-a"],"passed":19205,"log_last":19210,"written_at":1798525799000,"lag_ms":400},{"slice":4,"sessions":["session-before"],"passed":19000,"log_last":19210,"written_at":1798525798000,"lag_ms":800}]}`, reason, mailID)
}

func reportOfMailboxes(count int) string {
	mailboxes := make([]string, count)
	for i := range mailboxes {
		mailboxes[i] = fmt.Sprintf(`{"session":"session-%d"}`, i)
	}
	return `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[],"mailboxes":[` + strings.Join(mailboxes, ",") + `],"mailboxes_left_out":3}`
}

type operatorCase struct {
	name                       string
	args                       []string
	report, give, set, refusal string
	silent, reportSilent       bool
	code                       int
	first, mailbox             string
	want, absent               []string
	calls                      int
}

func operatorCases() []operatorCase {
	var cases []operatorCase
	for _, reason := range []string{"host_busy", "future_reason"} {
		cases = append(cases, operatorCase{name: "reason_" + reason, args: reportArgs, report: reportWith(reason), first: "unread:", want: []string{reason, "by: session-b", "session: session-before", "change: 8", "seq: 48212", "log_seq: 19205", "lag_ms: 70100", "why: loss_look", "direct_mail: true", "log_id: log-1", "waiting: at least 2", "oldest:", "2026-12-29T", "at_host:", mailID, "session-before", "refused_above_place:", "withheld_newest: 48211", "passed_unseen: 48209", "fanout:", "Older refusals", "log_may_hold_more: true", "Mail may remain in the log without a mailbox copy yet.", "given_again: 2", "next: 48002", "next: 32011", "to: 33000", "slice: 3 sessions: session-a", "slice: 4 sessions: session-before", "log_behind: 9", "reason: future_gap_reason", "late: 5", "mailboxes_left_out: 3", "at_host_left_out: 4", "refused_left_out: 6", "noted: false"}, calls: 1})
	}
	cases = append(cases,
		operatorCase{name: "nothing_waits", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[],"mailboxes":[{"session":"session-a","waiting":0,"waiting_is_least":false,"log_may_hold_more":false,"oldest":null,"withheld_newest":null,"passed_unseen":null}],"mailboxes_left_out":0,"at_host":[],"at_host_left_out":0,"refused_above_place":[],"refused_left_out":0,"gaps":[],"given_again":[],"late":0,"fanout":[]}`, want: []string{"waiting: 0", "oldest: none", "withheld_newest: none", "nothing holds it back", "given_again: none", "fanout: 0"}, calls: 1},
		operatorCase{name: "exact_waiting", args: reportArgs, report: strings.Replace(reportWith("host_busy"), `"waiting_is_least":true`, `"waiting_is_least":false`, 1), want: []string{"waiting: 2"}, absent: []string{"at least 2"}, calls: 1},
		operatorCase{name: "unread", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["record","mailboxes","old_copy"],"reasons":[]}`, first: "unread:", want: []string{"unread: record, mailboxes, old_copy", "mailboxes: unknown", "reasons: none known", "given_again: unknown"}, absent: []string{"waiting: 0", "nothing holds it back"}, calls: 1},
		operatorCase{name: "absent_is_unknown", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["record"],"reasons":[],"mailboxes":[{"session":"session-a"}]}`, want: []string{"waiting: unknown", "oldest: unknown", "withheld_newest: unknown"}, absent: []string{"waiting: 0", "oldest: none", "withheld_newest: none"}, calls: 1},
		operatorCase{name: "other_mailbox_identity", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"mailbox_id":"mailbox-new","unread":[],"reasons":[],"mailboxes":[{"session":"session-a","newest":17}]}`, want: []string{"waiting: unknown", "oldest: unknown"}, absent: []string{"waiting: 0", "oldest: none"}, calls: 1},
		operatorCase{name: "place_wrong_without_unread", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[{"code":"place_wrong","session":"session-a"}],"mailboxes":[{"session":"session-a","newest":17}]}`, want: []string{"waiting: unknown", "oldest: unknown", "place_wrong"}, absent: []string{"waiting: 0", "oldest: none"}, calls: 1},
		operatorCase{name: "own_mailbox_and_64_replaced", args: reportArgs, report: reportOfMailboxes(65), want: []string{"mailbox: session-64 ", "mailboxes_left_out: 3"}, calls: 1},
		operatorCase{name: "too_many_mailboxes", args: reportArgs, report: reportOfMailboxes(66), code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "replaced_chain_ends", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[{"code":"replaced"}]}`, want: []string{"chain leads nowhere", "mail stays here"}, calls: 1},
		operatorCase{name: "fanout_no_owner", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[{"code":"fanout_still"}]}`, want: []string{"no owner runs", "or it hangs"}, calls: 1},
		operatorCase{name: "away_without_since", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[{"code":"away"}]}`, want: []string{"stopped by itself", "more than an hour ago"}, calls: 1},
		operatorCase{name: "copy_log_before_restore", args: reportArgs, report: strings.Replace(reportWith("host_busy"), `"seq":48212,"log_seq":19205,"message_id"`, `"seq":48212,"log_seq":19205,"log_id":"log-before","message_id"`, 1), want: []string{"log_id: log-before"}, calls: 1},
		operatorCase{name: "gap_went_to", args: reportArgs, report: strings.Replace(reportWith("host_busy"), `"kind":"lost"`, `"kind":"went_to","to":"session-c"`, 1), want: []string{"kind: went_to", "to: session-c"}, calls: 1},
		operatorCase{name: "not_known_here", args: reportArgs, report: `{"status":"not_known_here"}`, want: []string{"not_known_here", "living session on the old path"}, absent: []string{"does not exist", "no session"}, calls: 1},
		operatorCase{name: "no_answer", args: reportArgs, silent: true, code: 3, want: []string{"does not answer"}, absent: []string{"waiting: 0", "nothing waits"}, calls: 1},
		operatorCase{name: "cut", args: reportArgs, report: "cut", code: 4, want: []string{"cut off"}, calls: 1},
		operatorCase{name: "later", args: reportArgs, report: `{"status":"report_v2"}`, code: 5, want: []string{"later version"}, calls: 1},
		operatorCase{name: "missing", args: reportArgs, report: `{"status":"report","session":"session-a"}`, code: 4, want: []string{"incomplete"}, calls: 1},
		operatorCase{name: "wrong_session", args: reportArgs, report: `{"status":"report","session":"session-b","at":1,"unread":[],"reasons":[]}`, code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "bad_field", args: reportArgs, report: `{"status":"report","session":"` + privateMessage + `","at":1,"unread":[],"reasons":[]}`, code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "bad_number", args: reportArgs, report: `{"status":"report","session":"session-a","at":9007199254740992,"unread":[],"reasons":[]}`, code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "null_given_again", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[],"given_again":null}`, code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "null_fanout", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[],"fanout":null}`, code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "wrong_request_id", args: reportArgs, report: "wrong_id", code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "unavailable", args: reportArgs, refusal: `{"code":"unavailable","retry_after_ms":1000}`, code: 1, want: []string{"unavailable", "retry_after_ms: 1000"}, calls: 1},
		operatorCase{name: "bad_request", args: reportArgs, refusal: `{"code":"bad_request"}`, code: 1, want: []string{"bad_request"}, calls: 1},
		operatorCase{name: "give_unavailable", args: giveArgs, refusal: `{"code":"unavailable","retry_after_ms":1000}`, code: 1, want: []string{"unavailable", "retry_after_ms: 1000", "Repeat the same request:", "--request-id"}, calls: 1},
		operatorCase{name: "give_cut_answer", args: giveArgs, give: "cut", code: 4, want: []string{"cut off", "request_id:", "Repeat the same request:", "--request-id", "Leaving --request-id out is a new wish"}, calls: 1},
		operatorCase{name: "give_invalid_answer", args: giveArgs, give: `{"status":"marked"}`, code: 4, want: []string{"invalid", "request_id:", "Repeat the same request:", "--request-id"}, calls: 1},
		operatorCase{name: "give_bad_request", args: giveArgs, refusal: `{"code":"bad_request"}`, code: 1, want: []string{"bad_request"}, absent: []string{"may have taken effect"}, calls: 1},
		operatorCase{name: "give_nothing", args: giveArgs, give: `{"status":"nothing"}`, want: []string{"nothing", "No handled copies", "This try marked nothing"}, calls: 1},
		operatorCase{name: "give_long_stretch", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: reportWith("away"), want: []string{"from: 48001", "to: 49000", "given_at:", "ends_open: false", "away", "next: 48002", "next start", "72 hours", "present rights"}, absent: []string{"1000 messages", "1000 copies", "1000 marked", "count: 1000"}, calls: 2},
		operatorCase{name: "ends_open", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":true}`, report: reportWith("host_busy"), want: []string{"ends_open: true", "unfinished earlier request was replaced"}, calls: 2},
		operatorCase{name: "give_replaced", args: giveArgs, give: `{"status":"replaced","by":"session-b"}`, code: 1, want: []string{"session-b", "This try marked nothing"}, calls: 1},
		operatorCase{name: "give_not_known", args: giveArgs, give: `{"status":"not_known_here"}`, code: 1, want: []string{"not_known_here", "living session on the old path", "This try marked nothing"}, calls: 1},
		operatorCase{name: "give_old_path", args: giveArgs, give: `{"status":"old_path"}`, code: 1, want: []string{"old_path", "This try marked nothing"}, calls: 1},
		operatorCase{name: "not_replaced", args: giveArgs, give: `{"status":"not_replaced"}`, code: 1, want: []string{"not_replaced", "This try marked nothing"}, calls: 1},
		operatorCase{name: "marked_report_cut", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: "cut", code: 4, want: []string{"from: 48001", "to: 49000", "present state is unknown", "the report after the mark", "cut off"}, absent: []string{"may have taken effect"}, calls: 2},
		operatorCase{name: "marked_report_silent", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, reportSilent: true, code: 3, want: []string{"from: 48001", "present state is unknown", "does not answer"}, calls: 2},
		operatorCase{name: "marked_report_unavailable", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: "unavailable", code: 1, want: []string{"from: 48001", "present state is unknown", "unavailable"}, calls: 2},
		operatorCase{name: "marked_presence_unread", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["presence"],"reasons":[]}`, want: []string{"from: 48001", "present state is unknown", "given_again: unknown"}, calls: 2},
		operatorCase{name: "marked_mark_unread", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["mark"],"reasons":[]}`, want: []string{"from: 48001", "present state is unknown"}, calls: 2},
		operatorCase{name: "marked_suspended", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: reportWith("suspended"), want: []string{"suspended", "next start", "72 hours"}, calls: 2},
		operatorCase{name: "mailbox", args: append(append([]string{}, giveArgs...), "--mailbox", "session-before"), mailbox: "session-before", give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: reportWith("host_busy"), want: []string{"from: 48001"}, calls: 2},
		operatorCase{name: "replacement_during_replay", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[{"code":"replaced","session":"session-before","by":"session-a"}],"given_again":[{"session":"session-before","since":1798416000000,"given_at":1798525800000,"next":32011,"to":33000}]}`, want: []string{"reason: replaced by: session-a session: session-before", "given_again: 1", "session: session-before", "next: 32011"}, calls: 1},
		operatorCase{name: "old_session_wakes", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[],"given_again":[]}`, want: []string{"given_again: none"}, absent: []string{"next:"}, calls: 1},
		operatorCase{name: "bad_stretch", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":49000,"to":48001,"ends_open":false}`, code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "give_lost_answer", args: giveArgs, silent: true, code: 3, want: []string{"does not answer", "may have taken effect", "request_id:", "Repeat the same request:", "--request-id", "Leaving --request-id out is a new wish"}, absent: []string{"given_again first", "new given_at", "show mail twice"}, calls: 1},
	)
	return cases
}

type readStandin struct {
	mu       sync.Mutex
	test     operatorCase
	requests []map[string]any
	messages []string
}

func (s *readStandin) answer(ctx context.Context, subject string, raw []byte) ([]byte, error) {
	var request map[string]any
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.requests = append(s.requests, request)
	tc := s.test
	s.mu.Unlock()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 15*time.Second {
		return nil, errors.New("request lacks fifteen-second bound")
	}
	if tc.silent || tc.reportSilent && subject == "envoy.catchup.v1.report.operator" {
		return nil, context.DeadlineExceeded
	}
	result := tc.report
	switch subject {
	case "envoy.catchup.v1.report.operator":
	case "envoy.catchup.v1.give_again.operator":
		result = tc.give
	case "envoy.catchup.v1.set_place.operator":
		result = tc.set
	default:
		return nil, errors.New("unexpected subject")
	}
	if result == "cut" {
		return []byte(`{"request_id":`), nil
	}
	id := request["request_id"]
	if result == "wrong_id" {
		id = "ffffffffffffffffffffffffffffffff"
		result = `{"status":"not_known_here"}`
	}
	refusal := tc.refusal
	if result == "unavailable" {
		refusal = `{"code":"unavailable","retry_after_ms":1000}`
	}
	var envelope map[string]any
	if refusal != "" {
		var value any
		if err := json.Unmarshal([]byte(refusal), &value); err != nil {
			return nil, err
		}
		envelope = map[string]any{"request_id": id, "refusal": value}
	} else {
		var value any
		if err := json.Unmarshal([]byte(result), &value); err != nil {
			return nil, err
		}
		envelope = map[string]any{"request_id": id, "result": value}
	}
	plantContent(envelope, s.messages[0])
	return json.Marshal(envelope)
}

func plantContent(value any, body string) {
	switch value := value.(type) {
	case map[string]any:
		for _, child := range value {
			plantContent(child, body)
		}
		value["text"] = body
		value["topic"] = privateTopic
		value["sender"] = privateSender
	case []any:
		for _, child := range value {
			plantContent(child, body)
		}
	}
}

func overStandin(request func(context.Context, string, []byte) ([]byte, error)) openHub {
	return func(sessionmail.Hub) (*sessionmail.Client, error) { return sessionmail.NewClient(request), nil }
}

func runCase(t *testing.T, tc operatorCase, open openHub) (string, string, int) {
	t.Helper()
	var out, errout bytes.Buffer
	args := append(append([]string{}, tc.args...), "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/token")
	code := run(context.Background(), args, open, &out, &errout)
	checkOutput(t, tc, code, out.String()+errout.String())
	if !strings.HasPrefix(out.String(), tc.first) {
		t.Errorf("%q must come first: %s", tc.first, out.String())
	}
	return out.String(), errout.String(), code
}

func checkOutput(t *testing.T, tc operatorCase, code int, output string) {
	t.Helper()
	if code != tc.code {
		t.Errorf("exit %d, want %d: %s", code, tc.code, output)
	}
	for _, want := range tc.want {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q: %s", want, output)
		}
	}
	for _, absent := range tc.absent {
		if strings.Contains(output, absent) {
			t.Errorf("unexpected %q: %s", absent, output)
		}
	}
}

//nolint:paralleltest // All cases capture the process log writers.
func TestCommandCasesAndNoContentEscapes(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldWriter)
	for _, tc := range operatorCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := &readStandin{test: tc, messages: []string{privateMessage}}
			out, errout, _ := runCase(t, tc, overStandin(s.answer))
			s.mu.Lock()
			defer s.mu.Unlock()
			if len(s.requests) != tc.calls {
				t.Errorf("%d service requests, want %d", len(s.requests), tc.calls)
			}
			for _, request := range s.requests {
				if request["session"] != "session-a" {
					t.Errorf("wrong session: %v", request)
				}
				if id, ok := request["request_id"].(string); !ok || len(id) != 32 {
					t.Error("invalid request id")
				}
				if since, ok := request["since"]; ok && since != float64(1798416000000) {
					t.Errorf("wrong since: %v", since)
				}
				for key := range request {
					switch key {
					case "request_id", "session", "since", "mailbox":
					default:
						t.Errorf("invented request field %s", key)
					}
				}
			}
			if mailbox, _ := s.requests[0]["mailbox"].(string); mailbox != tc.mailbox {
				t.Errorf("mailbox %q was sent, want %q", mailbox, tc.mailbox)
			}
			for _, content := range []string{privateMessage, privateTopic, privateSender} {
				if strings.Contains(out+errout+logs.String(), content) {
					t.Fatalf("message content escaped: %q", content)
				}
			}
		})
	}
}

func TestRetryKeepsPendingRequestIDAfterLostAnswerAndCompletion(t *testing.T) {
	t.Parallel()
	s := &readStandin{test: operatorCase{report: reportWith("suspended")}, messages: []string{privateMessage}}
	var lastID, retained string
	starts := 0
	loseFirst := true
	answer := func(ctx context.Context, subject string, raw []byte) ([]byte, error) {
		if subject == "envoy.catchup.v1.give_again.operator" {
			var request struct {
				ID string `json:"request_id"`
			}
			if err := json.Unmarshal(raw, &request); err != nil {
				return nil, err
			}
			if request.ID != lastID {
				starts++
				lastID = request.ID
				retained = fmt.Sprintf(`{"status":"marked","given_at":%d,"from":48001,"to":49000,"ends_open":%t}`, 1798525700000+starts*100000, starts > 1)
			}
			s.test.give = retained
		}
		response, err := s.answer(ctx, subject, raw)
		if loseFirst {
			loseFirst = false
			return nil, context.DeadlineExceeded
		}
		return response, err
	}
	open := overStandin(answer)
	args := append(append([]string{}, giveArgs...), "--mailbox", "session-before")
	_, pending, _ := runCase(t, operatorCase{args: args, code: 3, want: []string{"Repeat the same request:", "--request-id"}}, open)
	line := repeatLine(t, pending)
	retryArgs := repeatedArgs(t, line)
	original, _ := json.Marshal(s.requests[0])
	id := s.requests[0]["request_id"].(string)
	if starts != 1 || !strings.Contains(pending, "request_id: "+id) || !strings.Contains(line, "--request-id "+id+" ") {
		t.Fatalf("pending request or id wrong: starts=%d %s", starts, pending)
	}
	var firstOut, firstErr bytes.Buffer
	if code := run(context.Background(), retryArgs, open, &firstOut, &firstErr); code != 0 || starts != 1 || !strings.Contains(firstOut.String(), "given_at: 2026-12-29T06:30:00Z") {
		t.Fatalf("repeat exit %d starts=%d: %s %s", code, starts, firstOut.String(), firstErr.String())
	}
	retried, _ := json.Marshal(s.requests[1])
	if !bytes.Equal(original, retried) {
		t.Fatalf("repeat changed request: %s / %s", original, retried)
	}
	s.test.report = `{"status":"report","session":"session-a","at":1798525900000,"unread":[],"reasons":[],"given_again":[]}`
	var finishedOut, finishedErr bytes.Buffer
	if code := run(context.Background(), retryArgs, open, &finishedOut, &finishedErr); code != 0 || starts != 1 || !strings.Contains(finishedOut.String(), "given_at: 2026-12-29T06:30:00Z") || !strings.Contains(finishedOut.String(), "given_again: none") {
		t.Fatalf("completed repeat exit %d starts=%d: %s %s", code, starts, finishedOut.String(), finishedErr.String())
	}
	finished, _ := json.Marshal(s.requests[3])
	if !bytes.Equal(original, finished) {
		t.Fatalf("completed repeat changed request: %s / %s", original, finished)
	}
	runCase(t, operatorCase{args: args, want: []string{"given_at: 2026-12-29T06:31:40Z", "ends_open: true"}}, open)
	if starts != 2 || s.requests[5]["request_id"] == id {
		t.Fatal("a new wish reused the pending id")
	}
	var oldOut, oldErr bytes.Buffer
	if code := run(context.Background(), retryArgs, open, &oldOut, &oldErr); code != 0 || starts != 3 || !strings.Contains(oldOut.String(), "given_at: 2026-12-29T06:33:20Z") {
		t.Fatalf("old id after intervening wish exit %d starts=%d: %s %s", code, starts, oldOut.String(), oldErr.String())
	}
}

func TestTheRepeatCommandSendsTheSameRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ session, mailbox string }{{"session-a", "session-before"}, {"-h", ""}, {"-abc", "-m"}} {
		s := &readStandin{test: operatorCase{silent: true}, messages: []string{privateMessage}}
		args := []string{"session", "give-again", "--since", "2026-12-28T01:00:00.000123+01:00", "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/it's a token $(false)"}
		if tc.mailbox != "" {
			args = append(args, "--mailbox", tc.mailbox)
		}
		var out, errout bytes.Buffer
		if code := run(context.Background(), append(args, "--", tc.session), overStandin(s.answer), &out, &errout); code != 3 {
			t.Fatalf("exit %d: %s", code, errout.String())
		}
		retryArgs := repeatedArgs(t, repeatLine(t, errout.String()))
		if !slices.Contains(retryArgs, "/operator/it's a token $(false)") || !slices.Contains(retryArgs, "2026-12-28T00:00:00Z") {
			t.Errorf("retry altered arguments: %v", retryArgs)
		}
		if code := run(context.Background(), retryArgs, overStandin(s.answer), &out, &errout); code != 3 || len(s.requests) != 2 {
			t.Errorf("the repeat for session %q exits %d after %d requests: %s", tc.session, code, len(s.requests)-1, errout.String())
			continue
		}
		a, _ := json.Marshal(s.requests[0])
		b, _ := json.Marshal(s.requests[1])
		if !bytes.Equal(a, b) {
			t.Errorf("retry changed wire request: %s / %s", a, b)
		}
	}
}

func repeatLine(t *testing.T, output string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "envoy-admin ") {
			return line
		}
	}
	t.Fatalf("no repeat command: %s", output)
	return ""
}

func repeatedArgs(t *testing.T, line string) []string {
	t.Helper()
	raw, err := exec.Command("sh", "-c", `set -- `+strings.TrimPrefix(line, "envoy-admin ")+`; printf '%s\000' "$@"`).Output()
	if err != nil {
		t.Fatalf("repeat command cannot be run: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

func TestWrongInputNeverConnects(t *testing.T) {
	t.Parallel()
	full := func(replaced ...string) []string {
		return append(append(append([]string{}, giveArgs...), "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/token"), replaced...)
	}
	cases := [][]string{{}, {"session", "move", "session-a"}, {"session", "report"}, {"session", "report", "bad.session"}, {"session", "give-again", "session-a"}, giveArgs, full("--since", "invalid"), full("--mailbox", "bad.session"), full("--mailbox", ""), full("--token-file", ""), full("--below", "1")}
	for _, args := range [][]string{{"session", "set-place"}, {"session", "set-place", "bad.session"}, append(slices.Clone(placeArgs), "--since", "2026-12-28T00:00:00Z")} {
		cases = append(cases, append(args, "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/token"))
	}
	for _, servers := range []string{"", " ", " , ", "nats://user:password@127.0.0.1:4222", "https://hub.example.test", "hub.example.test:4222,http://hub.example.test", "nats://", "tls://:4222", "wss://hub.example.test?token=secret"} {
		cases = append(cases, full("--servers", servers))
	}
	for _, id := range []string{"", "abc", strings.Repeat("A", 32), strings.Repeat("g", 32), strings.Repeat("a", 31), strings.Repeat("a", 33), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"} {
		cases = append(cases, full("--request-id", id))
	}
	for _, args := range cases {
		called := false
		open := func(sessionmail.Hub) (*sessionmail.Client, error) {
			called = true
			return nil, errors.New("unexpected connect")
		}
		var out, errout bytes.Buffer
		code := run(context.Background(), args, open, &out, &errout)
		if code != 2 || called || errout.Len() == 0 {
			t.Errorf("args=%v code=%d connected=%t stderr=%s", args, code, called, errout.String())
		}
	}
}

func TestGiveAgainPrintsItsRequestIDBeforeItSends(t *testing.T) {
	t.Parallel()
	var out, errout bytes.Buffer
	var printed string
	var sent struct {
		ID string `json:"request_id"`
	}
	open := overStandin(func(_ context.Context, _ string, raw []byte) ([]byte, error) {
		printed = errout.String()
		return nil, errors.Join(json.Unmarshal(raw, &sent), context.DeadlineExceeded)
	})
	run(context.Background(), append(append([]string{}, giveArgs...), "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/token"), open, &out, &errout)
	if sent.ID == "" || printed != "request_id: "+sent.ID+"\n" {
		t.Fatalf("at the send of request %q the command had printed %q", sent.ID, printed)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func TestGiveAgainSendsNothingWhereItsRequestIDCannotBePrinted(t *testing.T) {
	t.Parallel()
	s := &readStandin{test: operatorCase{give: `{"status":"nothing"}`}, messages: []string{privateMessage}}
	var out bytes.Buffer
	code := run(context.Background(), append(append([]string{}, giveArgs...), "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/token"), overStandin(s.answer), &out, fullDisk{})
	if code != 1 || len(s.requests) != 0 || !strings.Contains(out.String(), "was not sent") {
		t.Fatalf("exit %d after %d requests: %s", code, len(s.requests), out.String())
	}
}

func TestAFailedRepeatKeepsItsRequestID(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	failing := func(err error) openHub {
		return overStandin(func(context.Context, string, []byte) ([]byte, error) { return nil, err })
	}
	for name, open := range map[string]openHub{
		"no connection": func(sessionmail.Hub) (*sessionmail.Client, error) { return nil, errors.New("connect: refused") },
		"not sent":      failing(&sessionmail.Failure{Kind: sessionmail.NotSent}),
		"denied":        failing(&sessionmail.Failure{Kind: sessionmail.Denied}),
	} {
		runCase(t, operatorCase{args: giveArgs, code: 1, absent: []string{"may have taken effect", "Repeat the same request:"}}, open)
		_, repeated, _ := runCase(t, operatorCase{args: append(append([]string{}, giveArgs...), "--request-id", id), code: 1, want: []string{"an earlier try with its id", "may have taken effect"}}, open)
		if !slices.Contains(repeatedArgs(t, repeatLine(t, repeated)), id) {
			t.Errorf("%s: the repeat lost its id: %s", name, repeated)
		}
	}
}

func TestSetPlaceSaysWhatBecameOfIt(t *testing.T) {
	t.Parallel()
	mayBeSet := []string{"The place may have been set", "same command again"}
	for _, tc := range []operatorCase{
		{name: "set", set: `{"status":"set","place":{"seq":48000,"log_seq":90176}}`, first: "set: session: session-a", want: []string{"place: 48000 log_seq: 90176", "comes again", "told once that mail may be missing"}},
		{name: "set to the start", set: `{"status":"set","place":{"seq":0,"log_seq":0}}`, want: []string{"place: 0 log_seq: 0"}},
		{name: "right", set: `{"status":"right","place":{"seq":48210,"log_seq":90177}}`, first: "right: session: session-a", want: []string{"place: 48210 log_seq: 90177", "this try wrote nothing", "A try before it can have set it", "use give-again"}},
		{name: "not_there", set: `{"status":"not_there"}`, code: 1, first: "not_there: session: session-a", want: []string{"has not ended by age", "This try wrote nothing", "loss-recovery procedure first"}, absent: []string{"place:"}},
		{name: "not_known_here", set: `{"status":"not_known_here"}`, code: 1, first: "not_known_here:", want: []string{"living session on the old path", "This try wrote nothing"}, absent: []string{"place:"}},
		{name: "set without a place", set: `{"status":"set"}`, code: 4, want: append([]string{"invalid"}, mayBeSet...)},
		{name: "right without a number of the log", set: `{"status":"right","place":{"seq":48210}}`, code: 4, want: append([]string{"invalid"}, mayBeSet...)},
		{name: "cut", set: "cut", code: 4, want: append([]string{"cut off"}, mayBeSet...)},
		{name: "later version", set: `{"status":"set_v2"}`, code: 5, want: append([]string{"later version"}, mayBeSet...)},
		{name: "unavailable", refusal: `{"code":"unavailable","retry_after_ms":1000}`, code: 1, want: append([]string{"retry_after_ms: 1000"}, mayBeSet...)},
		{name: "bad_request", refusal: `{"code":"bad_request"}`, code: 1, want: []string{"bad_request"}, absent: []string{"may have been set"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.args = placeArgs
			s := &readStandin{test: tc, messages: []string{privateMessage}}
			out, errout, _ := runCase(t, tc, overStandin(s.answer))
			if len(s.requests) != 1 || len(s.requests[0]) != 2 || s.requests[0]["session"] != "session-a" {
				t.Fatalf("the read service got %v", s.requests)
			}
			if id, _ := s.requests[0]["request_id"].(string); !sessionmail.ValidRequestID(id) {
				t.Errorf("request id %q", id)
			}
			for _, content := range []string{privateMessage, privateTopic, privateSender} {
				if strings.Contains(out+errout, content) {
					t.Errorf("message content escaped: %q", content)
				}
			}
		})
	}
}

func TestSetPlaceNeverClaimsAnUnansweredWrite(t *testing.T) {
	t.Parallel()
	claims := []string{"set: session:", "right: session:", "wrote nothing"}
	s := &readStandin{test: operatorCase{silent: true}, messages: []string{privateMessage}}
	runCase(t, operatorCase{args: placeArgs, code: 3, want: []string{"does not answer", "The place may have been set", "same command again"}, absent: claims}, overStandin(s.answer))
	for _, kind := range []sessionmail.FailureKind{sessionmail.NotSent, sessionmail.Denied} {
		failing := overStandin(func(context.Context, string, []byte) ([]byte, error) { return nil, &sessionmail.Failure{Kind: kind} })
		runCase(t, operatorCase{args: placeArgs, code: 1, absent: append([]string{"may have been set"}, claims...)}, failing)
	}
}

func operatorToken(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operator-token")
	if err := os.WriteFile(path, []byte("operator-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenDialsOnlyTheNamedServers(t *testing.T) {
	t.Parallel()
	tokenFile := operatorToken(t)
	for _, servers := range [][]string{nil, {""}, {"nats://"}, {"nats://127.0.0.1:1", "tls://:4222"}} {
		if _, err := sessionmail.Open(sessionmail.Hub{Servers: servers, TokenFile: tokenFile}); err == nil || !strings.Contains(err.Error(), "names no host") {
			t.Errorf("servers %q: %v", servers, err)
		}
	}
	listen := func() net.Listener {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		return listener
	}
	named, other := listen(), listen()
	go func() {
		conn, err := named.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprintf(conn, "INFO {\"server_id\":\"named\",\"version\":\"2.12.0\",\"max_payload\":1048576,\"connect_urls\":[%q]}\r\n-ERR 'Authorization Violation'\r\n", other.Addr())
		_, _ = io.Copy(io.Discard, conn)
	}()
	if _, err := sessionmail.Open(sessionmail.Hub{Servers: []string{"nats://" + named.Addr().String()}, TokenFile: tokenFile}); err == nil {
		t.Fatal("a refused sign-in opened a client")
	}
	own, err := net.Dial("tcp", other.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	first, err := other.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if first.RemoteAddr().String() != own.LocalAddr().String() {
		t.Fatal("the client dialed a server that only the hub named")
	}
}

func TestAgainstARealHub(t *testing.T) {
	t.Parallel()
	const calls, replies, nothing = `["envoy.catchup.v1.report.operator", "envoy.catchup.v1.give_again.operator", "envoy.catchup.v1.set_place.operator"]`, `["_INBOX_envoy._operator.catchup.>"]`, `["nothing"]`
	const lastSubject = "envoy.catchup.v1.last.operator"
	type rig struct {
		hub    *testnats.Server
		cancel context.CancelFunc
	}
	cancel := func(_ *testing.T, r rig) { r.cancel() }
	config := func(publish, subscribe string) string {
		return fmt.Sprintf(`authorization { users: [{user: "service", password: "operator-token", permissions: {publish: %s, subscribe: %s}}, {user: "responder", password: "responder-token"}] }`, cmp.Or(publish, calls), cmp.Or(subscribe, replies))
	}
	for _, tc := range []struct {
		name, publish, subscribe string
		othersRefuse             bool
		opened, received         func(*testing.T, rig)
		test                     operatorCase
	}{
		{name: "answer", test: operatorCase{args: reportArgs, report: reportWith("away"), want: []string{"reason: away"}, calls: 1}},
		{name: "answer after other servers refused the sign-in", othersRefuse: true, test: operatorCase{args: reportArgs, report: reportWith("away"), want: []string{"reason: away"}, calls: 1}},
		{name: "refusal", test: operatorCase{args: giveArgs, refusal: `{"code":"bad_request"}`, code: 1, want: []string{"bad_request"}, absent: []string{"may have taken effect"}, calls: 1}},
		{name: "report denied", publish: nothing, test: operatorCase{args: reportArgs, code: 1, want: []string{"the hub refused"}}},
		{name: "give-again denied", publish: nothing, test: operatorCase{args: giveArgs, code: 1, want: []string{"the hub refused"}, absent: []string{"may have taken effect"}}},
		{name: "set-place", test: operatorCase{args: placeArgs, set: `{"status":"set","place":{"seq":48000,"log_seq":90176}}`, want: []string{"set: session: session-a place: 48000"}, calls: 1}},
		{name: "set-place stopped while it waits", received: cancel, test: operatorCase{args: placeArgs, silent: true, code: 3, want: []string{"does not answer", "The place may have been set"}, calls: 1}},
		{name: "reply subscription denied", subscribe: nothing, test: operatorCase{args: giveArgs, code: 1, want: []string{"the hub refused"}, absent: []string{"may have taken effect"}}},
		{name: "stopped before the send", opened: cancel, test: operatorCase{args: giveArgs, code: 1, want: []string{"was not sent"}, absent: []string{"may have taken effect"}}},
		{name: "stopped while it waits", received: cancel, test: operatorCase{args: giveArgs, silent: true, code: 3, want: []string{"does not answer", "may have taken effect"}, calls: 1}},
		{name: "connection lost after the send", received: func(t *testing.T, r rig) { r.hub.Stop(t) }, test: operatorCase{args: giveArgs, silent: true, code: 3, want: []string{"does not answer", "may have taken effect"}, calls: 1}},
		{name: "reply right ended after the send", received: func(t *testing.T, r rig) {
			if err := r.hub.Reload(t, config(calls, nothing)); err != nil {
				t.Error(err)
			}
		}, test: operatorCase{args: giveArgs, silent: true, code: 3, want: []string{"does not answer", "may have taken effect", "Repeat the same request:"}, absent: []string{"the hub refused"}, calls: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hub, url := testnats.StartConfig(t, config(tc.publish, tc.subscribe), nil, false)
			responder, err := natsconn.Connect(url, nats.UserInfo("responder", "responder-token"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(responder.Close)
			s := &readStandin{test: tc.test, messages: []string{privateMessage}}
			received, last := make(chan struct{}, 1), make(chan struct{})
			if _, err := responder.Subscribe("envoy.catchup.v1.*.operator", func(m *nats.Msg) {
				if m.Subject == lastSubject {
					close(last)
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				answer, err := s.answer(ctx, m.Subject, m.Data)
				received <- struct{}{}
				if tc.test.silent {
					return
				}
				if err := errors.Join(err, m.Respond(answer)); err != nil {
					t.Error(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := responder.Flush(); err != nil {
				t.Fatal(err)
			}
			servers := url
			if tc.othersRefuse {
				_, refusing := testnats.StartConfig(t, `authorization { users: [{user: "service", password: "another-token"}] }`, nil, false)
				servers = strings.Repeat(refusing+",", 20) + url
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			open := func(h sessionmail.Hub) (*sessionmail.Client, error) {
				client, err := sessionmail.Open(h)
				if tc.opened != nil {
					tc.opened(t, rig{hub, cancel})
				}
				return client, err
			}
			var out, errout bytes.Buffer
			ended := make(chan int, 1)
			go func() {
				ended <- run(ctx, append(append([]string{}, tc.test.args...), "--servers", servers, "--token-file", operatorToken(t)), open, &out, &errout)
			}()
			if tc.received != nil {
				testwait.Receive(t, "the request at the read service", received)
				tc.received(t, rig{hub, cancel})
			}
			code := testwait.Receive(t, "the command's end", ended)
			checkOutput(t, tc.test, code, out.String()+errout.String())
			if tc.test.calls == 0 {
				if err := responder.Publish(lastSubject, nil); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the end of the requests", last)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if len(s.requests) != tc.test.calls {
				t.Errorf("the read service got %d requests, want %d", len(s.requests), tc.test.calls)
			}
		})
	}
}
