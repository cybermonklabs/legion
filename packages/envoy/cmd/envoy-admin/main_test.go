package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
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
	"github.com/sjawhar/envoy/natsconn"
)

const privateMessage = "the message body is confidential 6e811ef5"
const privateTopic = "topics.must.not.be.printed.6e811ef5"
const privateSender = "sender-must-not-be-printed-6e811ef5"
const mailID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var reportArgs = []string{"session", "report", "session-a"}
var giveArgs = []string{"session", "give-again", "session-a", "--since", "2026-12-28T00:00:00Z"}

func reportWith(reason string) string {
	return fmt.Sprintf(`{"status":"report","session":"session-a","at":1798525800000,"mailbox_id":"mailbox-1","log_id":"log-1","unread":[],"reasons":[{"code":%q,"since":1798525100000,"by":"session-b","session":"session-before","change":8,"seq":48212,"log_seq":19205,"lag_ms":70100,"log_behind":9,"why":"loss_look","direct_mail":true}],"mailboxes":[{"session":"session-a","place":{"seq":48210,"log_seq":19200},"newest":48213,"waiting":2,"waiting_is_least":true,"log_may_hold_more":true,"oldest":{"seq":48212,"log_seq":19205,"first_at":1798524900000},"withheld_newest":48211,"passed_unseen":48209}],"mailboxes_left_out":3,"at_host":[{"session":"session-a","seq":48212,"log_seq":19205,"message_id":%q,"first_at":1798524900000},{"session":"session-before","seq":48213}],"at_host_left_out":4,"refused_above_place":[{"seq":48214,"notice":"0123456789abcdef0123456789abcdef"}],"gaps":[{"kind":"lost","session":"session-a","mailbox_id":"mailbox-1","since":1798524900000,"noted":false,"reason":"future_gap_reason"}],"given_again":[{"session":"session-a","since":1798416000000,"given_at":1798525800000,"next":48002,"to":48210},{"session":"session-before","since":1798416000000,"given_at":1798525700000,"next":32011,"to":33000}],"late":5,"fanout":[{"slice":3,"sessions":["session-a"],"passed":19205,"log_last":19210,"written_at":1798525799000,"lag_ms":400},{"slice":4,"sessions":["session-before"],"passed":19000,"log_last":19210,"written_at":1798525798000,"lag_ms":800}]}`, reason, mailID)
}

type operatorCase struct {
	name                  string
	args                  []string
	report, give, refusal string
	silent, reportSilent  bool
	code                  int
	want, absent          []string
	calls                 int
}

func operatorCases() []operatorCase {
	var cases []operatorCase
	for _, reason := range []string{"away", "suspended", "replaced", "old_path", "moving", "move_unknown", "no_list", "list_writing", "fanout_still", "fanout_behind", "session_behind", "newest_not_there", "right_unread", "copy_unread", "copy_too_young", "hidden_by_rights", "no_mail_program", "no_connection_end", "old_mail", "reader_silent", "host_busy", "own_mail_waits", "list_unchecked", "whole_list_wanted", "no_row", "gap_not_written", "newer_record", "look_open", "place_wrong", "build_refused", "store_settings", "future_reason"} {
		cases = append(cases, operatorCase{name: "reason_" + reason, args: reportArgs, report: reportWith(reason), want: []string{reason, "waiting: at least 2", "oldest:", "2026-12-29T", "at_host:", mailID, "session-before", "refused_above_place:", "withheld_newest: 48211", "passed_unseen: 48209", "fanout:", "Older refusals", "log_may_hold_more: true", "given_again: 2", "next: 48002", "next: 32011", "to: 33000", "slice: 3 sessions: session-a", "slice: 4 sessions: session-before", "log_behind: 9", "reason: future_gap_reason", "late: 5", "mailboxes_left_out: 3", "at_host_left_out: 4", "noted: false"}, calls: 1})
	}
	cases = append(cases,
		operatorCase{name: "nothing_waits", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[],"mailboxes":[{"session":"session-a","waiting":0,"waiting_is_least":false,"log_may_hold_more":false,"oldest":null,"withheld_newest":null,"passed_unseen":null}],"mailboxes_left_out":0,"at_host":[],"at_host_left_out":0,"refused_above_place":[],"gaps":[],"given_again":[],"late":0,"fanout":[]}`, want: []string{"waiting: 0", "oldest: none", "withheld_newest: none", "nothing holds it back", "given_again: none", "fanout: 0"}, calls: 1},
		operatorCase{name: "exact_waiting", args: reportArgs, report: strings.Replace(reportWith("host_busy"), `"waiting_is_least":true`, `"waiting_is_least":false`, 1), want: []string{"waiting: 2"}, absent: []string{"at least 2"}, calls: 1},
		operatorCase{name: "unread", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["record","mailboxes","old_copy"],"reasons":[]}`, want: []string{"unread: record, mailboxes, old_copy", "mailboxes: unknown", "reasons: none known", "given_again: unknown"}, absent: []string{"waiting: 0", "nothing holds it back"}, calls: 1},
		operatorCase{name: "absent_is_unknown", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["record"],"reasons":[],"mailboxes":[{"session":"session-a"}]}`, want: []string{"waiting: unknown", "oldest: unknown", "withheld_newest: unknown"}, absent: []string{"waiting: 0", "oldest: none", "withheld_newest: none"}, calls: 1},
		operatorCase{name: "other_mailbox_identity", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"mailbox_id":"mailbox-new","unread":[],"reasons":[],"mailboxes":[{"session":"session-a","newest":17}]}`, want: []string{"waiting: unknown", "oldest: unknown"}, absent: []string{"waiting: 0", "oldest: none"}, calls: 1},
		operatorCase{name: "place_wrong_without_unread", args: reportArgs, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":[],"reasons":[{"code":"place_wrong","session":"session-a"}],"mailboxes":[{"session":"session-a","newest":17}]}`, want: []string{"waiting: unknown", "oldest: unknown", "place_wrong"}, absent: []string{"waiting: 0", "oldest: none"}, calls: 1},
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
		operatorCase{name: "given_again_list", args: reportArgs, report: reportWith("host_busy"), want: []string{"given_again: 2", "next: 48002", "next: 32011", "to: 33000"}, calls: 1},
		operatorCase{name: "lists_cut_off", args: reportArgs, report: reportWith("host_busy"), want: []string{"mailboxes_left_out: 3", "at_host_left_out: 4"}, calls: 1},
		operatorCase{name: "log_may_hold_more", args: reportArgs, report: reportWith("host_busy"), want: []string{"Mail may remain in the log without a mailbox copy yet."}, absent: []string{"mail is missing"}, calls: 1},
		operatorCase{name: "wrong_request_id", args: reportArgs, report: "wrong_id", code: 4, want: []string{"invalid"}, calls: 1},
		operatorCase{name: "unavailable", args: reportArgs, refusal: `{"code":"unavailable","retry_after_ms":1000}`, code: 1, want: []string{"unavailable", "retry_after_ms: 1000"}, calls: 1},
		operatorCase{name: "bad_request", args: reportArgs, refusal: `{"code":"bad_request"}`, code: 1, want: []string{"bad_request"}, calls: 1},
		operatorCase{name: "give_unavailable", args: giveArgs, refusal: `{"code":"unavailable","retry_after_ms":1000}`, code: 1, want: []string{"unavailable", "retry_after_ms: 1000", "Repeat the same request:", "--request-id"}, calls: 1},
		operatorCase{name: "give_cut_answer", args: giveArgs, give: "cut", code: 4, want: []string{"cut off", "request_id:", "Repeat the same request:", "--request-id", "Leaving --request-id out is a new wish"}, calls: 1},
		operatorCase{name: "give_invalid_answer", args: giveArgs, give: `{"status":"marked"}`, code: 4, want: []string{"invalid", "request_id:", "Repeat the same request:", "--request-id"}, calls: 1},
		operatorCase{name: "give_bad_request", args: giveArgs, refusal: `{"code":"bad_request"}`, code: 1, want: []string{"bad_request"}, absent: []string{"may have taken effect"}, calls: 1},
		operatorCase{name: "give_nothing", args: giveArgs, give: `{"status":"nothing"}`, want: []string{"nothing", "No handled copies"}, calls: 1},
		operatorCase{name: "give_long_stretch", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: reportWith("away"), want: []string{"from: 48001", "to: 49000", "given_at:", "ends_open: false", "away", "next: 48002", "next start", "72 hours", "present rights"}, absent: []string{"1000 messages", "1000 copies", "1000 marked", "count: 1000"}, calls: 2},
		operatorCase{name: "ends_open", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":true}`, report: reportWith("host_busy"), want: []string{"ends_open: true", "unfinished earlier request was replaced"}, calls: 2},
		operatorCase{name: "give_replaced", args: giveArgs, give: `{"status":"replaced","by":"session-b"}`, code: 1, want: []string{"session-b", "Nothing was marked"}, calls: 1},
		operatorCase{name: "give_not_known", args: giveArgs, give: `{"status":"not_known_here"}`, code: 1, want: []string{"not_known_here", "living session on the old path"}, calls: 1},
		operatorCase{name: "give_old_path", args: giveArgs, give: `{"status":"old_path"}`, code: 1, want: []string{"old_path", "Nothing was marked"}, calls: 1},
		operatorCase{name: "not_replaced", args: giveArgs, give: `{"status":"not_replaced"}`, code: 1, want: []string{"not_replaced", "Nothing was marked"}, calls: 1},
		operatorCase{name: "marked_report_cut", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: "cut", code: 4, want: []string{"from: 48001", "to: 49000", "present state is unknown", "cut off"}, calls: 2},
		operatorCase{name: "marked_report_silent", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, reportSilent: true, code: 3, want: []string{"from: 48001", "present state is unknown", "does not answer"}, calls: 2},
		operatorCase{name: "marked_report_unavailable", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: "unavailable", code: 1, want: []string{"from: 48001", "present state is unknown", "unavailable"}, calls: 2},
		operatorCase{name: "marked_presence_unread", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["presence"],"reasons":[]}`, want: []string{"from: 48001", "present state is unknown", "given_again: unknown"}, calls: 2},
		operatorCase{name: "marked_mark_unread", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: `{"status":"report","session":"session-a","at":1798525800000,"unread":["mark"],"reasons":[]}`, want: []string{"from: 48001", "present state is unknown"}, calls: 2},
		operatorCase{name: "marked_suspended", args: giveArgs, give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: reportWith("suspended"), want: []string{"suspended", "next start", "72 hours"}, calls: 2},
		operatorCase{name: "mailbox", args: append(append([]string{}, giveArgs...), "--mailbox", "session-before"), give: `{"status":"marked","given_at":1798525800000,"from":48001,"to":49000,"ends_open":false}`, report: reportWith("host_busy"), want: []string{"from: 48001"}, calls: 2},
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
		return nil, sessionmail.ErrNoAnswer
	}
	result := tc.report
	if subject == "envoy.catchup.v1.give_again.operator" {
		result = tc.give
	} else if subject != "envoy.catchup.v1.report.operator" {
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

func runCase(t *testing.T, tc operatorCase, dial connectService) (string, string, int) {
	t.Helper()
	var out, errout bytes.Buffer
	args := append(append([]string{}, tc.args...), "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/token")
	code := run(context.Background(), args, dial, &out, &errout)
	output := out.String() + errout.String()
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
	if strings.HasPrefix(tc.name, "reason_") || tc.name == "unread" {
		if !strings.HasPrefix(out.String(), "unread:") {
			t.Error("unread must come first")
		}
	}
	return out.String(), errout.String(), code
}

//nolint:paralleltest // All cases capture the process log writers.
func TestCommandCasesAndNoContentEscapes(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldWriter)
	for _, transport := range []string{"standin", "nats"} {
		t.Run(transport, func(t *testing.T) {
			var nc *nats.Conn
			if transport == "nats" {
				_, url := testnats.Start(t)
				var err error
				nc, err = natsconn.Connect(url)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(nc.Close)
			}
			for _, tc := range operatorCases() {
				t.Run(tc.name, func(t *testing.T) {
					s := &readStandin{test: tc, messages: []string{privateMessage}}
					dial := func(context.Context, connection) (sessionmail.Service, func(), error) {
						return sessionmail.NewClient(s.answer), func() {}, nil
					}
					if nc != nil {
						responder, err := nc.Subscribe("envoy.catchup.v1.*.operator", func(message *nats.Msg) {
							if !strings.HasPrefix(message.Reply, "_INBOX_envoy._operator.catchup.") {
								t.Error("wrong reply prefix")
							}
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							answer, err := s.answer(ctx, message.Subject, message.Data)
							if err != nil {
								if errors.Is(err, sessionmail.ErrNoAnswer) {
									return
								}
								t.Error(err)
								return
							}
							if err := message.Respond(answer); err != nil {
								t.Error(err)
							}
						})
						if err != nil {
							t.Fatal(err)
						}
						defer responder.Unsubscribe()
						if err := nc.Flush(); err != nil {
							t.Fatal(err)
						}
						dial = func(context.Context, connection) (sessionmail.Service, func(), error) {
							return sessionmail.NewNATS(nc, nil), func() {}, nil
						}
					}
					if nc != nil && (tc.silent || tc.reportSilent) {
						underlying := dial
						dial = func(ctx context.Context, c connection) (sessionmail.Service, func(), error) {
							service, close, err := underlying(ctx, c)
							return deadlineService{service}, close, err
						}
					}
					out, errout, _ := runCase(t, tc, dial)
					if strings.HasPrefix(tc.name, "reason_") {
						for _, want := range []string{"by: session-b", "session: session-before", "change: 8", "seq: 48212", "log_seq: 19205", "lag_ms: 70100", "why: loss_look", "direct_mail: true", "log_id: log-1"} {
							if !strings.Contains(out, want) {
								t.Errorf("missing reason or inherited identity field %q: %s", want, out)
							}
						}
					}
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
					if tc.name == "mailbox" && s.requests[0]["mailbox"] != "session-before" {
						t.Error("mailbox not sent")
					}
					for _, content := range []string{privateMessage, privateTopic, privateSender} {
						if strings.Contains(out+errout+logs.String(), content) {
							t.Fatalf("message content escaped: %q", content)
						}
					}
				})
			}
		})
	}
}

type deadlineService struct{ sessionmail.Service }

func (s deadlineService) Report(ctx context.Context, id string) (sessionmail.Report, error) {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	return s.Service.Report(ctx, id)
}
func (s deadlineService) GiveAgain(ctx context.Context, r sessionmail.GiveRequest) (sessionmail.Given, error) {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	return s.Service.GiveAgain(ctx, r)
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
			return nil, sessionmail.ErrNoAnswer
		}
		return response, err
	}
	dial := func(context.Context, connection) (sessionmail.Service, func(), error) {
		return sessionmail.NewClient(answer), func() {}, nil
	}
	args := append(append([]string{}, giveArgs...), "--mailbox", "session-before")
	_, pending, _ := runCase(t, operatorCase{args: args, code: 3, want: []string{"Repeat the same request:", "--request-id"}}, dial)
	line := repeatLine(t, pending)
	retryArgs := repeatedArgs(t, line)
	original, _ := json.Marshal(s.requests[0])
	id := s.requests[0]["request_id"].(string)
	if starts != 1 || !strings.Contains(pending, "request_id: "+id) || !strings.Contains(line, "--request-id '"+id+"'") {
		t.Fatalf("pending request or id wrong: starts=%d %s", starts, pending)
	}
	var firstOut, firstErr bytes.Buffer
	if code := run(context.Background(), retryArgs, dial, &firstOut, &firstErr); code != 0 || starts != 1 || !strings.Contains(firstOut.String(), "given_at: 2026-12-29T06:30:00Z") {
		t.Fatalf("repeat exit %d starts=%d: %s %s", code, starts, firstOut.String(), firstErr.String())
	}
	retried, _ := json.Marshal(s.requests[1])
	if !bytes.Equal(original, retried) {
		t.Fatalf("repeat changed request: %s / %s", original, retried)
	}
	s.test.report = `{"status":"report","session":"session-a","at":1798525900000,"unread":[],"reasons":[],"given_again":[]}`
	var finishedOut, finishedErr bytes.Buffer
	if code := run(context.Background(), retryArgs, dial, &finishedOut, &finishedErr); code != 0 || starts != 1 || !strings.Contains(finishedOut.String(), "given_at: 2026-12-29T06:30:00Z") || !strings.Contains(finishedOut.String(), "given_again: none") {
		t.Fatalf("completed repeat exit %d starts=%d: %s %s", code, starts, finishedOut.String(), finishedErr.String())
	}
	finished, _ := json.Marshal(s.requests[3])
	if !bytes.Equal(original, finished) {
		t.Fatalf("completed repeat changed request: %s / %s", original, finished)
	}
	runCase(t, operatorCase{args: args, want: []string{"given_at: 2026-12-29T06:31:40Z", "ends_open: true"}}, dial)
	if starts != 2 || s.requests[5]["request_id"] == id {
		t.Fatal("a new wish reused the pending id")
	}
	var oldOut, oldErr bytes.Buffer
	if code := run(context.Background(), retryArgs, dial, &oldOut, &oldErr); code != 0 || starts != 3 || !strings.Contains(oldOut.String(), "given_at: 2026-12-29T06:33:20Z") {
		t.Fatalf("old id after intervening wish exit %d starts=%d: %s %s", code, starts, oldOut.String(), oldErr.String())
	}
}

func TestRetryLinePreservesArgumentsAndDoesNotRunShellText(t *testing.T) {
	t.Parallel()
	s := &readStandin{test: operatorCase{silent: true}, messages: []string{privateMessage}}
	dial := func(context.Context, connection) (sessionmail.Service, func(), error) {
		return sessionmail.NewClient(s.answer), func() {}, nil
	}
	args := []string{"session", "give-again", "session-a", "--since", "2026-12-28T01:00:00.000123+01:00", "--mailbox", "session-before", "--servers", "nats://127.0.0.1:4222", "--token-file", "/operator/it's a token $(false)"}
	var out, errout bytes.Buffer
	if code := run(context.Background(), args, dial, &out, &errout); code != 3 {
		t.Fatalf("exit %d: %s", code, errout.String())
	}
	retryArgs := repeatedArgs(t, repeatLine(t, errout.String()))
	if !slices.Contains(retryArgs, "/operator/it's a token $(false)") || !slices.Contains(retryArgs, "2026-12-28T00:00:00Z") {
		t.Fatalf("retry altered arguments: %v", retryArgs)
	}
	var againOut, againErr bytes.Buffer
	run(context.Background(), retryArgs, dial, &againOut, &againErr)
	a, _ := json.Marshal(s.requests[0])
	b, _ := json.Marshal(s.requests[1])
	if !bytes.Equal(a, b) {
		t.Fatalf("retry changed wire request: %s / %s", a, b)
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
	cases := [][]string{{}, {"session", "move", "session-a"}, {"session", "report"}, {"session", "report", "bad.session"}, {"session", "give-again", "session-a"}, {"session", "give-again", "session-a", "--since", "invalid"}, {"session", "give-again", "session-a", "--since", "2026-12-28T00:00:00Z", "--mailbox", "bad.session"}, {"session", "give-again", "session-a", "--below", "1"}}
	cases = append(cases, append(append([]string{}, giveArgs...), "--servers", "nats://user:password@127.0.0.1:4222", "--token-file", "/operator/token"))
	for _, id := range []string{"", "abc", strings.Repeat("A", 32), strings.Repeat("g", 32), strings.Repeat("a", 31), strings.Repeat("a", 33), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"} {
		cases = append(cases, append(append([]string{}, giveArgs...), "--request-id", id))
	}
	for _, args := range cases {
		called := false
		dial := func(context.Context, connection) (sessionmail.Service, func(), error) {
			called = true
			return nil, nil, errors.New("unexpected connect")
		}
		var out, errout bytes.Buffer
		code := run(context.Background(), args, dial, &out, &errout)
		if code != 2 || called || errout.Len() == 0 {
			t.Fatalf("args=%v code=%d connected=%t stderr=%s", args, code, called, errout.String())
		}
	}
}

func TestRealOperatorConnectionAndDeniedLogin(t *testing.T) {
	t.Parallel()
	for _, allowed := range []bool{true, false} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			subjects := `["envoy.catchup.v1.report.operator", "envoy.catchup.v1.give_again.operator"]`
			if !allowed {
				subjects = `["nothing"]`
			}
			config := fmt.Sprintf(`authorization { users: [{user: "service", password: "operator-token", permissions: {publish: %s, subscribe: ["_INBOX_envoy._operator.catchup.>"]}}, {user: "responder", password: "responder-token"}] }`, subjects)
			_, url := testnats.StartConfig(t, config, nil, false)
			responder, err := natsconn.Connect(url, nats.UserInfo("responder", "responder-token"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(responder.Close)
			s := &readStandin{test: operatorCase{report: reportWith("away")}, messages: []string{privateMessage}}
			_, err = responder.Subscribe("envoy.catchup.v1.*.operator", func(m *nats.Msg) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				answer, err := s.answer(ctx, m.Subject, m.Data)
				if err != nil {
					t.Error(err)
					return
				}
				if err := m.Respond(answer); err != nil {
					t.Error(err)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := responder.Flush(); err != nil {
				t.Fatal(err)
			}
			tokenFile := filepath.Join(t.TempDir(), "operator-token")
			if err := os.WriteFile(tokenFile, []byte("operator-token\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var out, errout bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			code := run(ctx, append(append([]string{}, reportArgs...), "--servers", url, "--token-file", tokenFile), connect, &out, &errout)
			if allowed {
				if code != 0 || !strings.Contains(out.String(), "away") {
					t.Fatalf("code=%d out=%s stderr=%s", code, out.String(), errout.String())
				}
			} else if code != 1 || !strings.Contains(errout.String(), "refused") {
				t.Fatalf("code=%d stderr=%s", code, errout.String())
			}
		})
	}
}
