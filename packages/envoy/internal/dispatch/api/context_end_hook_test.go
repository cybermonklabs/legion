package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// The line a test-hooked server writes when a request's context ends while its handler runs names
// a path that holds a lone carriage return once decoded by the words that stand for such a path,
// and every other path decoded, as it was named before.
func TestTheContextEndLineNamesALoneCRPathByItsWords(t *testing.T) {
	t.Parallel()
	const (
		sideA = "SIDEAAA"
		sideB = "SIDEBBB"
		words = `path="a path that holds a lone carriage return"`
	)
	for _, row := range []struct {
		name   string
		target string
		want   string
		loneCR bool
	}{
		{name: "lone CR", target: "/api/v1/issues/HOOK-1/artifacts/" + sideA + "%0D" + sideB, want: words, loneCR: true},
		{name: "lowercase percent lone CR", target: "/api/v1/issues/HOOK-1/artifacts/" + sideA + "%0d" + sideB, want: words, loneCR: true},
		{name: "trailing lone CR", target: "/api/v1/issues/HOOK-1/artifacts/" + sideA + sideB + "%0D", want: words, loneCR: true},
		{name: "lone CR beside a CRLF", target: "/api/v1/issues/HOOK-1/artifacts/" + sideA + "%0D%0D%0A" + sideB, want: words, loneCR: true},
		{name: "ordinary", target: "/api/v1/issues/HOOK-1/artifacts/plan.md", want: `path=/api/v1/issues/HOOK-1/artifacts/plan.md`},
		{name: "LF", target: "/api/v1/issues/HOOK-1/artifacts/" + sideA + "%0A" + sideB, want: `path="/api/v1/issues/HOOK-1/artifacts/SIDEAAA\nSIDEBBB"`},
		{name: "CRLF", target: "/api/v1/issues/HOOK-1/artifacts/" + sideA + "%0D%0A" + sideB, want: `path="/api/v1/issues/HOOK-1/artifacts/SIDEAAA\r\nSIDEBBB"`},
		{name: "literal backslash-r", target: "/api/v1/issues/HOOK-1/artifacts/" + sideA + "%5Cr" + sideB, want: `path=/api/v1/issues/HOOK-1/artifacts/SIDEAAA\rSIDEBBB`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logged, logger := serverLog()
			s := &server{deps: Deps{TestHooksEnabled: true, Logger: logger}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			handler := s.routeOwnHandler(apiRoute{routeRow: routeRow{
				Method:  http.MethodGet,
				Pattern: "/api/v1/issues/{key}/artifacts/{slug}",
				Handler: func(http.ResponseWriter, *http.Request) { cancel() },
			}})
			request := httptest.NewRequest(http.MethodGet, row.target, nil).WithContext(ctx)
			handler(httptest.NewRecorder(), request)

			logtest.AwaitLogged(t, logged, "the line of the request whose context ended", contextEndLine)
			got := logged.Lines(contextEndLine)
			for _, want := range []string{" method=GET ", " " + row.want + " remote=" + request.RemoteAddr + "\n"} {
				if !strings.Contains(got, want) {
					t.Errorf("context-end line %q does not carry %q", got, want)
				}
			}
			if row.loneCR {
				lower := strings.ToLower(got)
				for _, leak := range []string{strings.ToLower(sideA), strings.ToLower(sideB), "%0d", `\r`} {
					if strings.Contains(lower, leak) {
						t.Errorf("context-end line %q carries %q of the path that holds a lone CR", got, leak)
					}
				}
			}
		})
	}
}
