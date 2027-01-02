package calls

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const ciSubject = "notifications.github.acme.widgets.ci.workflow_job.completed"

func pageOfReferences(t *testing.T, topic string, count uint64) search.Page {
	t.Helper()
	const body = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
	input := contracts.GithubEnvelopeInput{Event: "workflow_job", Delivery: "delivery-1", EventID: "event-1", TraceID: "trace-1"}
	require.NoError(t, json.Unmarshal([]byte(body), &input.Body))
	event, is := contracts.GithubCICopy(input, []byte(body))
	require.True(t, is)
	event.Topic = topic
	page := search.Page{LogID: readLog, Reached: count}
	for before := range count {
		seq := before + 1
		receipt, err := contracts.GitHubCIReceiptForCopy(input, seq, 1)
		require.NoError(t, err)
		reference, err := contracts.GitHubCICopyReference(event, receipt, 0)
		require.NoError(t, err)
		data, err := json.Marshal(reference)
		require.NoError(t, err)
		page.Messages = append(page.Messages, logMessage(seq, topic, data))
	}
	return page
}

func TestAPageStandsWhoseTimeEndsWithTheWordThatATextIsMissing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := readCallOf(topics.EveryTopic)
		r.settings.Clock = clock.Real()
		page := r.readEvents(t.Context(), func(ctx context.Context, seq uint64) (bus.StreamValue, error) {
			if seq == 1 {
				return bus.StreamValue{Seq: seq}, nil
			}
			<-ctx.Done()
			return bus.StreamValue{}, bus.ErrNoMessage
		}, time.Now().Add(time.Second), pageOfReferences(t, ciSubject, 2))
		require.Len(t, page.Messages, 1)
		require.Equal(t, uint64(1), page.Reached)
		require.True(t, page.More)
	})
}

func TestTheTextsOfTheSecondQuestionCountTowardThePagesLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := readCallOf(topics.EveryTopic)
		r.settings.Clock = clock.Real()
		var asked []uint64
		page := r.readEvents(t.Context(), func(_ context.Context, seq uint64) (bus.StreamValue, error) {
			if asked = append(asked, seq); seq > 1 && len(asked) <= 3 {
				return bus.StreamValue{}, bus.ErrNoMessage
			}
			return bus.StreamValue{Seq: seq, Data: make([]byte, mailrules.AnswerMaxBytes/2+1)}, nil
		}, time.Now().Add(search.PageFor), pageOfReferences(t, ciSubject, 3))
		require.Equal(t, []uint64{1, 2, 3, 2}, asked)
		require.Equal(t, uint64(2), page.Reached)
		require.True(t, page.More)
	})
}

func TestAPageWaitsFiveSecondsBehindAnotherOneAndThenAsksForNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first := readCallOf(topics.EveryTopic)
		first.settings.Clock = clock.Real()
		second := &readCall{Calls: first.Calls, caller: first.caller, request: first.request}
		held := make(chan struct{})
		go first.readEvents(t.Context(), func(context.Context, uint64) (bus.StreamValue, error) {
			<-held
			return bus.StreamValue{}, nil
		}, time.Now().Add(search.PageFor), pageOfReferences(t, ciSubject, 1))
		synctest.Wait()
		began, asked := time.Now(), 0
		page := second.readEvents(t.Context(), func(context.Context, uint64) (bus.StreamValue, error) {
			asked++
			return bus.StreamValue{}, nil
		}, time.Now().Add(search.PageFor), pageOfReferences(t, ciSubject, 2))
		close(held)
		require.Equal(t, 5*time.Second, time.Since(began))
		require.Zero(t, asked)
		require.Len(t, page.Messages, 2)
		require.Equal(t, native.SessionReadCIEventUnavailable, second.events[1].missing)
		require.Equal(t, native.SessionReadCIEventUnavailable, second.events[2].missing)
	})
}

func TestAPageHidesAReferenceWhoseRepositorysPresentNameIsClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := readCallOf(topics.EveryTopic)
		r.settings.Clock = clock.Real()
		var err error
		r.settings.Renames, err = ghrename.Parse("acme/old-widgets=acme/widgets")
		require.NoError(t, err)
		page := r.readEvents(t.Context(), func(context.Context, uint64) (bus.StreamValue, error) {
			return bus.StreamValue{}, bus.ErrNoMessage
		}, time.Now().Add(search.PageFor), pageOfReferences(t, "notifications.github.acme.old-widgets.ci.workflow_job.completed", 1))
		viewer := viewerFor(visible.FullMember, visible.ListWhole)
		viewer.MayFollow = []string{"notifications.github.acme.old-widgets.>"}
		got, err := r.answer(viewer, page)
		require.NoError(t, err)
		require.Empty(t, got.Result.Messages)
		require.Equal(t, map[LeftOut]int{LeftWithheld: 1}, got.LeftOut)
	})
}
