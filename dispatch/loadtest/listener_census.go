package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerclient"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

type listenerCounts struct {
	LiveSessions, UnresponsiveSessions         int
	ListedRows, EndedRows, StoppedRows, Topics int
}

type listenerCensusSample struct {
	counts listenerCounts
	ended  map[string]struct{}
}

func listenerCensus(sessions []listenerwire.SessionInfo, interests []listenerwire.InterestRow) (listenerCensusSample, error) {
	var sample listenerCensusSample
	listed := make(map[string]struct{}, len(sessions))
	for i := range sessions {
		row := &sessions[i]
		switch row.State {
		case roleresolution.SessionLive:
			sample.counts.LiveSessions++
		case roleresolution.SessionUnresponsive:
			sample.counts.UnresponsiveSessions++
		default:
			return listenerCensusSample{}, fmt.Errorf("unknown session state %q", row.State)
		}
		listed[row.SessionID] = struct{}{}
	}
	for i := range interests {
		row := &interests[i]
		sample.counts.Topics += len(row.Topics)
		if row.Stopped {
			sample.counts.StoppedRows++
		} else if _, ok := listed[row.SessionID]; ok {
			sample.counts.ListedRows++
		} else {
			sample.counts.EndedRows++
			if sample.ended == nil {
				sample.ended = make(map[string]struct{})
			}
			sample.ended[row.SessionID] = struct{}{}
		}
	}
	return sample, nil
}

func readListenerCensus(ctx context.Context, client *listenerclient.Client) (listenerCensusSample, error) {
	sessions, err := client.Sessions(ctx, listenerclient.SessionsQuery{Unresponsive: true})
	if err != nil {
		return listenerCensusSample{}, err
	}
	interests, err := client.Interests(ctx, "")
	if err != nil {
		return listenerCensusSample{}, err
	}
	return listenerCensus(sessions, interests)
}

type listenerCountRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (r *listenerCountRange) include(n int, first bool) {
	if first {
		*r = listenerCountRange{n, n}
	} else {
		r.Min = min(r.Min, n)
		r.Max = max(r.Max, n)
	}
}

type listenerCountRanges struct {
	LiveSessions         listenerCountRange `json:"live_sessions"`
	UnresponsiveSessions listenerCountRange `json:"unresponsive_sessions"`
	ListedRows           listenerCountRange `json:"listed_rows"`
	EndedRows            listenerCountRange `json:"ended_rows"`
	StoppedRows          listenerCountRange `json:"stopped_rows"`
	Topics               listenerCountRange `json:"topics"`
}

type listenerCensusReport struct {
	Date          string              `json:"date"`
	Reads         int                 `json:"reads"`
	Ranges        listenerCountRanges `json:"ranges"`
	EndsPerMinute float64             `json:"ends_per_minute"`
}

type listenerCensusSeries struct {
	first, last time.Time
	reads       int
	ranges      listenerCountRanges
	ended       map[string]struct{}
	newEnds     int
}

func (s *listenerCensusSeries) add(at time.Time, sample listenerCensusSample) {
	first := s.reads == 0
	if first {
		s.first = at
	} else {
		for id := range sample.ended {
			if _, known := s.ended[id]; !known {
				s.newEnds++
			}
		}
	}
	s.ended = sample.ended
	s.last = at
	s.reads++
	r, c := &s.ranges, sample.counts
	r.LiveSessions.include(c.LiveSessions, first)
	r.UnresponsiveSessions.include(c.UnresponsiveSessions, first)
	r.ListedRows.include(c.ListedRows, first)
	r.EndedRows.include(c.EndedRows, first)
	r.StoppedRows.include(c.StoppedRows, first)
	r.Topics.include(c.Topics, first)
}

func (s *listenerCensusSeries) report() listenerCensusReport {
	report := listenerCensusReport{
		Date: s.first.UTC().Format(time.DateOnly), Reads: s.reads, Ranges: s.ranges,
	}
	if minutes := s.last.Sub(s.first).Minutes(); minutes > 0 {
		report.EndsPerMinute = float64(s.newEnds) / minutes
	}
	return report
}

const listenerCensusHelp = `Reads the sessions, then the interests, right away, and again -every after each read began. The JSON
holds the first read's UTC date (date), the number of reads (reads), and in ranges the minimum and
maximum of each count: the live and unresponsive sessions, the interest rows of listed, ended and
stopped sessions, and the topics of all rows. An ended row is one whose session is not listed and
that is not marked stopped. ends_per_minute is the number of rows that were ended in a read and not
in the read before it, divided by the minutes from the first read to the last, and 0 for one read.
The JSON holds no session id, machine id or topic name.`

func runListenerCensus(args []string) (err error) {
	fs := newCommandFlagSet("listener-census", flag.ExitOnError)
	listener := fs.String("listener", "", "listener base URL (required)")
	tokenFile := fs.String("token-file", "", "file holding the listener bearer (required)")
	reads := fs.Int("reads", 12, "number of times to read both lists")
	every := fs.Duration("every", 5*time.Minute, "interval between reads")
	out := fs.String("out", "", "where to write the counts as JSON (required)")
	var removed removedFlag
	removed.register(fs, "token", "-token-file")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("listener-census takes no positional arguments")
	}
	if *listener == "" || *tokenFile == "" || *out == "" {
		return fmt.Errorf("--listener, --token-file and --out are required")
	}
	if *reads < 1 || *every <= 0 {
		return fmt.Errorf("--reads and --every must be positive")
	}
	var token string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return err
	}
	defer func() { err = redactToken(err, token) }()
	sender := noRedirectClient(10 * time.Second)
	defer sender.CloseIdleConnections()
	client := newListenerClient(strings.TrimRight(*listener, "/"), token, sender)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var series listenerCensusSeries
	for i := range *reads {
		if i > 0 && !sleepUntil(ctx, series.last.Add(*every)) {
			return ctx.Err()
		}
		at := time.Now()
		sample, err := readListenerCensus(ctx, client)
		var refusal *listenerclient.Refusal
		if errors.As(err, &refusal) {
			return fmt.Errorf("read %d: %s returned %d", i+1, refusal.Route, refusal.Status)
		}
		if err != nil {
			return fmt.Errorf("read %d: %w", i+1, err)
		}
		series.add(at, sample)
	}
	return writePGJSON(*out, series.report())
}
