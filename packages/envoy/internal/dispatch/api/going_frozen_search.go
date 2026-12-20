package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// errGoingQuestionNotFrozen is the seeding search of a question the frozen search does not hold:
// the run fails rather than seeding the card from the local search.
var errGoingQuestionNotFrozen = errors.New("the frozen search holds no answer for this question")

// GoingFrozenSearch is a test process's frozen answers of production's own search, one question
// at a time (cmd/dispatch: DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE, under the test hooks). The card
// harness (packages/envoy/scripts/card-questions.sh) reads each question's search answer from
// production and starts a server whose card takes it as its seed (goingFrozenSeed), so the card
// is measured on production's hits on a database that holds only the items they name. A
// deployment never sets it.
type GoingFrozenSearch struct {
	mu        sync.Mutex
	questions map[goingFrozenKey]*goingFrozenQuestion
}

// goingFrozenKey names one question: the project it was asked of and its words.
type goingFrozenKey struct{ project, words string }

// goingFrozenQuestion is one question's reads of production's search, in the order they were
// read, and how many seeding searches of it this process has answered.
type goingFrozenQuestion struct {
	reads []displaymodel.SearchResponse
	asked int
}

// goingFrozenLine is one line of the frozen search's file: a question and production's answers to
// its words, each the whole JSON GET /api/v1/search/results answered.
type goingFrozenLine struct {
	Project string `json:"project"`
	Words   string `json:"words"`
	Reads   []struct {
		Answer *displaymodel.SearchResponse `json:"answer"`
	} `json:"reads"`
}

// LoadGoingFrozenSearch reads the frozen search's file at path, one JSON line a question. It
// refuses a line with no words or no read, a read with no answer, a degraded answer (which is not
// production's whole answer), an answer whose took_ms is below zero, and a question named twice.
func LoadGoingFrozenSearch(path string) (*GoingFrozenSearch, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	frozen := &GoingFrozenSearch{questions: map[goingFrozenKey]*goingFrozenQuestion{}}
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for number := 1; lines.Scan(); number++ {
		raw := strings.TrimSpace(lines.Text())
		if raw == "" {
			continue
		}
		var line goingFrozenLine
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			return nil, fmt.Errorf("line %d: %w", number, err)
		}
		key := goingFrozenKey{project: line.Project, words: line.Words}
		switch {
		case strings.TrimSpace(line.Words) == "":
			return nil, fmt.Errorf("line %d names no words", number)
		case len(line.Reads) == 0:
			return nil, fmt.Errorf("line %d (%q) holds no read", number, line.Words)
		case frozen.questions[key] != nil:
			return nil, fmt.Errorf("line %d names %q of project %q again", number, line.Words, line.Project)
		}
		question := &goingFrozenQuestion{reads: make([]displaymodel.SearchResponse, 0, len(line.Reads))}
		for index, read := range line.Reads {
			switch {
			case read.Answer == nil:
				return nil, fmt.Errorf("line %d (%q): read %d holds no answer", number, line.Words, index+1)
			case read.Answer.Degraded != "":
				return nil, fmt.Errorf("line %d (%q): read %d is degraded (%s)", number, line.Words, index+1, read.Answer.Degraded)
			case read.Answer.TookMS < 0:
				return nil, fmt.Errorf("line %d (%q): read %d took %d ms", number, line.Words, index+1, read.Answer.TookMS)
			}
			question.reads = append(question.reads, *read.Answer)
		}
		frozen.questions[key] = question
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(frozen.questions) == 0 {
		return nil, errors.New("the file holds no question")
	}
	return frozen, nil
}

// next answers the frozen answer the next seeding search of words, asked of project, takes, which
// of the question's reads it is (from 1), and how long production's search took for it: the n-th
// seeding search of a question in this process's life takes its read ((n - 1) mod reads) + 1. It
// answers false for a question the file does not hold.
func (f *GoingFrozenSearch) next(project, words string) (displaymodel.SearchResponse, int, time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	question := f.questions[goingFrozenKey{project: project, words: words}]
	if question == nil {
		return displaymodel.SearchResponse{}, 0, 0, false
	}
	number := question.asked%len(question.reads) + 1
	read := question.reads[number-1]
	question.asked++
	return read, number, time.Duration(read.TookMS) * time.Millisecond, true
}

// goingFrozenSeed is local, the run's own search (goingSearch), with the run's seeding search taken
// from the frozen answers (Deps.GoingFrozenSearch): the first search of the run with the question's
// own words takes the question's next frozen answer once production's search time for it has
// passed, and logs which of the question's reads it served, for the run requestID; a question the
// frozen answers do not hold fails the run rather than being searched here. Every later search of
// the run, the same words included, is local's, so one run takes one frozen read.
func (s *server) goingFrozenSeed(requestID, project, words string, local func(context.Context, string) ([]going.Hit, error)) func(context.Context, string) ([]going.Hit, error) {
	var seeded atomic.Bool
	return func(ctx context.Context, q string) ([]going.Hit, error) {
		if q != words || !seeded.CompareAndSwap(false, true) {
			return local(ctx, q)
		}
		found, number, took, held := s.deps.GoingFrozenSearch.next(project, words)
		if !held {
			return nil, errGoingQuestionNotFrozen
		}
		if err := s.clock().Sleep(ctx, took); err != nil {
			return nil, err
		}
		s.log().Info("dispatch going: the frozen seed", "run", requestID, "read", number, "took_ms", took.Milliseconds())
		return goingHits(found), nil
	}
}
