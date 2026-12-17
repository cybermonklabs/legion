package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"time"
)

// probeCount is how many probes cf-production's negative control names.
const probeCount = 6

const sqlIndexScans = "select 1"

// probeOptions are probe's flags.
type probeOptions struct{ output string }

func probeFlags(flags *flag.FlagSet) *probeOptions { return &probeOptions{} }

func (o probeOptions) validate() error { return errors.New("probe is not built") }

func runProbe(ctx context.Context, o probeOptions, stdout, stderr io.Writer) int { return 1 }

type swap struct {
	Index               string
	At                  time.Time
	OIDBefore, OIDAfter uint32
}

type window struct {
	Name       string
	Start, End time.Time
	Swaps      []swap
	Readings   []IndexScan
	Statements []Statement
	Plans      []Plan
}

func (w window) judge() []Failure { return []Failure{{Rule: "not-built"}} }

type probeResult struct{ Pass bool }

type probeSummary struct {
	Probes                      []probeResult
	UnalteredPassed             bool
	AlteredFailed, BenignPassed int
	CopiesMade                  int
}

type probeVerdict struct {
	Check         string
	Pass          bool
	Probes        int
	AlteredFailed int
	BenignPassed  int
}

func (s probeSummary) verdict() probeVerdict { return probeVerdict{Pass: true} }
