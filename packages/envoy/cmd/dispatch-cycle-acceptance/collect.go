package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"time"
)

// collectOptions are collect's flags.
type collectOptions struct {
	output, project, instance, database, table, logFilter, instanceLogFilter string
	apiURL, apiTokenFile, copyRun, release, deployAt                         string
	deadline, watchInterval, poll                                            time.Duration
}

func collectFlags(flags *flag.FlagSet) *collectOptions { return &collectOptions{} }

func (o collectOptions) validate() error { return errors.New("collect is not built") }

func runCollect(ctx context.Context, o collectOptions, stdout io.Writer) error {
	return errors.New("collect is not built")
}

type logEntry struct {
	Timestamp time.Time
	Pod       string
	Text      string
}

type google struct {
	client                      *http.Client
	monitoringBase, loggingBase string
	token                       func() (string, error)
}

func (g google) deltaSeries(ctx context.Context, project, filter string, from, to time.Time) ([]XIDPoint, error) {
	return nil, errors.New("not built")
}

func (g google) entries(ctx context.Context, project, filter string, from, to time.Time) ([]logEntry, error) {
	return nil, errors.New("not built")
}

func parseServerLine(text string) (ServerLine, bool) { return ServerLine{}, false }

func parseWraparound(at time.Time, text, database string) (Wraparound, bool) {
	return Wraparound{}, false
}

func searchHours(records []searchRecord) []SearchHour { return nil }

func releasesOf(entries []logEntry) []Release { return nil }

func measurePlatform(c cycle, rebuilt []rebuild, copy CopyRun, deadline time.Duration) (Platform, error) {
	return Platform{}, errors.New("not built")
}
