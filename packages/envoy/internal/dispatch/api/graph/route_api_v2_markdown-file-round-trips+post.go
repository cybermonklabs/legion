package graph

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/markdown-file-round-trips", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Description: fmt.Sprintf("The markdown Dispatch would store for file, base64, the bytes of a file an upload "+
			"sends as its file part and Dispatch stores as a markdown document: the checks, the parse and the render "+
			"the upload of that file makes of its bytes alone, answered 200 markdown. The route writes nothing and "+
			"reads no row. A body naming no file asks about an empty file. It refuses and answers as POST "+
			"/api/v2/markdown-round-trips does, new_document and the response header %s included, except that the "+
			"bytes are checked as a file's, in the words the upload refuses its file with: 400 NUL_CHARACTER for a "+
			"file holding U+0000 and 400 INVALID_UTF8 for one holding a byte that is not UTF-8. The body may hold %d "+
			"bytes, the largest file one document holds as base64; past that it is 413 REQUEST_TOO_LARGE, which "+
			"carries no such header.",
			contracts.TextRefusalHeader, FileRoundTripLimit),
		Handler:  (&Server{Server: s}).postFileRoundTripV2,
		Resource: "markdown-file-round-trips", Kind: routing.KindComputation, DelegationRead: true,
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: FileRoundTripInput{}, TextChecked: true},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: MarkdownRoundTripResponse{}},
		Scope:     routing.ScopeNoWrite,
		BodyLimit: FileRoundTripBodyLimit,
		Refusals: core.MarkdownWriteRefusals(core.UndeclaredKeyRefusal,
			apicode.Refusal{Condition: apicode.RoundTripTextHoldsNUL, Code: apicode.NULCharacter},
			apicode.Refusal{Condition: apicode.RoundTripFileNotUTF8, Code: apicode.InvalidUTF8}),
		Going: goingapi.Declared{LeftOut: "POST /api/v2/markdown-round-trips makes the same check of a file, and one act takes one name"},
	}
})
