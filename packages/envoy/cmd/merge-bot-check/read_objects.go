package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// objectRead is one object as storage answered for it. A read at another generation is a read of
// another object, so the generation is evidence, not a detail.
type objectRead struct {
	closedObject
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Present    bool   `json:"present"`
}

// readObject compares an object read with the journal's record of it. Every difference is a gap
// scoped to the object's name, so it makes UNKNOWN only the conclusions that object carries.
func readObject(at string, want dispatchBuildObject, got objectRead) gaps {
	var g gaps
	if !got.Present {
		g.item(at, want.Name, "is absent from storage")
		return g
	}
	if got.Name != want.Name {
		g.item(at+".name", want.Name, "reads %q where the journal records %q", got.Name, want.Name)
	}
	if got.Generation != want.Generation {
		g.item(at+".generation", want.Name, "reads generation %d where the journal records %d", got.Generation, want.Generation)
	}
	if got.Size != want.Size {
		g.item(at+".size", want.Name, "reads %d bytes where the journal records %d", got.Size, want.Size)
	}
	if !strings.EqualFold(got.SHA256, want.SHA256) {
		g.item(at+".sha256", want.Name, "reads %q where the journal records %q", got.SHA256, want.SHA256)
	}
	return g
}

// A testPosition is one run or shard position of a target in a build event stream: Bazel writes
// each position's test.xml into its own directory (shard_i_of_n, run_i_of_n,
// shard_i_of_n_run_j_of_m, or the target's own directory for a single run).
type testPosition struct {
	closedObject
	Target    string `json:"target"`
	Run       int    `json:"run"`
	Shard     int    `json:"shard"`
	Attempt   int    `json:"attempt"`
	Directory string `json:"directory"`
	XML       string `json:"xml"`
	Status    string `json:"status"`
}

type bepTestEvent struct {
	runner.BazelBEPFrame
	ID struct {
		TestResult *struct {
			Label   string `json:"label"`
			Run     int    `json:"run"`
			Shard   int    `json:"shard"`
			Attempt int    `json:"attempt"`
		} `json:"testResult"`
	} `json:"id"`
	TestResult *struct {
		Status  string `json:"status"`
		Outputs []struct {
			Name string `json:"name"`
			URI  string `json:"uri"`
		} `json:"testActionOutput"`
	} `json:"testResult"`
}

// readBEPPositions reads a build event stream and returns, per target, every run and shard
// position the stream names. A stream without its last message is whole evidence of nothing, so
// its gap is unscoped.
func readBEPPositions(source string, r io.Reader) (map[string][]testPosition, gaps) {
	var g gaps
	positions := map[string][]testPosition{}
	// The part producer combines every retry of one run and shard into one test.xml object, so a
	// position is read once however many attempts the stream names.
	held := map[string]int{}
	invocation, err := runner.ScanBazelBEP[bepTestEvent](r, func(event *bepTestEvent) error {
		id := event.ID.TestResult
		if id == nil || event.TestResult == nil {
			return nil
		}
		label := strings.TrimPrefix(id.Label, "@@")
		at := testPosition{Target: label, Run: id.Run, Shard: id.Shard, Attempt: id.Attempt, Status: event.TestResult.Status}
		for _, output := range event.TestResult.Outputs {
			if output.Name == "test.xml" {
				at.XML = output.URI
				at.Directory = path.Base(path.Dir(strings.TrimPrefix(output.URI, "file://")))
			}
		}
		key := fmt.Sprintf("%s|%d|%d", label, id.Run, id.Shard)
		if i, repeat := held[key]; repeat {
			if at.Attempt > positions[label][i].Attempt {
				positions[label][i] = at
			}
			return nil
		}
		held[key] = len(positions[label])
		positions[label] = append(positions[label], at)
		return nil
	})
	if err != nil {
		if errors.Is(err, runner.ErrIncompleteBazelBEP) {
			g.at("", "is incomplete: %v", err)
		} else {
			g.at("", "is unreadable: %v", err)
		}
		return nil, g.from(source)
	}
	if !invocation.Complete {
		g.at("", "stops before its last message, so it names no whole set of targets")
		return nil, g.from(source)
	}
	for target, read := range positions {
		for i, at := range read {
			if at.XML == "" {
				g.item(fmt.Sprintf("%s[%d].testActionOutput", target, i), target, "names no test.xml for the position")
			}
		}
	}
	return positions, g.from(source)
}

// A junitCase is one test case of a JUnit report.
type junitCase struct {
	Name      string
	Class     string
	Status    string
	Failed    bool
	Positions string
}

// A junitRead is what one target's positions gave: the cases of every position the manifest
// lists, and the positions the manifest lists no object for, which are proven absent and not
// unread. A target with a proven-absent position is complete evidence OF missing output, which is
// what the producer serves as missing_output with an empty result.
type junitRead struct {
	Cases   []junitCase
	Missing []string
}

// readJUnitPositions reads every run and shard position the stream names for one target. It keeps
// two outcomes apart: a position the manifest does not list is proven absent, and a position the
// manifest lists whose object cannot be read, is zero bytes or does not parse is UNREAD, which is
// a gap scoped to the target and never proof of absence. The target's evidence is complete only
// when every listed position parsed, so a reader that takes any XML for the target as the whole
// target reads an incomplete report as a complete one.
func readJUnitPositions(source, target string, positions []testPosition, listed func(testPosition) bool, open func(testPosition) ([]byte, error)) (junitRead, gaps) {
	var g gaps
	var out junitRead
	if len(positions) == 0 {
		g.item(target, target, "names no run or shard position, so the target has no test evidence")
		return out, g.from(source)
	}
	for i, at := range positions {
		where := fmt.Sprintf("%s[%d]", target, i)
		if at.Directory != "" {
			where = fmt.Sprintf("%s.%s", target, at.Directory)
		}
		if listed != nil && !listed(at) {
			out.Missing = append(out.Missing, where)
			continue
		}
		raw, err := open(at)
		switch {
		case err != nil:
			g.item(where, target, "is unreadable: %v", err)
			continue
		case len(raw) == 0:
			g.item(where, target, "is zero bytes")
			continue
		}
		read, err := readJUnit(raw)
		if err != nil {
			g.item(where, target, "is unparseable: %v", err)
			continue
		}
		for _, c := range read {
			c.Positions = where
			out.Cases = append(out.Cases, c)
		}
	}
	return out, g.from(source)
}

func readJUnit(raw []byte) ([]junitCase, error) {
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	var cases []junitCase
	var parents []string
	root := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) && root && len(parents) == 0 {
			return cases, nil
		}
		if err != nil {
			return nil, fmt.Errorf("unreadable JUnit: %w", err)
		}
		switch element := token.(type) {
		case xml.StartElement:
			if len(parents) == 0 {
				if root || element.Name.Local != "testsuite" && element.Name.Local != "testsuites" {
					return nil, errors.New("the report must contain one JUnit suite or suite list")
				}
				root = true
			}
			if element.Name.Local != "testcase" || parents[len(parents)-1] != "testsuite" {
				parents = append(parents, element.Name.Local)
				continue
			}
			var read struct {
				Name    string    `xml:"name,attr"`
				Class   string    `xml:"classname,attr"`
				Status  string    `xml:"status,attr"`
				Result  string    `xml:"result,attr"`
				Failure *struct{} `xml:"failure"`
				Error   *struct{} `xml:"error"`
				Skipped *struct{} `xml:"skipped"`
			}
			if err := decoder.DecodeElement(&read, &element); err != nil || read.Name == "" {
				return nil, errors.New("the report contains an unreadable JUnit testcase")
			}
			status := "PASSED"
			failed := read.Failure != nil || read.Error != nil
			switch {
			case failed:
				status = "FAILED"
			case read.Skipped != nil || read.Status == "notrun" || read.Result == "suppressed":
				status = "SKIPPED"
			}
			cases = append(cases, junitCase{Name: read.Name, Class: read.Class, Status: status, Failed: failed})
		case xml.EndElement:
			parents = parents[:len(parents)-1]
		case xml.CharData:
			if len(parents) == 0 && len(bytes.TrimSpace(element)) > 0 {
				return nil, errors.New("the report contains text outside the JUnit suite")
			}
		}
	}
}
