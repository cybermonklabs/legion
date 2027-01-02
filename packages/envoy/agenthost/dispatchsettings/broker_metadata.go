package dispatchsettings

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	metadataHostVar      = "GCE_METADATA_HOST"
	defaultMetadataHost  = "metadata.google.internal"
	metadataIdentityPath = "/computeMetadata/v1/instance/service-accounts/default/identity"
	metadataTimeout      = 10 * time.Second
)

var metadataHTTP = &http.Client{
	Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type metadataSource struct {
	audience string
	env      Env
}

func metadataIdentity(audience string, env Env) subjectSource {
	return &metadataSource{audience: audience, env: env}
}

func (m *metadataSource) host() string { return m.env.trimmed(metadataHostVar) }

func (m *metadataSource) read(ctx context.Context) (subjectToken, error) {
	host := m.host()
	named := "the metadata server " + metadataHostVar + " names"
	if host == "" {
		host = defaultMetadataHost
		named = "the metadata server at " + defaultMetadataHost
	}
	url := "http://" + host + metadataIdentityPath + "?audience=" + hookkit.EncodeURIComponent(m.audience) + "&format=full"
	status, body, err := metadataGet(ctx, url)
	if err != nil {
		return subjectToken{}, errors.New(named + " could not be reached: " + errorClass(err))
	}
	if status < 200 || status > 299 {
		return subjectToken{}, errors.New(named + " answered HTTP " + itoa(status))
	}
	token := hookkit.TrimJS(body)
	if token == "" {
		return subjectToken{}, errors.New(named + " answered an empty identity token")
	}
	return subjectToken{token: token, tokenType: subjectTokenTypeGoogle}, nil
}

func metadataGet(parent context.Context, url string) (int, string, error) {
	parsed, err := hookkit.ParseURL(url, nil)
	if err != nil {
		return 0, "", &codedError{message: "Invalid URL", code: "ERR_INVALID_URL", name: "TypeError"}
	}
	ctx, cancel := context.WithTimeout(parent, metadataTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.Href(), nil)
	if err != nil {
		return 0, "", &codedError{message: "Invalid URL", code: "ERR_INVALID_URL", name: "TypeError"}
	}
	request.Header.Set("Metadata-Flavor", "Google")
	response, err := metadataHTTP.Do(request)
	if err != nil {
		return 0, "", nodeRequestFailure(parent, ctx, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes))
	if err == nil {
		_, err = io.Copy(io.Discard, response.Body)
	}
	if err != nil {
		return 0, "", nodeRequestFailure(parent, ctx, err)
	}
	return response.StatusCode, decodeUTF8(raw), nil
}

func nodeRequestFailure(parent, ctx context.Context, err error) error {
	switch {
	case parent.Err() != nil:
		return &codedError{message: "The operation was aborted", code: "ABORT_ERR", name: "AbortError"}
	case ctx.Err() != nil:
		return &codedError{message: "no answer within 10000 ms", code: "ETIMEDOUT"}
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		code := "EAI_AGAIN"
		if dns.IsNotFound {
			code = "ENOTFOUND"
		}
		return &codedError{message: err.Error(), code: code, syscall: "getaddrinfo"}
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		code := "ECONNREFUSED"
		var errno syscall.Errno
		if errors.As(err, &errno) {
			if name := hookkitErrno(errno); name != "" {
				code = name
			}
		}
		return &codedError{message: err.Error(), code: code, syscall: "connect"}
	}
	return &codedError{message: "socket hang up", code: "ECONNRESET"}
}

func hookkitErrno(errno syscall.Errno) string {
	switch errno {
	case syscall.ECONNREFUSED:
		return "ECONNREFUSED"
	case syscall.EHOSTUNREACH:
		return "EHOSTUNREACH"
	case syscall.ENETUNREACH:
		return "ENETUNREACH"
	case syscall.ETIMEDOUT:
		return "ETIMEDOUT"
	}
	return ""
}

func (m *metadataSource) describe() string {
	named := machineAudienceOf
	if hookkit.IsCleanURL(m.audience) {
		named = m.audience
	}
	if m.host() == "" {
		return "this machine's Google identity token for " + named
	}
	return "this machine's Google identity token for " + named + " (" + metadataHostVar + " names the metadata server)"
}
