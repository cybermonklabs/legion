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
)

// differingFile holds a line, an evidence, for each request at which the two sides differ, and for each at
// which they only wrote a row in other steps, whose line has no differences. Each world writes its own as
// it goes, and joinEvidence makes one of them.
const differingFile = "differing.jsonl"

// evidence is all that the run saw of one such request, the parts that agree among them: a difference names
// only the place where the sides part. A difference of the servers' boot or of the tables after the last
// request is no request's, so the report alone holds it.
type evidence struct {
	// Request is the request's number, from 0: in its world's file the world's, in the joined one the
	// report's.
	Request     int       `json:"request"`
	World       string    `json:"world"`
	Mount       string    `json:"mount"`
	Step        string    `json:"step,omitempty"`
	Caller      string    `json:"caller"`
	Setup       int       `json:"setup,omitempty"`
	Differences []parting `json:"differences"`
	// Rewritten says that the sides differ in nothing but the steps in which one transaction wrote a row.
	Rewritten bool         `json:"rewritten,omitempty"`
	Base      sideEvidence `json:"base"`
	Head      sideEvidence `json:"head"`
}

// parting is a difference without its request, which the evidence numbers.
type parting struct {
	Where   string `json:"where"`
	Row     string `json:"row,omitempty"`
	Base    string `json:"base"`
	Head    string `json:"head"`
	Passing bool   `json:"passing,omitempty"`
}

// sideEvidence is what one side was sent and what it did, up to the end of its settle, as it stands on
// that side, with the ids and times of its own. A line that is no request, as a Setup's write through
// the store, has no Sent and no Answer.
type sideEvidence struct {
	Sent   *sentRequest       `json:"sent,omitempty"`
	Answer *sidebyside.Answer `json:"answer,omitempty"`
	// List is the whole of the list the answer is a page of, on a route of idOrdered.
	List []any `json:"list,omitempty"`
	// Changes are the rows the side wrote, each as often as it wrote it.
	Changes   []sidebyside.ComparisonChange `json:"changes"`
	Published sidebyside.Published          `json:"published"`
	// Unsettled is what the side still did where it had not settled in time. Its Changes are then those
	// up to there, and what it published is not read.
	Unsettled string `json:"unsettled,omitempty"`
}

// sentRequest is a request as one side was sent it, but for the DPoP proof that the run signs as it sends a
// broker token's.
type sentRequest struct {
	Method string      `json:"method"`
	Target string      `json:"target"`
	Host   string      `json:"host,omitempty"`
	Header http.Header `json:"header,omitempty"`
	Body   []byte      `json:"body,omitempty"`
}

// keep writes what the run saw of a request at which the two sides differ or wrote a row in other steps.
func (r *runner) keep(at int, request sidebyside.Request, sides [2]served, differences []sidebyside.ComparisonDifference, rewritten bool) error {
	if r.evidence == nil || len(differences) == 0 && !rewritten {
		return nil
	}
	kept := evidenceOf(at, request, sides, differences)
	kept.Rewritten = rewritten
	if err := r.evidence.Encode(kept); err != nil {
		return fmt.Errorf("keep what both sides did at request %d: %w", at, err)
	}
	return nil
}

func evidenceOf(at int, request sidebyside.Request, sides [2]served, differences []sidebyside.ComparisonDifference) evidence {
	kept := evidence{Request: at, World: request.World, Mount: request.Mount, Step: request.Step, Caller: request.Caller, Setup: request.Setup, Differences: []parting{}}
	for _, found := range differences {
		kept.Differences = append(kept.Differences, parting{Where: found.Where, Row: found.Row, Base: found.Base, Head: found.Head, Passing: found.Passing})
	}
	for which, into := range map[sidebyside.ComparisonSide]*sideEvidence{sidebyside.ComparisonBase: &kept.Base, sidebyside.ComparisonHead: &kept.Head} {
		done := sides[which]
		*into = sideEvidence{List: done.list, Changes: done.changes, Published: done.published, Unsettled: done.unsettled}
		if into.Changes == nil {
			into.Changes = []sidebyside.ComparisonChange{}
		}
		if request.Sent() {
			into.Sent = &sentRequest{Method: done.sent.Method, Target: done.sent.Target, Host: done.sent.Host, Header: done.sent.Header, Body: done.sent.Body}
			into.Answer = &sidebyside.Answer{Status: done.answer.Status, Header: done.answer.Header, Body: done.answer.Body}
		}
	}
	return kept
}

func evidenceWriter(to io.Writer) *json.Encoder {
	lines := json.NewEncoder(to)
	lines.SetEscapeHTML(false)
	return lines
}

// joinEvidence makes one file in out of the evidence of the worlds, each in the directory dir answers,
// numbered as joinRuns numbers their requests, and removes the worlds' own. A line's other members are
// copied as they stand, since a number decoded and written again can lose digits.
func joinEvidence(out string, runs []worldRun, dir func(k int) string) error {
	joined, err := os.Create(filepath.Join(out, differingFile))
	if err != nil {
		return err
	}
	defer joined.Close()
	into := evidenceWriter(joined)
	first := 0
	for k, run := range runs {
		if err := renumberEvidence(filepath.Join(dir(k), differingFile), first, into); err != nil {
			return fmt.Errorf("the world %q: %w", run.name, err)
		}
		first += len(run.log.Requests)
	}
	return joined.Close()
}

func renumberEvidence(path string, first int, into *json.Encoder) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		// The recorder built no such world, so neither side was sent a request there.
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	lines := json.NewDecoder(bufio.NewReader(file))
	for {
		var line struct {
			evidence
			Differences json.RawMessage `json:"differences"`
			Base        json.RawMessage `json:"base"`
			Head        json.RawMessage `json:"head"`
		}
		if err := lines.Decode(&line); errors.Is(err, io.EOF) {
			return os.Remove(path)
		} else if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		line.Request += first
		if err := into.Encode(line); err != nil {
			return err
		}
	}
}
