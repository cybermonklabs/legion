package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

// databaseGaugeSetting is the Cloud SQL gauge DISPATCH_DATABASE_GAUGE names: ok is false when the
// setting is unset or blank, and a value that is no connection name is an error naming the setting.
func databaseGaugeSetting(env settingValues) (gauge dbgauge.CloudSQL, ok bool, err error) {
	name := strings.TrimSpace(env.get("DISPATCH_DATABASE_GAUGE"))
	if name == "" {
		return dbgauge.CloudSQL{}, false, nil
	}
	gauge, err = dbgauge.ParseConnectionName(name)
	if err != nil {
		return dbgauge.CloudSQL{}, false, fmt.Errorf("DISPATCH_DATABASE_GAUGE: %w", err)
	}
	return gauge, true, nil
}

// databaseGauge runs `envoy-dispatch database-gauge [--capture <dir>]` on the instance
// DISPATCH_DATABASE_GAUGE names (runDatabaseGauge).
func databaseGauge(ctx context.Context, args []string, env settingValues, stdout, stderr io.Writer) int {
	gauge, ok, err := databaseGaugeSetting(env)
	if err != nil {
		fmt.Fprintf(stderr, "database-gauge: %v\n", err)
		return 1
	}
	if !ok {
		fmt.Fprintln(stderr, "database-gauge: DISPATCH_DATABASE_GAUGE is unset; set it to the Cloud SQL instance's connection name, <project>:<region>:<instance>")
		return 1
	}
	return runDatabaseGauge(ctx, args, gauge, stdout, stderr)
}

// printedReading is a reading as database-gauge prints it.
type printedReading struct {
	ProvisionedBytes int64     `json:"provisioned_bytes"`
	FreeBytes        int64     `json:"free_bytes"`
	ReserveBytes     int64     `json:"reserve_bytes"`
	GrowableBytes    int64     `json:"growable_bytes"`
	CurrentCores     float64   `json:"current_cores"`
	BusyCores        float64   `json:"busy_cores"`
	NewestSample     time.Time `json:"newest_sample"`
	ReadAt           time.Time `json:"read_at"`
}

// runDatabaseGauge reads gauge once and prints the reading the index upkeep's guards would judge,
// as one JSON object. With --capture <dir> it reads with timeSeries.list's pageSize 10, so a
// 15-point CPU series comes back in two pages, writes every answer it got and capture.json into
// dir (dbgauge.CloudSQL.Capture), and prints the reading those same answers give. It exits 1
// naming the read that failed, and 2 on a usage error.
func runDatabaseGauge(ctx context.Context, args []string, gauge dbgauge.CloudSQL, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("database-gauge", flag.ContinueOnError)
	flags.SetOutput(stderr)
	capture := flags.String("capture", "", "write every answer and capture.json into this empty or absent directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(stderr, "database-gauge: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	var reading dbgauge.Reading
	var err error
	if *capture != "" {
		gauge.PageSize = dbgauge.CapturePageSize
		reading, err = gauge.Capture(ctx, *capture)
	} else {
		reading, err = gauge.Read(ctx)
	}
	if err != nil {
		fmt.Fprintf(stderr, "database-gauge: %v\n", err)
		return 1
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(printedReading{
		ProvisionedBytes: reading.ProvisionedBytes,
		FreeBytes:        reading.FreeBytes,
		ReserveBytes:     reading.ReserveBytes,
		GrowableBytes:    reading.GrowableBytes,
		CurrentCores:     reading.CurrentCores,
		BusyCores:        reading.BusyCores,
		NewestSample:     reading.NewestSample,
		ReadAt:           reading.ReadAt,
	}); err != nil {
		fmt.Fprintf(stderr, "database-gauge: %v\n", err)
		return 1
	}
	return 0
}
