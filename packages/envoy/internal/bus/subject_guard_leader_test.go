package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type leaderAnswers struct {
	infos []string
	get   string
	asked int
	sent  []string
}

func (l *leaderAnswers) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	l.sent = append(l.sent, subject)
	if !strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
		return &nats.Msg{Subject: subject, Data: []byte(l.get)}, nil
	}
	answer := l.infos[min(l.asked, len(l.infos)-1)]
	l.asked++
	return &nats.Msg{Subject: subject, Data: []byte(answer)}, nil
}

func TestExpectEmptyGuardRefusesALeaderlessAnswer(t *testing.T) {
	t.Parallel()
	const stream, subject = "GUARD_LEADER_RULE", "guard.leader.k1"
	const (
		info = "$JS.API.STREAM.INFO." + stream
		get  = "$JS.API.STREAM.MSG.GET." + stream

		config    = `"config":{"name":"GUARD_LEADER_RULE","subjects":["guard.leader.k1"],"num_replicas":3}`
		listed    = `"state":{"messages":1,"last_seq":1,"num_subjects":1,"subjects":{"guard.leader.k1":1}}`
		notListed = `"state":{"messages":0,"last_seq":0}`

		leaderListing = `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":1,` + config + `,` + listed +
			`,"cluster":{"name":"envoy-test","raft_group":"S-R3F-guard","leader":"n1","leader_since":"2026-12-24T00:00:00Z","replicas":[{"name":"n2","current":true},{"name":"n3","current":true}]}}`
		leaderless = `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,` + config + `,` + notListed +
			`,"cluster":{"name":"envoy-test","raft_group":"S-R3F-guard","replicas":[{"name":"n1","current":false},{"name":"n2","current":false},{"name":"n3","current":false}]}}`
		preferredMember = `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,` + config + `,` + notListed +
			`,"cluster":{"name":"envoy-test","raft_group":"S-R3F-guard","leader":"n1","replicas":[{"name":"n1","current":true},{"name":"n3","current":false}]}}`
		noNode = `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,` + config + `,` + notListed +
			`,"cluster":{"name":"envoy-test","leader":"n2"}}`
		noMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`
	)
	stored, err := json.Marshal(map[string]any{"type": "io.nats.jetstream.api.v1.stream_msg_get_response", "message": map[string]any{"subject": subject, "seq": 1, "data": []byte("v1")}})
	if err != nil {
		t.Fatalf("encode k1's stored message: %v", err)
	}
	for _, arm := range []struct {
		name  string
		infos []string
		get   string
		sent  []string
	}{
		{"leaderless", []string{leaderless}, string(stored), []string{info, info, info, info}},
		{"re-ask", []string{leaderListing, leaderless}, noMessage, []string{info, get, info, info}},
		{"preferred-member", []string{preferredMember}, string(stored), []string{info, info, info, info}},
		{"no-node", []string{noNode}, string(stored), []string{info, info, info, info}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			for _, ask := range []struct {
				name string
				run  func(api JetStreamAPI, wrote *int) error
			}{
				{"create", func(api JetStreamAPI, wrote *int) error {
					_, err := CreateIfAbsent(testwait.Context(t), api, stream, subject, guardWriter, func(context.Context, uint64) (struct{}, error) {
						*wrote++
						return struct{}{}, nil
					})
					return err
				}},
				{"create keeping its read", func(api JetStreamAPI, wrote *int) error {
					_, err := CreateIfAbsentKeepingRead(testwait.Context(t), api, stream, subject, guardWriter, func(context.Context) (struct{}, error) {
						*wrote++
						return struct{}{}, nil
					})
					return err
				}},
				{"read", func(api JetStreamAPI, _ *int) error {
					read, err := ReadSubject(testwait.Context(t), api, stream, subject, guardWriter)
					if err == nil {
						return fmt.Errorf("read k1 as %+v", read)
					}
					return err
				}},
			} {
				registry := metrics.New()
				answers := &leaderAnswers{infos: arm.infos, get: arm.get}
				api := JetStreamAPI{Requests: answers, Unreadable: RegisterUnreadableSubjects(registry)}
				api.RegisterUnreadableSeries(stream, guardWriter)
				wrote := 0
				err := ask.run(api, &wrote)
				if wrote > 0 {
					t.Errorf("%s: the guard let the write through (answer: %v)", ask.name, err)
				}
				if !errors.Is(err, ErrNoLeaderAnswer) || errors.Is(err, ErrUnreadableSubject) || errors.Is(err, ErrSubjectExists) || errors.Is(err, ErrChangedSinceRead) || IsCASConflict(err) {
					t.Errorf("%s answered %v, want ErrNoLeaderAnswer alone", ask.name, err)
				}
				if !slices.Equal(answers.sent, arm.sent) {
					t.Errorf("%s sent %v, want %v", ask.name, answers.sent, arm.sent)
				}
				if got := unreadableCount(t, registry, stream, guardWriter); got != 0 {
					t.Errorf("%s left envoy_unreadable_subject_total{stream=%q,writer=%q} at %d, want 0", ask.name, stream, guardWriter, got)
				}
			}
		})
	}
}

// TestExpectEmptyGuardRefusesAListThatDiffersFromItsCount: such a list does not show that the asked subject holds nothing.
// Control: drop the comparison with the count from subjectReads.listed.
func TestExpectEmptyGuardRefusesAListThatDiffersFromItsCount(t *testing.T) {
	t.Parallel()
	const stream, subject = "KV_miscounted", "$KV.miscounted.key"
	for _, row := range []struct{ name, info string }{
		{"shorter", `{"total":1,"state":{"messages":1},"cluster":{"leader":"n1"}}`},
		{"longer", `{"total":0,"state":{"messages":1,"subjects":{"$KV.miscounted.other":1}},"cluster":{"leader":"n1"}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requests := &scriptedRequests{answers: []string{row.info}}
			wrote := false
			_, err := CreateIfAbsent(testwait.Context(t), JetStreamAPI{Requests: requests}, stream, subject, guardWriter,
				func(context.Context, uint64) (struct{}, error) {
					wrote = true
					return struct{}{}, nil
				})
			if wrote || !errors.Is(err, ErrIncompleteKeyList) {
				t.Fatalf("the guard let the write through: %t, and answered %v; want no write and ErrIncompleteKeyList", wrote, err)
			}
		})
	}
}
