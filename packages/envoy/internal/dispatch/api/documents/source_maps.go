package documents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type DashboardAssets interface {
	DashboardAsset(ctx context.Context, key string) ([]byte, error)
}

var ErrDashboardAssetNotFound = errors.New("no dashboard build stored the asset")

var sourceMapName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.js\.map$`)

const sourceMapKeyPrefix = "source-maps/"

const (
	MaxSourceMapReads               = 4
	SourceMapReadWait               = 3 * time.Second
	SourceMapStoreReadTimeout       = 3 * time.Second
	sourceMapsBusyRetryAfterSeconds = 1
)

var (
	sourceMapMissingRefusal = apicode.Refusal{Condition: apicode.SourceMapMissing, Code: apicode.SourceMapNotFound}
	sourceMapsBusyRefusal   = apicode.Refusal{Condition: apicode.SourceMapReadsAtCapacity, Code: apicode.SourceMapsBusy}
)

const sourceMapCacheControl = "private, no-cache"

func (s *SourceMaps) Get(w http.ResponseWriter, r *http.Request) {
	if !s.deps.RequireAuthenticated(w, r) {
		return
	}
	file := r.PathValue("file")
	if !sourceMapName.MatchString(file) {
		s.deps.WriteError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("%q names no chunk's source map: a map is named <chunk>.js.map", file))
		return
	}
	if s.deps.DashboardAssets == nil {
		s.deps.WriteError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("this server holds no dashboard build's files, so no source map named %q", file))
		return
	}
	wait, cancel := s.deps.Clock().WithTimeout(r.Context(), SourceMapReadWait)
	err := s.sourceMapReads.Acquire(wait, 1)
	cancel()
	if err != nil {
		if ended := r.Context().Err(); ended != nil {
			s.deps.WriteHandlerError(w, r, ended)
			return
		}
		s.writeSourceMapsBusy(w, r, fmt.Sprintf("%d source map reads run now, the most this server runs at once", MaxSourceMapReads))
		return
	}
	defer s.sourceMapReads.Release(1)
	read, cancelRead := s.deps.Clock().WithTimeout(r.Context(), SourceMapStoreReadTimeout)
	content, err := s.deps.DashboardAssets.DashboardAsset(read, sourceMapKeyPrefix+file)
	pastBound := errors.Is(read.Err(), context.DeadlineExceeded) && r.Context().Err() == nil
	cancelRead()
	if errors.Is(err, ErrDashboardAssetNotFound) {
		s.deps.WriteError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("no dashboard build stored a source map named %q", file))
		return
	}
	if err != nil && pastBound {
		s.writeSourceMapsBusy(w, r, fmt.Sprintf("the store did not answer the read of the source map %q within %s", file, SourceMapStoreReadTimeout))
		return
	}
	if err != nil {
		s.deps.WriteHandlerError(w, r, fmt.Errorf("read the source map %q: %w", file, err))
		return
	}
	sum := sha256.Sum256(content)
	w.Header().Set("Cache-Control", sourceMapCacheControl)
	if s.deps.AnswerNotModified(w, r, `"`+hex.EncodeToString(sum[:])+`"`) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(content)
}

// another build's asset with one (refuseRetainedAssetAtCap in routes/router.go).
func (s *SourceMaps) writeSourceMapsBusy(w http.ResponseWriter, r *http.Request, why string) {
	message := fmt.Sprintf("%s; try again in %d second", why, sourceMapsBusyRetryAfterSeconds)
	s.deps.WriteRetryAfter(w, r, apicode.SourceMapsBusy, sourceMapsBusyRetryAfterSeconds, message)
}
