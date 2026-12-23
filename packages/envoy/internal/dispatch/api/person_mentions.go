package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type askMentionResponse struct {
	shapedAsk
	People []string `json:"people,omitempty"`
}

type issueMessageResponse struct {
	shapedMessage
	People []string `json:"people,omitempty"`
}

func bodyPersonMentions(body string, origins text.Origins) []string {
	if !strings.Contains(body, "dispatch://person/") {
		return nil
	}
	var parties commentParties
	readBodyParties(&parties, map[string]struct{}{}, pmdoc.ReadBodyReferences(body, origins))
	return parties.people
}

func mentionedPeople(out *[]string) func([]string, *string) error {
	return func(people []string, unknown *string) error {
		if err := personMentionRefusal(unknown); err != nil {
			return err
		}
		*out = people
		return nil
	}
}

func personMentionRefusal(unknown *string) error {
	if unknown != nil {
		return errorf(apicode.MentionInput, "person %q has not signed in", *unknown)
	}
	return nil
}

func queuePersonMentions(ledger *docs.Ledger, write inbox.MentionWrite, people, explicit []string, out *[]string) error {
	if len(people) == 0 {
		return nil
	}
	return ledger.Queue(func(b *store.WriteBatch) error {
		inbox.RecordMentions(b, write, people, explicit, mentionedPeople(out))
		return nil
	})
}
