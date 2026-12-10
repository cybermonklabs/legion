// legion-sim-events checks event-contract v19 without importing the simulator, exporter,
// workflow selector, scheduler, or their accounting implementations.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

type options struct {
	manifest, raw, runner, cancellation           string
	request, traces, bindings, reference          string
	recorded, recordedBindings, recordedReference string
	background, limits, accounting, report        string
}

type result struct {
	RunIdentity   string         `json:"run_identity"`
	Status        string         `json:"status"`
	APIProjection string         `json:"api_projection"`
	Events        int64          `json:"events"`
	Arrivals      int            `json:"arrivals"`
	Merged        int            `json:"merged"`
	Open          int            `json:"open_at_boundary"`
	PeakOccupancy map[string]int `json:"peak_occupancy"`
	Budgets       []budgetResult `json:"budgets"`
	Incomplete    []string       `json:"incomplete"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
func run(args []string, out, errs io.Writer) (code int) {
	defer func() {
		if p := recover(); p != nil {
			if e, ok := p.(refusal); ok {
				fmt.Fprintln(errs, "refused:", e.message)
				code = 1
			} else {
				panic(p)
			}
		}
	}()
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, "Usage: legion-sim-events validate [inputs] <stream>\nValidate event-contract v19 and independently reconstruct API accounting. No repository-backed revision verification is claimed.")
		return 0
	}
	if args[0] != "validate" {
		fmt.Fprintf(errs, "unknown command %q\n", args[0])
		return 2
	}
	var o options
	f := flag.NewFlagSet("validate", flag.ContinueOnError)
	f.SetOutput(errs)
	for _, x := range []struct {
		p          *string
		name, help string
	}{
		{&o.manifest, "manifest", "original arrival manifest"}, {&o.raw, "raw-dir", "collector-written raw directory"},
		{&o.runner, "runner-policy", "original runner policy"}, {&o.cancellation, "cancellation-policy", "original cancellation policy"},
		{&o.request, "request-input", "canonical request-input sidecar"}, {&o.traces, "traces", "template trace manifest"},
		{&o.bindings, "trace-bindings", "template bindings"}, {&o.reference, "trace-reference", "template raw reference"},
		{&o.recorded, "recorded-observations", "recorded-observation manifest"}, {&o.recordedBindings, "recorded-observation-bindings", "recorded bindings"},
		{&o.recordedReference, "recorded-reference", "recorded raw reference"}, {&o.background, "background", "original background manifest"},
		{&o.limits, "limits", "original resource-limit manifest"}, {&o.accounting, "accounting", "product accounting output (producer serialization not yet available)"},
		{&o.report, "report", "this stream's mode report"},
	} {
		f.StringVar(x.p, x.name, "", x.help)
	}
	if err := f.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if f.NArg() != 1 {
		fmt.Fprintln(errs, "validate requires one stream")
		return 2
	}
	r := validate(o, f.Arg(0))
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		fmt.Fprintln(errs, err)
		return 1
	}
	if r.Status == "incomplete" {
		return 3
	}
	if r.Status == "fail" {
		return 4
	}
	return 0
}

func validate(o options, path string) result {
	file, err := os.Open(path)
	if err != nil {
		reject("stream: %v", err)
	}
	defer file.Close()
	s := bufio.NewScanner(file)
	s.Buffer(make([]byte, 64*1024), 16*1024*1024)
	require(s.Scan(), "stream: missing header")
	h := readHeader(asObject(parseJSON(s.Bytes(), "header"), "header"))
	v := newValidator(h)
	v.manifest = readManifest(o.manifest, h)
	v.raw = readRaw(o.raw)
	v.policies(o)
	if h.full {
		v.api = readAPI(o, h, v.raw)
		v.ledgers = readAccountingInputs(o, h, v)
	} else {
		for _, p := range []string{o.request, o.traces, o.bindings, o.reference, o.recorded, o.recordedBindings, o.recordedReference, o.background, o.limits, o.accounting} {
			require(p == "", "api_projection not_requested: API input is not applicable")
		}
	}
	for s.Scan() {
		require(len(strings.TrimSpace(s.Text())) > 0, "stream: empty event line")
		v.event(asObject(parseJSON(s.Bytes(), fmt.Sprintf("event line %d", v.seq+2)), "event"))
	}
	if err := s.Err(); err != nil {
		reject("stream: %v", err)
	}
	v.finish()
	r := result{RunIdentity: h.id, Status: "pass", APIProjection: h.m.s("api_projection"), Events: v.seq, PeakOccupancy: v.peak, Incomplete: []string{}, Budgets: []budgetResult{}}
	for _, c := range v.copies {
		if c.arrived {
			r.Arrivals++
		}
		if c.outcome == "merged" {
			r.Merged++
		}
		if c.outcome == "open_at_boundary" {
			r.Open++
		}
	}
	if h.full {
		r.Budgets = v.account(o)
		v.missing = append(v.missing, "product_accounting: capacity run has no agreed --accounting serialization; source counts and all v18 product accounting members are not compared")
	} else if o.report != "" {
		v.compareStreamReport(o.report, nil)
	}
	if h.purpose == "heldout_validation" {
		v.missing = append(v.missing, "cr-heldout: independent fit-set and held-out raw support not collected")
	}
	if h.purpose == "settings_reading" {
		v.missing = append(v.missing, "cr-heldout: referenced passing validation streams not supplied")
	}
	if h.m.s("flake_scenario") != "off" {
		v.missing = append(v.missing, "cr-flakes: flake model parameters and source evidence not collected")
	}
	sort.Strings(v.missing)
	for _, m := range v.missing {
		if len(r.Incomplete) == 0 || r.Incomplete[len(r.Incomplete)-1] != m {
			r.Incomplete = append(r.Incomplete, m)
		}
	}
	incomplete, fail := len(r.Incomplete) > 0, false
	for _, b := range r.Budgets {
		incomplete = incomplete || b.Verdict == "incomplete"
		fail = fail || b.Verdict == "fail"
	}
	r.Status = verdict(incomplete, fail)
	return r
}
