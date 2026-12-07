package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// sendOwnWrite keeps the row of a write whose answer is a 5xx or was lost, since that write may
// have landed (own_status_write.go). The route's log and answer must keep that uncertainty, as they
// do for KEY_COMMITTED: neither may say that Dispatch refused the write or that nothing was written.
func TestAStatusWriteThatMayHaveLandedClaimsNeitherARefusalNorNoWrite(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(*statusRecorder)
		status  int
		code    string
		cause   string
		written bool
	}{
		{name: "an answer lost after Dispatch wrote the status", set: func(s *statusRecorder) {
			s.lostStatusAnswer = errors.New("read the status write answer: unexpected EOF")
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", cause: "unexpected EOF", written: true},
		{name: "a 5xx of Dispatch", set: func(s *statusRecorder) {
			s.err = &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "the server failed after its commit"}
		}, status: http.StatusBadGateway, code: "INTERNAL", cause: "the server failed after its commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			tc.set(statuses)
			answer := refused(t, setStatusOfChild(h, h.controllerSession(), "todo", 4), tc.status, tc.code)
			if tc.written {
				if got := statuses.issues[statusChild]; got.Status != "todo" || got.LastSeq != 5 {
					t.Fatalf("Dispatch shows %+v, want the todo written at sequence 5", got)
				}
			}
			if strings.Contains(answer, "refused") {
				t.Fatalf("the answer says %q: it claims Dispatch refused a write that may have landed", answer)
			}
			if lines := statusLines(t, h, statusNotWrittenLine); len(lines) != 0 {
				t.Fatalf("the log claims that a write which may have landed was not written: %v", lines)
			}
			if lines := statusLines(t, h, statusWrittenLine); len(lines) != 0 {
				t.Fatalf("the log claims that a write of unknown outcome was written: %v", lines)
			}
			line := oneStatusLine(t, h, statusWriteUnsettled)
			if line["code"] != tc.code || line["issue"] != statusChild || line["sequence"] != "4" || !strings.Contains(line["error"], tc.cause) {
				t.Fatalf("the line of the unsettled write = %v, want code %s, issue %s, sequence 4 and the cause %q", line, tc.code, statusChild, tc.cause)
			}
			if got := askerRows(t, h, statusChild); !slices.Equal(got, []string{`(4,todo,controller,"")`}) {
				t.Fatalf("the askers of %s = %q, want the controller's row kept", statusChild, got)
			}
		})
	}
}
