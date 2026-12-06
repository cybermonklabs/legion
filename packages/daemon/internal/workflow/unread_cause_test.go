package workflow

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The moments and the texts the tests of an unread read's cause use: the entry into verifying, a
// read after it, the merge commit, and a far side's texts that hold a new line and a quote, as a
// failed read's error and Dispatch's words of a check can.
var (
	unreadEntered = time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	unreadReadAt  = unreadEntered.Add(time.Minute)
)

const (
	unreadMerge   = "6666666666666666666666666666666666666666"
	unreadFailure = "read the results of LEGION-208: 502 Bad Gateway\n<html>\"upstream\" closed</html>"
	unreadSaidOne = "not_merged\nthe pull request \"#42\" has no merge commit"
	unreadSaidTwo = "no_subject"
)

// unreadOfView is why the read of an issue merged at unreadMerge does not count, as the stored wait
// keeps it (unreadCause): read is the newest read, answer its answer where it decodes.
func unreadOfView(read *record.CheckRead, answer *record.CheckReadAnswer) record.WaitUnread {
	issue := record.Issue{Key: "LEGION-208", Merge: record.Merge{SHA: unreadMerge}}
	return unreadCause(issue, closeView{facts: record.CloseFacts{Read: read, Entered: unreadEntered}, answer: answer})
}

// unreadWords is every word a read that does not count is written with.
var unreadWords = []string{texts.UnreadNoRead, texts.UnreadReadFailed, texts.UnreadReadBeforeEntry, texts.UnreadUndecodable,
	texts.UnreadNoBasis, texts.UnreadEarlierRelease}

// Why a read does not count is one word of a fixed set (texts.UnreadNoRead and the others), never a
// sentence, and what the read's far side said is in a field of its own: a failed read's error in
// ReadError, and, where no basis names the merge commit, the commit in MergeCommit and Dispatch's
// words of each check it said something of in Said, with the check's block id. A check Dispatch said
// nothing of is not named. The notice of the standing wait names the same word, and quotes each of
// the far side's texts in its field, so no line of them leaves it. Before, the cause was the
// daemon's sentence with the far side's words inside it: "the read failed: " and the error, or
// "no basis of the read names the merge commit <sha>. Dispatch said:" and a line for each check.
func TestEachUnreadCauseIsOneWordWithTheFarSidesTextInItsOwnField(t *testing.T) {
	t.Parallel()
	answer := &record.CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{
		{BlockID: "c-after", ComparedNothing: unreadSaidOne},
		{BlockID: "c-passes"},
		{BlockID: "c-subject", ComparedNothing: unreadSaidTwo},
	}}}
	for _, tc := range []struct {
		name   string
		read   *record.CheckRead
		answer *record.CheckReadAnswer
		want   record.WaitUnread
	}{
		{"no read since the merge", nil, nil, record.WaitUnread{Cause: texts.UnreadNoRead}},
		{"a failed read", &record.CheckRead{ReadAt: unreadReadAt, Failure: unreadFailure}, nil,
			record.WaitUnread{Cause: texts.UnreadReadFailed, ReadError: unreadFailure}},
		{"a read that began before the entry", &record.CheckRead{ReadAt: unreadEntered, Answer: json.RawMessage(`{}`)}, answer,
			record.WaitUnread{Cause: texts.UnreadReadBeforeEntry}},
		{"an answer that does not decode", &record.CheckRead{ReadAt: unreadReadAt, Answer: json.RawMessage(`[`)}, nil,
			record.WaitUnread{Cause: texts.UnreadUndecodable}},
		{"no basis names the merge commit", &record.CheckRead{ReadAt: unreadReadAt, Answer: json.RawMessage(`{}`)}, answer,
			record.WaitUnread{Cause: texts.UnreadNoBasis, MergeCommit: unreadMerge,
				Said: []record.WaitSaid{{Check: "c-after", Text: unreadSaidOne}, {Check: "c-subject", Text: unreadSaidTwo}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := unreadOfView(tc.read, tc.answer)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the unread read is %#v, want %#v", got, tc.want)
			}
			if !slices.Contains(unreadWords, got.Cause) {
				t.Fatalf("the cause is %q, want one word of %q", got.Cause, unreadWords)
			}
			for _, text := range []string{unreadFailure, unreadSaidOne, unreadSaidTwo, unreadMerge} {
				if strings.Contains(got.Cause, text) {
					t.Fatalf("the cause %q holds %q, which belongs in a field of its own", got.Cause, text)
				}
			}

			got.Since = unreadReadAt
			notice, held := CloseWaitStandingNotice("LEGION-208", record.StoredWait{Unread: &got}, false)
			if !held || notice.Unread == nil {
				t.Fatalf("the standing notice of a wait that is unread is %+v (held %t), want its unread read", notice, held)
			}
			named := *notice.Unread
			want := texts.WaitUnread{Since: unreadReadAt, Cause: tc.want.Cause, MergeCommit: tc.want.MergeCommit}
			if tc.want.ReadError != "" {
				want.ReadError = strconv.Quote(tc.want.ReadError)
			}
			for _, said := range tc.want.Said {
				want.Said = append(want.Said, texts.UnreadSaid{Check: said.Check, Text: strconv.Quote(said.Text)})
			}
			if !reflect.DeepEqual(named, want) {
				t.Fatalf("the standing notice names the unread read as %#v, want %#v", named, want)
			}
		})
	}
}

// A stored wait that legion-v26.106.0 or a later release of main wrote holds that release's
// sentence of why its read did not count in its cause. Read now (storedWaitOf, record.WaitUnread),
// the cause is the word that sentence's fixed start gives, the sentence is kept whole in
// EarlierCause, and no field of the new form is made up out of it; a sentence with none of those
// starts reads as texts.UnreadEarlierRelease. The wait the workflow writes next keeps such a
// read's since where its word is the new cause, and stands from now where it is not. A wait this
// release wrote reads as it was written, and keeps its since only where the new read is the same
// whole: its word and every field.
func TestAStoredWaitOfAnEarlierReleaseReadsAsTheWordOfItsSentence(t *testing.T) {
	t.Parallel()
	since := unreadEntered.Add(30 * time.Second)
	for _, tc := range []struct {
		name, sentence, cause string
	}{
		{"no read", "no read of the checks since the merge", texts.UnreadNoRead},
		{"a failed read", "the read failed: " + unreadFailure, texts.UnreadReadFailed},
		{"a read before the entry", "the read began before the entry into verifying", texts.UnreadReadBeforeEntry},
		{"an answer that does not decode", "the read's answer does not decode", texts.UnreadUndecodable},
		{"no basis, Dispatch said", "no basis of the read names the merge commit " + unreadMerge + ". Dispatch said:\n- c-after: " + unreadSaidOne,
			texts.UnreadNoBasis},
		{"no basis", "no basis of the read names the merge commit " + unreadMerge, texts.UnreadNoBasis},
		{"no start of a word", "a read before the newest entry into verifying", texts.UnreadEarlierRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row, err := json.Marshal(map[string]any{"entered": unreadEntered, "unread": map[string]any{"cause": tc.sentence, "since": since}})
			if err != nil {
				t.Fatal(err)
			}
			stored, err := storedWaitOf(record.Issue{Key: "LEGION-208", CloseWait: row})
			if err != nil {
				t.Fatal(err)
			}
			want := record.WaitUnread{Cause: tc.cause, EarlierCause: tc.sentence, Since: since}
			if stored.Unread == nil || !reflect.DeepEqual(*stored.Unread, want) {
				t.Fatalf("the stored wait %s reads with the unread read %#v, want %#v", row, stored.Unread, want)
			}
			if again, err := storedWaitOf(record.Issue{Key: "LEGION-208", CloseWait: mustStoredWait(t, stored)}); err != nil ||
				!reflect.DeepEqual(again.Unread, stored.Unread) {
				t.Fatalf("the wait written back reads %#v (%v), want %#v as it was written", again.Unread, err, stored.Unread)
			}
		})
	}

	now := unreadReadAt.Add(time.Hour)
	noBasis := &record.CheckRead{ReadAt: unreadReadAt, Answer: json.RawMessage(`{}`)}
	said := func(text string) *record.CheckReadAnswer {
		return &record.CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{{BlockID: "c-after", ComparedNothing: text}}}}
	}
	earlier := func(sentence string) record.StoredWait {
		return record.StoredWait{Unread: &record.WaitUnread{Cause: sentence, Since: since}}
	}
	for _, tc := range []struct {
		name   string
		old    record.StoredWait
		answer *record.CheckReadAnswer
		since  time.Time
	}{
		{"an earlier release's sentence of the same word", earlier("no basis of the read names the merge commit " + unreadMerge +
			". Dispatch said:\n- c-after: an older text"), said(unreadSaidOne), since},
		{"an earlier release's sentence of another word", earlier("the read failed: " + unreadFailure), said(unreadSaidOne), now},
		{"an earlier release's sentence of no word", earlier("a read before the newest entry into verifying"), said(unreadSaidOne), now},
		{"this release's read, the same whole", record.StoredWait{Unread: &record.WaitUnread{Cause: texts.UnreadNoBasis, MergeCommit: unreadMerge,
			Said: []record.WaitSaid{{Check: "c-after", Text: unreadSaidOne}}, Since: since}}, said(unreadSaidOne), since},
		{"this release's read, with another text of Dispatch's", record.StoredWait{Unread: &record.WaitUnread{Cause: texts.UnreadNoBasis,
			MergeCommit: unreadMerge, Said: []record.WaitSaid{{Check: "c-after", Text: unreadSaidTwo}}, Since: since}}, said(unreadSaidOne), now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old, err := storedWaitOf(record.Issue{Key: "LEGION-208", CloseWait: mustStoredWait(t, tc.old)})
			if err != nil {
				t.Fatal(err)
			}
			issue := record.Issue{Key: "LEGION-208", Merge: record.Merge{SHA: unreadMerge}}
			view := closeView{facts: record.CloseFacts{Read: noBasis, Entered: unreadEntered}, wait: record.CloseWait{Unread: true}, answer: tc.answer}
			written := new(Engine).waitOf(issue, view, old, now)
			want := record.WaitUnread{Cause: texts.UnreadNoBasis, MergeCommit: unreadMerge,
				Said: []record.WaitSaid{{Check: "c-after", Text: unreadSaidOne}}, Since: tc.since}
			if written.Unread == nil || !reflect.DeepEqual(*written.Unread, want) {
				t.Fatalf("over the stored unread read %#v, the wait writes %#v, want %#v", old.Unread, written.Unread, want)
			}
		})
	}
}

// mustStoredWait is wait as the issue's row stores it (issues.close_wait).
func mustStoredWait(t *testing.T, wait record.StoredWait) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(wait)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
