//go:build natslive

package catchup_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func flaggedChallenge(t *testing.T, c *contextClient, reason string) listenerwire.CatchupTailChallenge {
	t.Helper()
	for _, flag := range []*bool{nil, new(false)} {
		unflagged := requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: flag})
		tailChallenge(t, "the unflagged challenge", reason, unflagged)
		if unflagged.Challenge.RegistrationSet != nil || unflagged.Challenge.SessionTransfer != "" || unflagged.Challenge.Transfer != nil || unflagged.Challenge.Accepted != nil || unflagged.Challenge.TransferTopics != nil {
			t.Errorf("the unflagged challenge answered transfer metadata: %+v", unflagged.Challenge)
		}
	}
	answer := requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})
	tailChallenge(t, "the flagged challenge", reason, answer)
	if answer.Challenge.RegistrationSet == nil || !*answer.Challenge.RegistrationSet {
		t.Fatalf("the flagged challenge did not echo registration_set: %+v", answer.Challenge)
	}
	return *answer.Challenge
}

func transferKeyTopics(t *testing.T) []string {
	t.Helper()
	topics := topicDigests(t, transferFollowed)
	slices.Sort(topics)
	return topics
}

func TestAFlaggedRetiredChallengeAnswersItsActivatingDescriptor(t *testing.T) {
	s := activateDistinctSet(t)
	s.c.retired()
	got := flaggedChallenge(t, s.c, native.ContextChallengeRetired)
	if got.SessionTransfer != s.result.Transfer.ID || !reflect.DeepEqual(got.Transfer, s.result.Transfer) || !slices.Equal(got.Accepted, s.result.Accepted) || got.TransferTopics != nil {
		t.Errorf("the retired activating descriptor answered %+v, want session_transfer, transfer and accepted alone", got)
	}
}

func TestAFlaggedChallengeAnswersTheMatchingTransferKeyTopicsWithoutADescriptorSet(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason string
		end    func(t *testing.T, s transferredSet) *contextClient
	}{
		{"an ordinary retired descriptor", native.ContextChallengeRetired, func(t *testing.T, s transferredSet) *contextClient {
			c := s.g.r.contextOf(1, rigSession, 1)
			c.registered(betaTopic)
			c.retired()
			return c
		}},
		{"a lost head", native.ContextChallengeUnknown, func(t *testing.T, s transferredSet) *contextClient {
			markedLost(t, s.g.r, s.c, listenerwire.CatchupLostKept)
			return s.c
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := activateDistinctSet(t)
			c := row.end(t, s)
			got := flaggedChallenge(t, c, row.reason)
			if got.SessionTransfer != s.result.Transfer.ID || got.Transfer != nil || got.Accepted != nil || !slices.Equal(got.TransferTopics, transferKeyTopics(t)) {
				t.Errorf("the challenge answered %+v, want session_transfer and the matching key's sorted topics alone", got)
			}
		})
	}
}

func TestAFlaggedChallengeOmitsTransferTopicsWhenTheKeyNamesAnotherTransfer(t *testing.T) {
	s := activateDistinctSet(t)
	markedLost(t, s.g.r, s.c, listenerwire.CatchupLostKept)
	s.g.put(s.g.key(native.TransferOpen, id.New(), ""))
	got := flaggedChallenge(t, s.c, native.ContextChallengeUnknown)
	if got.SessionTransfer != s.result.Transfer.ID || got.Transfer != nil || got.Accepted != nil || got.TransferTopics != nil {
		t.Errorf("the challenge under another transfer key answered %+v, want session_transfer alone", got)
	}
}
