package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var ArtifactUploadLimitsDescription = RouteDescriptionNumbers.Sprintf(
	"An upload gives 413 CAP_EXCEEDED above %d MiB for Markdown or %d MiB for a file. It also refuses more "+
		"than %d weighted Markdown elements and reports the line that exceeds the bound. A replacement "+
		"above the stored Markdown byte or element limit is refused if it also grows that measure. Formatting "+
		"above %[4]d items in one update gives 413 CAP_EXCEEDED and names the item count.\n\n"+
		"ygo can decode up to %[4]d items in an update. A live document retains items deleted by prior "+
		"versions, so repeated uploads can reach the limit even with small text. When the replacement would "+
		"exceed it and no process may hold its room, Dispatch replaces the stored history with a single "+
		"update. It keeps saved versions, block IDs, anchors and margin records.\n\n"+
		"A multipart picture upload can supply expected_picture_ref with the versioned reference it expects. "+
		"If the upload would give a different reference, Dispatch refuses it before committing any version.\n\n",
	pmdoc.MaxDocumentBytes>>20, maxArtifactBlobSize>>20, pmdoc.MaxDocumentElements, docs.MaxUpdateItems(),
)
