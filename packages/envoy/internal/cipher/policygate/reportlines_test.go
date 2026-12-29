package policygate

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// writtenReport is a report that does not compress, so that it takes several lines, and its lines.
func writtenReport(t *testing.T, size int) ([]byte, []string) {
	t.Helper()
	source := rand.New(rand.NewPCG(1, uint64(size)))
	report := make([]byte, size)
	for i := range report {
		report[i] = byte(source.Uint32())
	}
	var log bytes.Buffer
	if err := WriteReportLines(&log, report); err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(log.String(), "\n")
	return report, lines[:len(lines)-1]
}

func TestReportLinesAreReadBackWhole(t *testing.T) {
	t.Parallel()
	for _, size := range []int{0, 1, reportLineData - 1, 5*reportLineData + 1} {
		report, lines := writtenReport(t, size)
		for i, line := range lines {
			if len(line) > reportLineLimit {
				t.Errorf("%d bytes: line %d is %d bytes, which a container runtime could split", size, i+1, len(line))
			}
		}
		shuffled, timed, moved := slices.Clone(lines), slices.Clone(lines), slices.Clone(lines)
		slices.Reverse(shuffled)
		for i, line := range lines {
			timed[i] = "2026-01-02T03:04:05.000000006Z " + strings.TrimSuffix(line, "\n") + "\r\n"
			head, data, _ := strings.Cut(strings.TrimSuffix(line, "}\n"), `,"data":`)
			moved[i] = `{"data":` + data + "," + head[1:] + "}\n"
		}
		for name, log := range map[string][]string{
			"as written":    lines,
			"shuffled":      shuffled,
			"each twice":    slices.Concat(lines, shuffled),
			"with times":    timed,
			"data first":    moved,
			"one also cut":  slices.Concat([]string{lines[0][:len(lines[0])-10] + "\n"}, lines),
			"between lines": slices.Concat([]string{`{"exit_code":0,"unknown":[]}` + "\n", "policy gate: a warning\n"}, lines, []string{"{\"controls\":11}\n"}),
		} {
			got, err := ReadReportLines(strings.NewReader(strings.Join(log, "")))
			if err != nil || !bytes.Equal(got, report) {
				t.Errorf("%d bytes, %s: read %d bytes, %v", size, name, len(got), err)
			}
		}
	}
}

func TestReportLinesRefuseALogThatLostSome(t *testing.T) {
	t.Parallel()
	_, lines := writtenReport(t, 3*reportLineData)
	if len(lines) != 4 {
		t.Fatalf("the report takes %d lines, want 4", len(lines))
	}
	_, other := writtenReport(t, 3*reportLineData+1)
	// The same line with one character of its data changed is still a line of the report.
	at := strings.Index(lines[1], `"data":"`) + len(`"data":"`)
	swap := "A"
	if lines[1][at:at+1] == swap {
		swap = "B"
	}
	changed := lines[1][:at] + swap + lines[1][at+1:]
	for _, tc := range []struct {
		name string
		log  []string
		want string
	}{
		{"no line", []string{`{"exit_code":0}` + "\n"}, "no line of one, and 0 damaged"},
		{"the first missing", lines[1:], "3 of 4 lines, and 0 damaged; the first that is missing is 1"},
		{"the last missing", lines[:3], "3 of 4 lines, and 0 damaged; the first that is missing is 4"},
		{"one missing and another twice", []string{lines[0], lines[1], lines[1], lines[3]}, "the first that is missing is 3"},
		{"a truncated line", []string{lines[0], lines[1][:9000] + "\n", lines[2], lines[3]}, "3 of 4 lines, and 1 damaged; the first that is missing is 2"},
		{"a line split in two", []string{lines[0], lines[1][:9000] + "\n" + lines[1][9000:], lines[2], lines[3]}, "3 of 4 lines, and 1 damaged"},
		{"two different lines of one number", slices.Concat(lines, []string{changed}), "two different lines 2"},
		{"a changed line", []string{lines[0], changed, lines[2], lines[3]}, "its lines are all there"},
		{"lines of two reports", slices.Concat(lines[:2], other[2:]), "lines of two reports"},
		{"a second report cut short", slices.Concat(lines, []string{other[0][:9000] + "\n"}), "does not name the same report"},
		{"a line cut inside the report's name", slices.Concat(lines, []string{other[0][:40] + "\n"}), "does not name the same report"},
	} {
		got, err := ReadReportLines(strings.NewReader(strings.Join(tc.log, "")))
		if !errors.Is(err, ErrReportLines) || !strings.Contains(err.Error(), tc.want) || got != nil {
			t.Errorf("%s: read %d bytes, %v; want no byte and an error that says %q", tc.name, len(got), err, tc.want)
		}
	}
}
