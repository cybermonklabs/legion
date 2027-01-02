package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

const differingFile = "differing.jsonl"

type evidence struct {
	Request     int          `json:"request"`
	World       string       `json:"world"`
	Mount       string       `json:"mount"`
	Step        string       `json:"step,omitempty"`
	Caller      string       `json:"caller"`
	Setup       int          `json:"setup,omitempty"`
	Differences []parting    `json:"differences"`
	Rewritten   bool         `json:"rewritten,omitempty"`
	TimeForm    bool         `json:"time_form,omitempty"`
	Base        sideEvidence `json:"base"`
	Head        sideEvidence `json:"head"`
}

type parting struct {
	Where   string `json:"where"`
	Row     string `json:"row,omitempty"`
	Base    string `json:"base"`
	Head    string `json:"head"`
	Passing bool   `json:"passing,omitempty"`
}

type sideEvidence struct {
	Sent      *sentRequest         `json:"sent,omitempty"`
	Answer    *sidebyside.Answer   `json:"answer,omitempty"`
	List      []json.RawMessage    `json:"list,omitempty"`
	Changes   []comparison.Change  `json:"changes"`
	Published sidebyside.Published `json:"published"`
	Unsettled string               `json:"unsettled,omitempty"`
	Refused   string               `json:"refused,omitempty"`
}

type sentRequest struct {
	Method string      `json:"method"`
	Target string      `json:"target"`
	Host   string      `json:"host,omitempty"`
	Header http.Header `json:"header,omitempty"`
	Body   []byte      `json:"body,omitempty"`
}

func (r *runner) keep(at int, request sidebyside.Request, sides [2]served, differences []comparison.Difference, rewritten bool) error {
	if r.evidence == nil {
		return nil
	}
	formed := r.cmp.NamesTimeForm(at)
	if len(differences) == 0 && !rewritten && !formed {
		return nil
	}
	kept := evidenceOf(at, request, sides, differences)
	kept.Rewritten, kept.TimeForm = rewritten, formed
	if err := r.evidence.Encode(kept); err != nil {
		return fmt.Errorf("keep what both sides did at request %d: %w", at, err)
	}
	return nil
}

func evidenceOf(at int, request sidebyside.Request, sides [2]served, differences []comparison.Difference) evidence {
	kept := evidence{Request: at, World: request.World, Mount: request.Mount, Step: request.Step, Caller: request.Caller, Setup: request.Setup, Differences: []parting{}}
	for _, found := range differences {
		kept.Differences = append(kept.Differences, partingOf(found))
	}
	for which, into := range map[comparison.Side]*sideEvidence{comparison.Base: &kept.Base, comparison.Head: &kept.Head} {
		done := sides[which]
		*into = sideEvidence{List: done.list.Items, Changes: done.changes, Published: done.published, Unsettled: done.unsettled, Refused: done.refused}
		if into.Changes == nil {
			into.Changes = []comparison.Change{}
		}
		if done.sent.Method != "" {
			into.Sent = &sentRequest{Method: done.sent.Method, Target: done.sent.Target, Host: done.sent.Host, Header: done.sent.Header, Body: done.sent.Pad.Of(done.sent.Body)}
			into.Answer = &sidebyside.Answer{Status: done.answer.Status, Header: done.answer.Header, Body: done.answer.Body}
		}
	}
	return kept
}

func partingOf(found comparison.Difference) parting {
	return parting{Where: found.Where, Row: found.Row, Base: found.Base, Head: found.Head, Passing: found.Passing}
}

func evidenceWriter(to io.Writer) *json.Encoder {
	lines := json.NewEncoder(to)
	lines.SetEscapeHTML(false)
	return lines
}

func joinEvidence(out string, runs []worldRun, timeForms []comparison.Difference, dir func(k int) string) error {
	joined, err := os.Create(filepath.Join(out, differingFile))
	if err != nil {
		return err
	}
	defer joined.Close()
	into := evidenceWriter(joined)
	number := numbering(runs)
	for k, run := range runs {
		if err := renumberEvidence(filepath.Join(dir(k), differingFile), number[k], timeForms, into); err != nil {
			return fmt.Errorf("the world %q: %w", run.name, err)
		}
	}
	return joined.Close()
}

type joinedEvidence struct {
	evidence
	Differences []json.RawMessage `json:"differences"`
	Base        json.RawMessage   `json:"base"`
	Head        json.RawMessage   `json:"head"`
}

func (line *joinedEvidence) addTimeForms(request int, found []comparison.Difference) error {
	line.TimeForm = false
	for _, one := range found {
		if one.Request != request {
			continue
		}
		added, err := json.Marshal(partingOf(one))
		if err != nil {
			return err
		}
		line.Differences = append(line.Differences, added)
	}
	return nil
}

func renumberEvidence(path string, number numbers, timeForms []comparison.Difference, into *json.Encoder) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	lines := json.NewDecoder(bufio.NewReader(file))
	for {
		var line joinedEvidence
		if err := lines.Decode(&line); errors.Is(err, io.EOF) {
			return os.Remove(path)
		} else if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		request := number.ofWorld(line.Request)
		line.Request = number.ofReport(line.Request)
		if line.TimeForm {
			if err := line.addTimeForms(request, timeForms); err != nil {
				return err
			}
			if len(line.Differences) == 0 && !line.Rewritten {
				continue
			}
		}
		if err := into.Encode(line); err != nil {
			return err
		}
	}
}
