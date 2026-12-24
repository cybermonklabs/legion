package handle

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/sjawhar/envoy/engineevent"
)

var key = regexp.MustCompile(`^rh_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func ValidKey(handle string) bool { return key.MatchString(handle) }

type Work = engineevent.EngineRuntimeHandle

type Reader interface {
	RuntimeHandle(ctx context.Context, handle string) (engineevent.EngineRuntimeHandle, error)
}

type Request struct {
	Issue, Role, RequestID, RuntimeHandle string
	RunEpoch, ModeEpoch                   int64
}

var ErrStale = errors.New("the runtime handle names other work than its session request")

func Resolve(ctx context.Context, read Reader, request Request) (Work, error) {
	work, err := read.RuntimeHandle(ctx, request.RuntimeHandle)
	if err != nil {
		return Work{}, err
	}
	if work.RuntimeHandle != request.RuntimeHandle || work.IssueKey != request.Issue || work.Role != request.Role ||
		work.RequestID != request.RequestID || work.RunEpoch != request.RunEpoch || work.ModeEpoch != request.ModeEpoch {
		return Work{}, fmt.Errorf("%w: handle %s of %s answers issue %s, role %s, request %s at run %d, mode epoch %d", ErrStale,
			request.RuntimeHandle, request.RequestID, work.IssueKey, work.Role, work.RequestID, work.RunEpoch, work.ModeEpoch)
	}
	return work, nil
}
