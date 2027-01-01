package bus

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestACopyLosesItsOriginOnlyWhereThatHeaderAloneIsTooLarge(t *testing.T) {
	t.Parallel()
	const maxPayload = 4096
	short, long := "ACME.fit", "ACME."+strings.Repeat("r", 400)
	roleSubject := func(role string) string { return contracts.RoleTopicPrefix + role }
	named := func(role string) contracts.Envelope {
		return contracts.Envelope{Topic: roleSubject(role), Role: role}
	}
	msgID := "fit-" + strings.Repeat("i", 40)
	without := int64(MessageBytes(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: {msgID}}}))
	stored := func(origin string) int64 {
		return maxPayload - without - int64(len(native.HeaderOriginSubject+": "+origin+"\r\n"))
	}
	keyed := int64(len(KeptKeyedHeader + ": true\r\n"))
	const coordinates = "1 1 0 0"
	const claimed = "_.legion-acme-acme-5-tester"
	marked := func(topic, mark string) contracts.Envelope { return contracts.Envelope{Topic: topic, Role: mark} }
	agentSubject := contracts.AgentSubject("ACME", "ses_"+strings.Repeat("s", 400))
	const mergeState = native.GithubMergeStatePrefix + "ses_fit_previous._._.7"
	const keeps, loses, refuses, fails = "keeps its origin", "loses its origin", "is refused for its origin", "is too large either way"
	long200 := strings.Repeat("r", 200)
	github, slack := contracts.GithubTopicPrefix+"acme.widgets.pr."+long200, "notifications.slack.t1.c1."+long200
	team, meeting := "notifications.team."+long200, contracts.GhostWisprTopicPrefix+long200+".ready"
	githubOfNone := contracts.GithubTopicPrefix + "_._.push." + long200
	onAgent := marked(contracts.LegacyAgentSubject("ses_fit"), "")
	instruction, err := native.AgentInputSubject("acme", "ses_fit_previous", native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, origin string
		item         contracts.Envelope
		data         int64
		want         string
	}{
		{"a copy with room for its keyed mark", roleSubject(long), named(long), stored(roleSubject(long)) - keyed, keeps},
		{"a copy at its limit", roleSubject(long), named(long), stored(roleSubject(long)), keeps},
		{"a copy one byte past it", roleSubject(long), named(long), stored(roleSubject(long)) + 1, loses},
		{"a copy at the limit with no origin", roleSubject(long), named(long), maxPayload - without, loses},
		{"a copy one byte past every limit", roleSubject(long), named(long), maxPayload - without + 1, fails},
		{"a copy with a short origin, whose relay frame alone is too large", roleSubject(short), named(short), stored(roleSubject(short)), keeps},
		{"a copy whose origin alone names its project, at its limit", roleSubject(long), named("fit"), stored(roleSubject(long)), keeps},
		{"a copy whose origin alone names its project", roleSubject(long), named("fit"), stored(roleSubject(long)) + 1, refuses},
		{"a copy whose origin's role claim alone names its project", roleSubject(claimed), named("fit"), stored(roleSubject(claimed)) + 1, refuses},
		{"a copy whose origin is a merge-state form of no repository, which the edge rule reads from the payload", mergeState, marked(contracts.LegacyAgentSubject("ses_fit"), ""), stored(mergeState) + 1, refuses},
		{"a copy whose topic is the merge-state form of its origin", mergeState, marked(mergeState, ""), stored(mergeState) + 1, refuses},
		{"a copy whose role mark names its project", roleSubject(long), marked(roleSubject("fit"), short), stored(roleSubject(long)) + 1, loses},
		{"a copy whose role mark has a dot too many, so no reader finds its project there", roleSubject(long), marked(roleSubject("fit"), "ACME.fit.x"), stored(roleSubject(long)) + 1, refuses},
		{"a copy whose role topic has a dot too many", roleSubject(long), marked(roleSubject("ACME.fit.x"), ""), stored(roleSubject(long)) + 1, refuses},
		{"a copy whose agent topic names its project, which the private-project rule does not read", agentSubject, marked(agentSubject, "fit"), stored(agentSubject) + 1, refuses},
		{"a copy whose origin alone shows that it is GitHub's", githubOfNone, onAgent, stored(githubOfNone) + 1, refuses},
		{"a copy whose topic shows that it is GitHub's too", github, marked(contracts.GithubTopicPrefix+"acme.widgets.push", ""), stored(github) + 1, loses},
		{"a copy of GitHub's whose topic is a Slack channel's", githubOfNone, marked(slack, ""), stored(githubOfNone) + 1, refuses},
		{"a copy whose origin alone shows that it is a Slack channel's", slack, onAgent, stored(slack) + 1, refuses},
		{"a copy whose origin alone shows that it is a team's", team, onAgent, stored(team) + 1, refuses},
		{"a copy whose origin alone shows that it is a meeting's", meeting, onAgent, stored(meeting) + 1, refuses},
		{"a copy of a Slack channel's whose topic is a team's", slack, marked(team, ""), stored(slack) + 1, refuses},
		{"a copy of a team's whose topic is a meeting's, which a reader judges alike", team, marked(meeting, ""), stored(team) + 1, loses},
		{"a copy of the daemon's input to a session, whose topic says so too", instruction, marked(instruction, ""), stored(instruction) + 1, refuses},
	} {
		judge := func(t *testing.T, header nats.Header) nats.Header {
			t.Helper()
			data := row.data
			if kept := header.Get(keptIdentityHeader); kept != "" {
				data -= int64(len(keptIdentityHeader + ": " + kept + "\r\n"))
			}
			fitted, dropped, err := fitHeader(data, header, row.item, maxPayload, false)
			var refused *OriginTooLargeError
			got := keeps
			switch {
			case errors.As(err, &refused):
				got = refuses
			case err != nil:
				got = fails
			case fitted.Get(native.HeaderOriginSubject) == "":
				got = loses
			}
			if got != row.want {
				t.Errorf("a copy of %d bytes with origin %s %s (%v), want one that %s", row.data, row.origin, got, err, row.want)
			}
			if dropped != (got == loses) {
				t.Errorf("a copy that %s is reported as sent without its origin: %t", got, dropped)
			}
			if fitted.Get(nats.MsgIdHdr) != msgID || header.Get(native.HeaderOriginSubject) != row.origin {
				t.Errorf("the copy is stored under id %q and its caller's header now names %q, want %q and %q", fitted.Get(nats.MsgIdHdr), header.Get(native.HeaderOriginSubject), msgID, row.origin)
			}
			if got, want := fitted.Get(keptIdentityHeader), header.Get(keptIdentityHeader); got != want {
				t.Errorf("the copy goes out with the coordinates %q, want %q", got, want)
			}
			if (got == refuses || got == fails) && !errors.Is(err, ErrTooLarge) {
				t.Errorf("the refusal %v is no ErrTooLarge", err)
			}
			if tooLarge, _ := errors.AsType[*MessageTooLargeError](err); got == fails && tooLarge.Size != row.data+without {
				t.Errorf("the refusal gives %d bytes, want the %d of the copy with no origin, which is what has to fit", tooLarge.Size, row.data+without)
			}
			return fitted
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			judge(t, nats.Header{nats.MsgIdHdr: {msgID}, native.HeaderOriginSubject: {row.origin}})
		})
		for name, kept := range map[string]string{"marked as keyed": "", "marked as keyed, with its coordinates": coordinates} {
			t.Run(row.name+", "+name, func(t *testing.T) {
				t.Parallel()
				header := nats.Header{nats.MsgIdHdr: {msgID}, native.HeaderOriginSubject: {row.origin}, KeptKeyedHeader: {"true"}}
				if kept != "" {
					header.Set(keptIdentityHeader, kept)
				}
				fitted := judge(t, header)
				if carries, fits := fitted.Get(KeptKeyedHeader) != "", row.data+keyed <= stored(row.origin); carries != fits || header.Get(KeptKeyedHeader) == "" {
					t.Errorf("the copy carries its mark: %t, want %t, and its caller's header %q", carries, fits, header.Get(KeptKeyedHeader))
				}
			})
		}
	}
}

func TestKeptIdentityOverflowDoesNotHideAnOversizedBody(t *testing.T) {
	t.Parallel()
	const limit = int64(4096)
	header := nats.Header{nats.MsgIdHdr: {"stored-copy"}, keptIdentityHeader: {"1 1 0 0"}}
	without := nats.Header{nats.MsgIdHdr: {"stored-copy"}}
	for _, row := range []struct {
		name     string
		data     int64
		metadata bool
	}{
		{"identity alone exceeds the limit", limit - int64(MessageBytes(&nats.Msg{Header: header})) + 1, true},
		{"body exceeds the limit without identity", limit - int64(MessageBytes(&nats.Msg{Header: without})) + 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fitted, dropped, err := fitHeader(row.data, header, contracts.Envelope{}, limit, false)
			var metadata *KeptMetadataTooLargeError
			if !errors.Is(err, ErrTooLarge) || errors.As(err, &metadata) != row.metadata || dropped {
				t.Fatalf("copy refusal = %v, dropped %t; want metadata-only %t", err, dropped, row.metadata)
			}
			if fitted.Get(keptIdentityHeader) != header.Get(keptIdentityHeader) {
				t.Fatal("required kept identity was removed")
			}
		})
	}
}

func TestRequiredKeptIdentityCountsThePhysicalHeaderBlockLimit(t *testing.T) {
	t.Parallel()
	const payloadLimit = int64(1 << 20)
	for _, over := range []int{0, 1} {
		header := nats.Header{nats.MsgIdHdr: {"opaque"}, keptIdentityHeader: {"1 1 1 0 a"}}
		base := MessageBytes(&nats.Msg{Header: header})
		header.Set(keptIdentityHeader, "1 1 1 0 "+strings.Repeat("a", 65_535-base+1+over))
		err := copyPayloadTooLarge(10, header, payloadLimit)
		var metadata *KeptMetadataTooLargeError
		if (err != nil) != (over == 1) || errors.As(err, &metadata) != (over == 1) {
			t.Fatalf("%d bytes beyond the header boundary: %v", over, err)
		}
		if over == 1 && (!errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "65536")) {
			t.Fatalf("header overflow lost typed refusal or actual byte count: %v", err)
		}
	}
}

func TestPublisherOriginSurvivesTheEnabledSourceRule(t *testing.T) {
	t.Parallel()
	const limit = 4096
	const origin = "envoy.roles.v1.send.dispatch.caller"
	header := nats.Header{nats.MsgIdHdr: {"source-rule-fit"}, native.HeaderOriginSubject: {origin}}
	data := int64(limit - MessageBytes(&nats.Msg{Header: header}) + 1)
	for _, on := range []bool{false, true} {
		for _, source := range []string{"agent", "dispatch", "github", "envoy"} {
			t.Run(source+map[bool]string{false: "-off", true: "-on"}[on], func(t *testing.T) {
				t.Parallel()
				item := contracts.Envelope{Topic: "notifications.role.fit", Source: source}
				fitted, dropped, err := fitHeader(data, header, item, limit, on)
				wantRefusal := on && source != "agent"
				if got := errors.Is(err, ErrTooLarge); got != wantRefusal {
					t.Fatalf("rule %t source %s: %v, want too-large refusal %t", on, source, err, wantRefusal)
				}
				if dropped == wantRefusal || fitted.Get(native.HeaderOriginSubject) == "" && wantRefusal {
					t.Errorf("rule %t source %s dropped %t, origin %q", on, source, dropped, fitted.Get(native.HeaderOriginSubject))
				}
				if header.Get(native.HeaderOriginSubject) != origin {
					t.Error("fitting changed the caller's header")
				}
			})
		}
	}
}
