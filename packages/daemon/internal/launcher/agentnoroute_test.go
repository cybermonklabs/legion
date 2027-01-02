package launcher

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAReportThatFindsNoRouteHoldsTheNextStartUntilDispatchTakesIt(t *testing.T) {
	t.Parallel()
	const noRoute = `{"code":"NO_ROUTE","error":"no route for the report"}`
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request){
		"an answer that names the key": answers(http.StatusNotFound, noRoute),
		"an answer that names no key":  unnamed(http.StatusNotFound, noRoute),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			board := newReportBoard(t)
			board.answer = answer
			m := managerWithReport(t, board.podWithLogin(t))
			ctx, done := context.WithTimeout(t.Context(), 3*time.Second)
			defer done()
			if why := m.waitForReports(ctx, startMark{}); !strings.Contains(why, "404 NO_ROUTE: no route for the report") {
				t.Errorf("the next start waits for %q, want the missing route", why)
			}
			if answer, err := answerOnDisk(m.cfg, m.role); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the file of the answer has %+v (%v), want none", answer, err)
			}
			board.answersWith(answers(http.StatusOK, receiptOfLeft))
			if why := m.waitForReports(t.Context(), startMark{}); why != "" {
				t.Errorf("Dispatch has the route again, and the next start waits for %q", why)
			}
			if answer, err := answerOnDisk(m.cfg, m.role); err != nil || answer.Body != receiptOfLeft {
				t.Errorf("the file of the answer has %+v (%v), want the receipt", answer, err)
			}
		})
	}
}
