//go:build testhooks

package requestkit

import (
	"bufio"

	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

type goingFrozenLine struct {
	Project string `json:"project"`
	Words   string `json:"words"`
	Reads   []struct {
		Answer *displaymodel.SearchResponse `json:"answer"`
	} `json:"reads"`
}

func LoadGoingFrozenSearch(path string) (*core.GoingFrozenSearch, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	frozen := &core.GoingFrozenSearch{Questions: map[core.GoingFrozenKey]*core.GoingFrozenQuestion{}}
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
		key := core.GoingFrozenKey{Project: line.Project, Words: line.Words}
		switch {
		case strings.TrimSpace(line.Words) == "":
			return nil, fmt.Errorf("line %d names no words", number)
		case len(line.Reads) == 0:
			return nil, fmt.Errorf("line %d (%q) holds no read", number, line.Words)
		case frozen.Questions[key] != nil:
			return nil, fmt.Errorf("line %d names %q of project %q again", number, line.Words, line.Project)
		}
		question := &core.GoingFrozenQuestion{Reads: make([]displaymodel.SearchResponse, 0, len(line.Reads))}
		for index, read := range line.Reads {
			switch {
			case read.Answer == nil:
				return nil, fmt.Errorf("line %d (%q): read %d holds no answer", number, line.Words, index+1)
			case read.Answer.Degraded != "":
				return nil, fmt.Errorf("line %d (%q): read %d is degraded (%s)", number, line.Words, index+1, read.Answer.Degraded)
			case read.Answer.TookMS < 0:
				return nil, fmt.Errorf("line %d (%q): read %d took %d ms", number, line.Words, index+1, read.Answer.TookMS)
			}
			question.Reads = append(question.Reads, *read.Answer)
		}
		frozen.Questions[key] = question
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(frozen.Questions) == 0 {
		return nil, errors.New("the file holds no question")
	}
	return frozen, nil
}
