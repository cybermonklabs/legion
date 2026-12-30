package secrets

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// mintCallMessage records a GitHub App answer that did not produce a quota refusal.
const mintCallMessage = "broker: GitHub answered a mint call"

type mintCallKey struct{}

type mintCallLine struct {
	log               *slog.Logger
	app, installation string
}

// withMintCallLine names the App and the installation of the GitHub calls made under ctx. An
// empty app or a zero installation keeps the one ctx already names.
func withMintCallLine(ctx context.Context, log *slog.Logger, app string, installation int64) context.Context {
	line, _ := ctx.Value(mintCallKey{}).(mintCallLine)
	line.log = log
	line.app = cmp.Or(app, line.app)
	if installation > 0 {
		line.installation = strconv.FormatInt(installation, 10)
	}
	return context.WithValue(ctx, mintCallKey{}, line)
}

func logGitHubMintAnswer(request *http.Request, response *http.Response, budget, app string, body []byte, whole bool, now time.Time) {
	line, _ := request.Context().Value(mintCallKey{}).(mintCallLine)
	log := cmp.Or(line.log, slog.Default())
	path := request.URL.Path
	attrs := []slog.Attr{slog.String("path", path)}
	for _, header := range []struct{ field, name string }{{"ratelimit_remaining", "X-RateLimit-Remaining"}, {"ratelimit_reset", "X-RateLimit-Reset"}} {
		if n, err := strconv.ParseInt(response.Header.Get(header.name), 10, 64); err == nil {
			attrs = append(attrs, slog.Int64(header.field, n))
		}
	}
	if resource := response.Header.Get("X-RateLimit-Resource"); resource != "" {
		attrs = append(attrs, slog.String("ratelimit_resource", resource))
	}
	if after := response.Header.Get("Retry-After"); after != "" {
		attrs = append(attrs, slog.String("retry_after", after))
	}
	if githubrate.LogRefusal(log, budget, app, path, response.StatusCode, response.Header, body, whole, now, attrs...) {
		return
	}
	attrs = append(attrs, slog.Int("status", response.StatusCode), slog.Int64("observed_timestamp_seconds", now.Unix()))
	if line.app != "" {
		attrs = append(attrs, slog.String("app", line.app))
	}
	if line.installation != "" {
		attrs = append(attrs, slog.String("installation", line.installation))
	}
	log.LogAttrs(request.Context(), slog.LevelInfo, mintCallMessage, attrs...)
}
