package handle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle/credential"
)

type Work struct {
	engineevent.EngineRuntimeHandle
	Architect *ArchitectWork
}

type ArchitectWork struct {
	Kind           string                             `json:"architect_kind"`
	RecordRevision int64                              `json:"record_revision"`
	Obligations    []engineevent.EngineWorkObligation `json:"obligations"`
	DeliverySet    *engineevent.EngineWorkDeliverySet `json:"delivery_set"`
	SubOwnerOf     []engineevent.EngineWorkSubOwnerOf `json:"sub_owner_of"`
}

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

func (r *Resolver) read(ctx context.Context, path, subject string, dst any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+path, nil)
	if err != nil {
		return err
	}
	response, err := r.client.Do(request)
	if err != nil {
		return fmt.Errorf("read %s: %w", subject, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("read %s: Dispatch returned HTTP %d", subject, response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(dst); err != nil {
		return fmt.Errorf("decode %s: %w", subject, err)
	}
	return nil
}

func (r *Resolver) Inspect(ctx context.Context, key engineevent.RuntimeHandleKey) (Work, error) {
	var work Work
	if err := r.read(ctx, "/api/v2/runtime-handles/"+url.PathEscape(key), "runtime handle", &work.EngineRuntimeHandle); err != nil {
		return Work{}, err
	}
	if work.State != "open" || work.RuntimeHandle != key {
		return Work{}, runtime.ErrStaleHandle
	}
	return work, nil
}

// InspectArchitect derives the diagnostic start's identity from the same record as its work.
func (r *Resolver) InspectArchitect(ctx context.Context, issue engineevent.IssueKey) (runtime.SessionStart, Work, error) {
	var record struct {
		ArchitectWork
		IssueKey  engineevent.IssueKey   `json:"issue_key"`
		Mode      engineevent.EngineMode `json:"mode"`
		RunEpoch  int64                  `json:"run_epoch"`
		ModeEpoch int64                  `json:"mode_epoch"`
	}
	if err := r.read(ctx, "/api/v2/issues/"+url.PathEscape(issue)+"/work-record", "architect work record", &record); err != nil {
		return runtime.SessionStart{}, Work{}, err
	}
	if record.IssueKey != issue {
		return runtime.SessionStart{}, Work{}, runtime.ErrStaleHandle
	}
	start := runtime.SessionStart{Issue: issue, Role: "architect", Architect: true, Mode: record.Mode, RunEpoch: record.RunEpoch, ModeEpoch: record.ModeEpoch}
	record.Obligations = slices.DeleteFunc(record.Obligations, func(o engineevent.EngineWorkObligation) bool {
		return o.State != "open"
	})
	return start, Work{
		EngineRuntimeHandle: engineevent.EngineRuntimeHandle{IssueKey: issue, Role: start.Role, RunEpoch: start.RunEpoch, ModeEpoch: start.ModeEpoch},
		Architect:           &record.ArchitectWork,
	}, nil
}

func (r *Resolver) Resolve(ctx context.Context, start runtime.SessionStart) (Work, error) {
	if start.Architect {
		current, work, err := r.InspectArchitect(ctx, start.Issue)
		if err != nil {
			return Work{}, err
		}
		if start.Mode != current.Mode || start.RunEpoch != current.RunEpoch || start.ModeEpoch != current.ModeEpoch {
			return Work{}, runtime.ErrStaleHandle
		}
		return work, nil
	}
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
