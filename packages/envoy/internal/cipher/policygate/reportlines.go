package policygate

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// containerd splits a log line at 16 KiB, a log store cuts a longer entry, and a log can lose, repeat
// or reorder lines. So a report that travels through a log goes as numbered lines, each short enough
// to stay whole, and is read back only if every one of them is there.
const (
	reportLineLimit = 15_000
	reportLineData  = 10_000 // Bytes before base64, which makes 13,336 characters of them.
	reportSizeLimit = 256 << 20
)

// ErrReportLines is a log that does not hold one whole report.
var ErrReportLines = errors.New("the log does not hold one whole report")

type reportLine struct {
	Report string `json:"gate_report"` // The SHA-256 of the whole report, in hexadecimal.
	Part   int    `json:"part"`        // From 1.
	Of     int    `json:"of"`
	Data   []byte `json:"data"` // This part of the report, compressed as a whole by gzip.
}

// WriteReportLines writes report to w as numbered lines.
func WriteReportLines(w io.Writer, report []byte) error {
	var packed bytes.Buffer
	zip := gzip.NewWriter(&packed)
	if _, err := zip.Write(report); err != nil {
		return err
	}
	if err := zip.Close(); err != nil {
		return err
	}
	sum := sha256.Sum256(report)
	line := reportLine{Report: hex.EncodeToString(sum[:]), Of: (packed.Len() + reportLineData - 1) / reportLineData}
	for packed.Len() != 0 {
		line.Part++
		line.Data = packed.Next(reportLineData)
		text, err := json.Marshal(line)
		if err != nil {
			return err
		}
		if len(text) >= reportLineLimit {
			return fmt.Errorf("line %d of the report is %d bytes", line.Part, len(text))
		}
		if _, err := w.Write(append(text, '\n')); err != nil {
			return err
		}
	}
	return nil
}

// ReadReportLines reads the report that WriteReportLines wrote from a log, in whatever order the log
// holds its lines and however often it repeats one. Other lines are passed over. It returns
// ErrReportLines, and no part of the report, if the log has no undamaged copy of one of the lines, if
// two lines disagree, if the log holds a line of another report, or if the whole is not what was
// written.
func ReadReportLines(log io.Reader) ([]byte, error) {
	var first reportLine
	parts := make(map[int][]byte)
	var damaged [][]byte
	lines := bufio.NewReader(log)
	for {
		text, err := lines.ReadBytes('\n')
		at := bytes.Index(text, []byte(`{"gate_report"`))
		if at < 0 && bytes.Contains(text, []byte(`"gate_report"`)) {
			// A log store can write the keys in another order.
			at = max(bytes.IndexByte(text, '{'), 0)
		}
		if at >= 0 {
			text = text[at:] // A log can put the time before each line.
			var line reportLine
			switch {
			case json.Unmarshal(text, &line) != nil || len(line.Report) != hex.EncodedLen(sha256.Size) || line.Part < 1 || line.Part > line.Of || len(line.Data) == 0:
				damaged = append(damaged, text)
			case first.Report == "":
				first = line
				parts[line.Part] = line.Data
			case line.Report != first.Report || line.Of != first.Of:
				return nil, fmt.Errorf("%w: it holds lines of two reports", ErrReportLines)
			case parts[line.Part] != nil && !bytes.Equal(parts[line.Part], line.Data):
				return nil, fmt.Errorf("%w: it holds two different lines %d", ErrReportLines, line.Part)
			default:
				parts[line.Part] = line.Data
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the log: %w", err)
		}
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: it holds no line of one, and %d damaged", ErrReportLines, len(damaged))
	}
	if len(parts) != first.Of {
		missing := 1
		for parts[missing] != nil {
			missing++
		}
		return nil, fmt.Errorf("%w: it holds %d of %d lines, and %d damaged; the first that is missing is %d", ErrReportLines, len(parts), first.Of, len(damaged), missing)
	}
	for _, text := range damaged {
		if !bytes.Contains(text, []byte(first.Report)) {
			return nil, fmt.Errorf("%w: it holds a damaged line that does not name the same report", ErrReportLines)
		}
	}
	var packed bytes.Buffer
	for part := 1; part <= first.Of; part++ {
		packed.Write(parts[part])
	}
	zip, err := gzip.NewReader(&packed)
	if err != nil {
		return nil, fmt.Errorf("%w: its lines are all there and do not unpack: %w", ErrReportLines, err)
	}
	report, err := io.ReadAll(io.LimitReader(zip, reportSizeLimit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: its lines are all there and do not unpack: %w", ErrReportLines, err)
	}
	if len(report) > reportSizeLimit {
		return nil, fmt.Errorf("%w: it unpacks to more than %d bytes", ErrReportLines, reportSizeLimit)
	}
	if sum := sha256.Sum256(report); hex.EncodeToString(sum[:]) != first.Report {
		return nil, fmt.Errorf("%w: its lines are all there and are not the report that was written", ErrReportLines)
	}
	return report, nil
}
