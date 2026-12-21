package api

import (
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	timingViewerFull = "full"
	timingViewerHeld = "held"
	timingValues     = "values"
	timingSeventh    = "seventh"
	timingGeneric    = "generic"
)

var requestTimingPlans = [...]string{timingValues, timingSeventh, timingGeneric}

type requestTimingRow struct {
	name, method, target string
}

type requestTimingKey struct {
	row, viewer, stats, plan string
}

type requestTimingCell struct {
	median  time.Duration
	generic int
}

func timingRecords(input io.Reader, fields int) ([][]string, error) {
	reader := csv.NewReader(input)
	reader.Comma = '\t'
	reader.FieldsPerRecord = fields
	records, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("file has no records")
	}
	return records, nil
}

func readRequestTimingRows(input io.Reader) ([]requestTimingRow, error) {
	records, err := timingRecords(input, 3)
	if err != nil {
		return nil, err
	}
	rows := make([]requestTimingRow, 0, len(records))
	names := make(map[string]bool, len(records))
	for _, record := range records {
		row := requestTimingRow{record[0], record[1], record[2]}
		if strings.TrimSpace(row.name) == "" || names[row.name] {
			return nil, fmt.Errorf("missing or duplicate request name %q", row.name)
		}
		target, err := url.ParseRequestURI(row.target)
		if row.method != http.MethodGet || err != nil || target.IsAbs() || !strings.HasPrefix(target.Path, "/api/") {
			return nil, fmt.Errorf("%s: expected a GET request to an API path, got %s %q", row.name, row.method, row.target)
		}
		names[row.name] = true
		rows = append(rows, row)
	}
	return rows, nil
}

func readRequestTimingCells(input io.Reader, rows []requestTimingRow, stats string) (map[requestTimingKey]requestTimingCell, error) {
	records, err := timingRecords(input, 6)
	if err != nil {
		return nil, err
	}
	cells := make(map[requestTimingKey]requestTimingCell, len(records))
	for _, record := range records {
		key := requestTimingKey{record[0], record[1], record[2], record[3]}
		if _, duplicate := cells[key]; duplicate {
			return nil, fmt.Errorf("duplicate base measurement: %+v", key)
		}
		nanos, err := strconv.ParseInt(record[4], 10, 64)
		if err != nil || nanos <= 0 {
			return nil, fmt.Errorf("invalid base median %q (nanoseconds): %+v", record[4], key)
		}
		var generic int
		if key.plan == timingSeventh {
			generic, err = strconv.Atoi(record[5])
			if err != nil || generic < 0 || generic > 11 {
				return nil, fmt.Errorf("invalid seventh-execution generic count %q: %+v", record[5], key)
			}
		} else if record[5] != "" {
			return nil, fmt.Errorf("generic count is only for the seventh execution: %+v", key)
		}
		cells[key] = requestTimingCell{time.Duration(nanos), generic}
	}
	for _, row := range rows {
		for _, viewer := range []string{timingViewerFull, timingViewerHeld} {
			for _, plan := range requestTimingPlans {
				key := requestTimingKey{row.name, viewer, stats, plan}
				if _, ok := cells[key]; !ok {
					return nil, fmt.Errorf("missing base measurement: %+v", key)
				}
			}
		}
	}
	if want := len(rows) * 2 * len(requestTimingPlans); len(cells) != want {
		return nil, fmt.Errorf("base has %d cells, wanted exactly %d for the request rows and %s statistics", len(cells), want, stats)
	}
	return cells, nil
}

func writeRequestTimingCells(output io.Writer, rows []requestTimingRow, stats string, cells map[requestTimingKey]requestTimingCell) error {
	writer := csv.NewWriter(output)
	writer.Comma = '\t'
	for _, row := range rows {
		for _, viewer := range []string{timingViewerFull, timingViewerHeld} {
			for _, plan := range requestTimingPlans {
				key := requestTimingKey{row.name, viewer, stats, plan}
				cell, ok := cells[key]
				if !ok || cell.median <= 0 {
					return fmt.Errorf("missing measurement: %+v", key)
				}
				generic := ""
				if plan == timingSeventh {
					generic = strconv.Itoa(cell.generic)
				}
				if err := writer.Write([]string{row.name, viewer, stats, plan, strconv.FormatInt(cell.median.Nanoseconds(), 10), generic}); err != nil {
					return err
				}
			}
		}
	}
	writer.Flush()
	return writer.Error()
}

func TestRequestTimingDataRefusesMissingMeasurements(t *testing.T) {
	rows, err := readRequestTimingRows(strings.NewReader("issue-list\tGET\t/api/v2/issues?limit=20\n"))
	if err != nil || len(rows) != 1 || rows[0].target != "/api/v2/issues?limit=20" {
		t.Fatalf("read request rows: %v, %v", rows, err)
	}
	for _, input := range []string{"", "issues\tGET\t\n", "issues\tGET\t/api/v2/issues\nissues\tGET\t/api/v1/issues\n"} {
		if _, err := readRequestTimingRows(strings.NewReader(input)); err == nil {
			t.Errorf("accepted incomplete or ambiguous request rows %q", input)
		}
	}

	const cells = "issue-list\tfull\tgood\tvalues\t1000\t\n" +
		"issue-list\tfull\tgood\tseventh\t2200\t4\n" +
		"issue-list\tfull\tgood\tgeneric\t3000\t\n" +
		"issue-list\theld\tgood\tvalues\t800\t\n" +
		"issue-list\theld\tgood\tseventh\t1700\t0\n" +
		"issue-list\theld\tgood\tgeneric\t2500\t\n"
	base, err := readRequestTimingCells(strings.NewReader(cells), rows, "good")
	if err != nil {
		t.Fatal(err)
	}
	full := base[requestTimingKey{"issue-list", "full", "good", "seventh"}]
	if full.median != 2200*time.Nanosecond || full.generic != 4 {
		t.Fatalf("full seventh cell = %+v, want 2200ns and 4 generic runs", full)
	}
	var written strings.Builder
	if err := writeRequestTimingCells(&written, rows, "good", base); err != nil || written.String() != cells {
		t.Fatalf("write cells: %v, got %q, want %q", err, written.String(), cells)
	}
	for _, tc := range []struct{ name, stats, cells string }{
		{"empty file", "good", ""},
		{"missing held generic", "good", strings.TrimSuffix(cells, "issue-list\theld\tgood\tgeneric\t2500\t\n")},
		{"empty median", "good", strings.Replace(cells, "\t2500\t", "\t\t", 1)},
		{"zero median", "good", strings.Replace(cells, "\t2500\t", "\t0\t", 1)},
		{"empty generic count", "good", strings.Replace(cells, "\t2200\t4\n", "\t2200\t\n", 1)},
		{"wrong statistics state", "lagging", cells},
		{"duplicate cell", "good", cells + strings.SplitAfterN(cells, "\n", 2)[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := readRequestTimingCells(strings.NewReader(tc.cells), rows, tc.stats); err == nil {
				t.Fatal("accepted incomplete or ambiguous base measurements")
			}
		})
	}
}
