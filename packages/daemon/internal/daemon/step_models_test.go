package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func readBoundsArmed(clock *heldClock) int {
	live, _ := clock.armed(streamDrainBound)
	return live
}

type stepModels struct {
	result, setModel string
	answers          *[]stepAnswerRead
	model            string
}

func (r *stepRecordsRig) waitModels(issue string, place, attempt int, want stepModels) stepRecordRead {
	r.t.Helper()
	return r.waitKindModels(issue, "step", place, attempt, want)
}

func (r *stepRecordsRig) waitKindModels(issue, kind string, place, attempt int, want stepModels) stepRecordRead {
	r.t.Helper()
	var found stepRecordRead
	r.waitStepsOf(issue, fmt.Sprintf("the models of %s %d attempt %d of %s", kind, place, attempt, issue), func(read stepRecordsRead) error {
		found = read.find(kind, place, attempt)
		return modelsHold(found, want)
	})
	return found
}

func modelsHold(got stepRecordRead, want stepModels) error {
	switch {
	case got.ID == "":
		return errors.New("the read holds no such record")
	case got.EndedAt == nil || got.Result != want.result:
		return fmt.Errorf("record %s ended %v with result %q, want it ended %s", got.ID, got.EndedAt, got.Result, want.result)
	case got.SetModel != want.setModel || got.Model != want.model || !sameAnswers(got.Answers, want.answers):
		return fmt.Errorf("record %s names set model %q, answers %s and model %q, want %q, %s and %q",
			got.ID, got.SetModel, answersText(got.Answers), got.Model, want.setModel, answersText(want.answers), want.model)
	}
	return nil
}

func sameAnswers(got, want *[]stepAnswerRead) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return slices.Equal(*got, *want)
}

func answersText(answers *[]stepAnswerRead) string {
	encoded, err := json.Marshal(answers)
	if err != nil {
		return fmt.Sprint(answers)
	}
	return string(encoded)
}

func answerList(answers ...stepAnswerRead) *[]stepAnswerRead {
	list := append([]stepAnswerRead{}, answers...)
	return &list
}

func answerOf(model string, calls int64) stepAnswerRead {
	return stepAnswerRead{Model: model, Calls: calls}
}

func (r *stepRecordsRig) waitUsedRead(what string, holds func(usedRead) bool) usedRead {
	r.t.Helper()
	var found usedRead
	waitRead(r, what, "the daemon's log", 50*time.Millisecond, func() ([]usedRead, error) { return r.usedReads(), nil }, func(lines []usedRead) error {
		i := slices.IndexFunc(lines, holds)
		if i < 0 {
			return fmt.Errorf("the reads its steps used are %+v", lines)
		}
		found = lines[i]
		return nil
	})
	return found
}

func (r *stepRecordsRig) waitEmptyRead(token claim.Token, reason string) emptyRead {
	r.t.Helper()
	var found emptyRead
	what := fmt.Sprintf("a read of %s that gave no totals for %q", token, reason)
	waitRead(r, what, "the daemon's log", 50*time.Millisecond, func() ([]emptyRead, error) { return r.emptyReads(), nil }, func(lines []emptyRead) error {
		i := slices.IndexFunc(lines, func(line emptyRead) bool { return line.Claim == string(token) && line.Reason == reason })
		if i < 0 {
			return fmt.Errorf("the reads that gave none are %+v", lines)
		}
		found = lines[i]
		return nil
	})
	return found
}
