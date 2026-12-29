package secrets

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"strconv"
)

// mintCallMessage is the line the broker writes for each answer GitHub gives one of its own App
// calls, success or failure. agent-infra's github-quota-seen metric counts it by App and
// installation (INFRA-3663), so its fields are the ones that metric reads.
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

// writeMintCallLine writes mintCallMessage for response. limited is the broker's own rate rule
// (rateLimited) for an answer the call did not want; the line names it as rate_limited, which
// agent-infra's refusal metric counts.
func writeMintCallLine(request *http.Request, response *http.Response, limited bool) {
	line, _ := request.Context().Value(mintCallKey{}).(mintCallLine)
	attrs := []slog.Attr{slog.String("path", request.URL.Path), slog.Int("status", response.StatusCode)}
	if line.app != "" {
		attrs = append(attrs, slog.String("app", line.app))
	}
	if line.installation != "" {
		attrs = append(attrs, slog.String("installation", line.installation))
	}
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
	if limited && response.StatusCode != http.StatusTooManyRequests {
		attrs = append(attrs, slog.Bool("rate_limited", true))
	}
	cmp.Or(line.log, slog.Default()).LogAttrs(request.Context(), slog.LevelInfo, mintCallMessage, attrs...)
}
