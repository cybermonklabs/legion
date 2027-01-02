package wirekit

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
	"github.com/cybermonklabs/legion/dispatch/internal/files"
	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
	"github.com/cybermonklabs/legion/dispatch/internal/podview"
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
