package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

// result is the Job's result: its run, the harness's commit, the worker image, the state step's
// record and each binary's, in the order the run named them. A record that is missing stands as
// one whose error says so.
type result struct {
	RunID    string            `json:"run_id"`
	Harness  string            `json:"harness"`
	Image    string            `json:"image"`
	State    json.RawMessage   `json:"state"`
	Binaries []json.RawMessage `json:"binaries"`
}

func reportCommand(args []string) int {
	flags := flag.NewFlagSet("report", flag.ExitOnError)
	work := flags.String("work", "", "the Job's work directory")
	runID := flags.String("run", "", "the run, which the harness script checks the result against")
	harness := flags.String("harness", "", "the commit this program was built at")
	image := flags.String("image", "", "the worker image")
	var names stringList
	flags.Var(&names, "binary", "a binary's name, once for each, in order")
	_ = flags.Parse(args)
	if *work == "" || *runID == "" || flags.NArg() > 0 {
		usage()
	}
	r := result{RunID: *runID, Harness: *harness, Image: *image, Binaries: []json.RawMessage{}}
	// The result goes to stdout, so what the report says of a missing record goes to stderr.
	read := func(path string, standIn func(reason string) any) json.RawMessage {
		raw, err := os.ReadFile(path)
		if err == nil && !json.Valid(raw) {
			err = errors.New("it is no JSON")
		}
		if err == nil {
			return raw
		}
		fmt.Fprintf(os.Stderr, "reviewclonereplay: report: %s: %v\n", path, err)
		body, _ := json.Marshal(standIn(err.Error()))
		return body
	}
	r.State = read(filepath.Join(*work, outDir, stateFile), func(reason string) any {
		return stateRecord{Error: "no record of the state step: " + reason}
	})
	for _, name := range names {
		r.Binaries = append(r.Binaries, read(filepath.Join(*work, outDir, name+".json"), func(reason string) any {
			return binaryRecord{Name: name, Error: "no record of this binary's step: " + reason}
		}))
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(r); err != nil {
		fmt.Fprintf(os.Stderr, "reviewclonereplay: report: %v\n", err)
		return 1
	}
	return 0
}
