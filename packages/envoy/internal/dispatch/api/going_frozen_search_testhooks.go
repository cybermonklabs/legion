//go:build testhooks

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

var errGoingQuestionNotFrozen = errors.New("the frozen search holds no answer for this question")

type GoingFrozenSearch struct {
	mu        sync.Mutex
	questions map[goingFrozenKey]*goingFrozenQuestion
}

type goingFrozenKey struct{ project, words string }

type goingFrozenQuestion struct {
	reads []displaymodel.SearchResponse
	asked int
}

type goingFrozenLine struct {
	Project string `json:"project"`
	Words   string `json:"words"`
	Reads   []struct {
		Answer *displaymodel.SearchResponse `json:"answer"`
	} `json:"reads"`
}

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

func (s *server) goingSeed(requestID, project, words string, local func(context.Context, string) (going.Found, error)) func(context.Context, string) (going.Found, error) {
	frozen := s.deps.TestHooks.FrozenSearch
	if frozen == nil {
		return local
	}
	var seeded atomic.Bool
	return func(ctx context.Context, q string) (going.Found, error) {
		if q != words || !seeded.CompareAndSwap(false, true) {
			return local(ctx, q)
		}
		found, number, took, held := frozen.next(project, words)
		if !held {
			return going.Found{}, errGoingQuestionNotFrozen
		}
		if err := s.clock().Sleep(ctx, took); err != nil {
			return going.Found{}, err
		}
		s.log().Info("dispatch going: the frozen seed", "run", requestID, "read", number, "took_ms", took.Milliseconds())
		return going.Found{Hits: goingHits(found)}, nil
	}
}
