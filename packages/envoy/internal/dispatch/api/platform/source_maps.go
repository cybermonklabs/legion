package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var ErrDashboardAssetNotFound = errors.New("no dashboard build stored the asset")

var sourceMapName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.js\.map$`)

const (
	sourceMapKeyPrefix = "source-maps/"
	sourceMapPath      = "/assets/"
	sourceMapSuffix    = ".js.map"
	sourceMapWildcard  = "chunk"
)

const (
	MaxSourceMapReads               = 4
	sourceMapReadWait               = 3 * time.Second
	sourceMapStoreReadTimeout       = 3 * time.Second
	sourceMapsBusyRetryAfterSeconds = 1
)

var (
	sourceMapMissingRefusal = apicode.Refusal{Condition: apicode.SourceMapMissing, Code: apicode.SourceMapNotFound}
	sourceMapsBusyRefusal   = apicode.Refusal{Condition: apicode.SourceMapReadsAtCapacity, Code: apicode.SourceMapsBusy}
)

const sourceMapCacheControl = "private, no-cache"

// SourceMapRoute answers GET /assets/<chunk>.js.map, the source map of the dashboard script
// /assets/<chunk>.js. The router serves it among the files of the dashboard, so it is no row of the
// API's table, and it stands behind every gate that holds an API read: the script is public, its map is not.
func SourceMapRoute(s *core.Server) core.ApiRoute {
	return core.ApiRoute{
		RouteRow: core.RouteRow{
			Method: http.MethodGet, Pattern: sourceMapPath + "{" + sourceMapWildcard + "}" + sourceMapSuffix,
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Read: core.ReadNoHistory,
			Handler: (&Server{Server: s}).getSourceMap,
			Shape: core.RouteShape{
				Status: http.StatusOK,
				Opaque: "a source map is the JSON the web build wrote (Source Map Revision 3), stored and written as it stands",
			},
			Refusals: []apicode.Refusal{
				core.UndeclaredKeyRefusal,
				{Condition: apicode.SourceMapNameHoldsNUL, Code: apicode.NULCharacter},
				{Condition: apicode.SourceMapNameNotUTF8, Code: apicode.InvalidUTF8},
				sourceMapMissingRefusal, sourceMapsBusyRefusal,
			},
		},
		Version: core.ApiV2, Columns: true,
	}
}

// NamesSourceMap says whether r reads SourceMapRoute.
func NamesSourceMap(r *http.Request) bool {
	name, below := strings.CutPrefix(r.URL.Path, sourceMapPath)
	return below && strings.HasSuffix(name, sourceMapSuffix) && !strings.Contains(name, "/") &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead)
}

func (s *Server) getSourceMap(w http.ResponseWriter, r *http.Request) {
	file := strings.TrimPrefix(r.URL.Path, sourceMapPath)
	if refusal := core.UnstorableText("path parameter "+sourceMapWildcard, file); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if !sourceMapName.MatchString(file) {
		core.WriteError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("%q names no chunk's source map: a map is named <chunk>.js.map", file))
		return
	}
	if s.Deps.DashboardAssets == nil {
		core.WriteError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("this server holds no dashboard build's files, so no source map named %q", file))
		return
	}
	wait, cancel := s.Clock().WithTimeout(r.Context(), sourceMapReadWait)
	err := s.SourceMapReads.Acquire(wait, 1)
	cancel()
	if err != nil {
		if ended := r.Context().Err(); ended != nil {
			s.WriteHandlerError(w, r, ended)
			return
		}
		s.writeSourceMapsBusy(w, r, fmt.Sprintf("%d source map reads run now, the most this server runs at once", MaxSourceMapReads))
		return
	}
	defer s.SourceMapReads.Release(1)
	read, cancelRead := s.Clock().WithTimeout(r.Context(), sourceMapStoreReadTimeout)
	content, err := s.Deps.DashboardAssets.DashboardAsset(read, sourceMapKeyPrefix+file)
	pastBound := errors.Is(read.Err(), context.DeadlineExceeded) && r.Context().Err() == nil
	cancelRead()
	if errors.Is(err, ErrDashboardAssetNotFound) {
		core.WriteError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("no dashboard build stored a source map named %q", file))
		return
	}
	if err != nil && pastBound {
		s.writeSourceMapsBusy(w, r, fmt.Sprintf("the store did not answer the read of the source map %q within %s", file, sourceMapStoreReadTimeout))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the source map %q: %w", file, err))
		return
	}
	sum := sha256.Sum256(content)
	w.Header().Set("Cache-Control", sourceMapCacheControl)
	if core.AnswerNotModified(w, r, `"`+hex.EncodeToString(sum[:])+`"`) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(content)
}

func (s *Server) writeSourceMapsBusy(w http.ResponseWriter, r *http.Request, why string) {
	busy := core.Errorf(apicode.SourceMapsBusy, "%s; try again in %d second", why, sourceMapsBusyRetryAfterSeconds)
	busy.RetryAfter = sourceMapsBusyRetryAfterSeconds
	s.WriteHandlerError(w, r, busy)
}
