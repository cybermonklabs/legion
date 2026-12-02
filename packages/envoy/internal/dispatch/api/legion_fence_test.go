package api

// legion_fence_test.go holds the Legion fence's request check and its raise and read routes
// (dispatch://INFRA-7307, legion_fence.go) to what the spec's R1 and R2 say of them.

import (
	"bufio"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestTheLegionEpochHeaderParses holds parseLegionEpoch to the header's grammar (plan C3), one row
// each, on a write of the FENCEA daemon: each request is read off the wire by net/http
// (http.ReadRequest), so a value is what net/http's own trim of a field line leaves. FENCEA/1,
// FENCEA/2 with a space before and after it, and FENCEA/9223372036854775807 take; no field line is
// a write that names no epoch; and every other value, two field lines, and another project's
// epoch on a FENCEA session each give 400 EPOCH_INPUT.
func TestTheLegionEpochHeaderParses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lines []string
		// epoch is what the header names, and named whether it names one; refused is a row
		// parseLegionEpoch answers EPOCH_INPUT.
		epoch   int64
		named   bool
		refused bool
	}{
		{name: "FENCEA/1", lines: []string{"FENCEA/1"}, epoch: 1, named: true},
		{name: "FENCEA/2 with a space before and after it", lines: []string{"  FENCEA/2 "}, epoch: 2, named: true},
		{name: "the largest epoch int64 holds", lines: []string{"FENCEA/9223372036854775807"}, epoch: 9223372036854775807, named: true},
		{name: "no field line", lines: nil},
		{name: "an empty value", lines: []string{""}, refused: true},
		{name: "epoch 0", lines: []string{"FENCEA/0"}, refused: true},
		{name: "a negative epoch", lines: []string{"FENCEA/-1"}, refused: true},
		{name: "a sign", lines: []string{"FENCEA/+1"}, refused: true},
		{name: "a leading zero", lines: []string{"FENCEA/01"}, refused: true},
		{name: "an epoch that is no number", lines: []string{"FENCEA/x"}, refused: true},
		{name: "no slash", lines: []string{"FENCEA2"}, refused: true},
		{name: "a second slash", lines: []string{"FENCEA/1/2"}, refused: true},
		{name: "an inner space", lines: []string{"FENCEA /1"}, refused: true},
		{name: "a lower-case project", lines: []string{"fencea/1"}, refused: true},
		{name: "a project of one character", lines: []string{"F/1"}, refused: true},
		{name: "a project over ten characters", lines: []string{"FENCEABCDEFG/1"}, refused: true},
		{name: "an epoch past int64", lines: []string{"FENCEA/9223372036854775808"}, refused: true},
		{name: "two field lines", lines: []string{"FENCEA/1", "FENCEA/2"}, refused: true},
		{name: "a comma list", lines: []string{"FENCEA/1, FENCEA/2"}, refused: true},
		{name: "another project's epoch", lines: []string{"FENCEB/2"}, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var wire strings.Builder
			wire.WriteString("PATCH /api/v1/issues/FENCEA-1 HTTP/1.1\r\nHost: dispatch.example\r\n")
			for _, line := range row.lines {
				wire.WriteString("Legion-Epoch:" + line + "\r\n")
			}
			wire.WriteString("\r\n")
			request, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire.String())))
			if err != nil {
				t.Fatalf("read the request off the wire: %v", err)
			}
			epoch, named, err := parseLegionEpoch(request.Header, fenceTestProject)
			if row.refused {
				var refusal *apiError
				if !errors.As(err, &refusal) || refusal.code != apicode.EpochInput {
					t.Fatalf("%q answered epoch %d, named %v, error %v, want 400 EPOCH_INPUT", row.lines, epoch, named, err)
				}
				return
			}
			if err != nil || epoch != row.epoch || named != row.named {
				t.Fatalf("%q answered epoch %d, named %v, error %v, want epoch %d, named %v", row.lines, epoch, named, err, row.epoch, row.named)
			}
		})
	}
}
