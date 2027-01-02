package wirekit

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
)

const (
	PodViewReadBound = podview.SeriesTimeout + httpanswer.OwnBoundMargin

	FileOpenReadBound = files.OpenTimeout + httpanswer.OwnBoundMargin
)

func DeclareReadBoundAtCut(w http.ResponseWriter, r *http.Request, bound time.Duration) bool {
	if _, atCut := asof.CutFrom(r.Context()); !atCut {
		return false
	}
	httpanswer.DeclareReadBound(w, bound)
	return true
}
