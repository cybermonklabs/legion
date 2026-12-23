package handle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle/credential"
)

type Work = engineevent.EngineRuntimeHandle

type Resolver struct {
	base   string
	client http.Client
}

func New(base, tokenFile string) *Resolver {
	return &Resolver{
		base: strings.TrimRight(base, "/"),
		client: http.Client{
			Transport: credential.Transport(tokenFile),
			Timeout:   20 * time.Second,
			// A handle must never cause the credential to leave its Dispatch origin.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (r *Resolver) Inspect(ctx context.Context, key engineevent.RuntimeHandleKey) (Work, error) {
	var work Work
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+"/api/v2/runtime-handles/"+url.PathEscape(key), nil)
	if err != nil {
		return work, err
	}
	response, err := r.client.Do(request)
	if err != nil {
		return work, fmt.Errorf("read runtime handle: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return work, fmt.Errorf("read runtime handle: Dispatch returned HTTP %d", response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&work); err != nil {
		return Work{}, fmt.Errorf("decode runtime handle: %w", err)
	}
	if work.State != "open" || work.RuntimeHandle != key {
		return Work{}, runtime.ErrStaleHandle
	}
	return work, nil
}

func (r *Resolver) Resolve(ctx context.Context, start runtime.SessionStart) (Work, error) {
	work, err := r.Inspect(ctx, start.RuntimeHandle)
	if err != nil {
		return Work{}, err
	}
	if work.IssueKey != start.Issue || work.Role != start.Role || work.RequestID != start.RequestID ||
		work.RunEpoch != start.RunEpoch || work.ModeEpoch != start.ModeEpoch {
		return Work{}, runtime.ErrStaleHandle
	}
	return work, nil
}
