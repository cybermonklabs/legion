package report

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
)

// WriteCases joins the reports that the Go test binaries of the run's go-tests stage left, each at
// its row's Cases, into one JUnit report at path. It writes none where one of them left none, or
// where the run did not pass and no report holds a failed case: Bazel then writes the target's
// report, whose one case fails with the target.
func (r Run) WriteCases(path string) error {
	var reports []string
	for _, row := range r.Rows {
		if row.Stage == "go-tests" && row.Fault == "" && !slices.Contains(reports, row.Cases) {
			reports = append(reports, row.Cases)
		}
	}
	if len(reports) == 0 {
		return nil
	}
	explained := !r.Interrupted && r.ExitCode() == 0
	var suites bytes.Buffer
	for _, name := range reports {
		data, err := os.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		var cases struct {
			XMLName xml.Name `xml:"testsuites"`
			Suites  []struct {
				Failures int `xml:"failures,attr"`
				Errors   int `xml:"errors,attr"`
			} `xml:"testsuite"`
			Body []byte `xml:",innerxml"`
		}
		if err := xml.Unmarshal(data, &cases); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		suites.Write(cases.Body)
		for _, suite := range cases.Suites {
			explained = explained || suite.Failures+suite.Errors > 0
		}
	}
	if !explained {
		return nil
	}
	return os.WriteFile(path, slices.Concat([]byte("<testsuites>"), suites.Bytes(), []byte("</testsuites>\n")), 0o666)
}
