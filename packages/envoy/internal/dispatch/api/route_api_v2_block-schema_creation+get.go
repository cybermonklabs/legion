package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/block-schema/creation", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory,
		Description: "Whether a document's first widened content (a list or another block a requirement, check, plan task or " +
			"reading holds past its paragraphs) may be created now, and why not, from one read of the creation hold: " +
			`{"state":"allowed"}; {"state":"unread"} where the hold could not be read, which holds creation as a hold does; ` +
			`or {"state":"held","roll":…,"daemons":[…],"hidden":…}, where roll says a live server process reads below this ` +
			"release's block schema, daemons names each Legion daemon that legion_settings names and that holds creation, " +
			"with its cause (none: it has not told Dispatch that it reads lists; below: it declared a lower contract, its " +
			"number in declared; lapsed: no request of it renewed its declaration for two declaration periods), for a " +
			"project the caller sees, and hidden says a daemon of a project the caller does not see holds creation too. " +
			"A write the hold refuses answers 409 CREATION_HELD with the same form in its held.",
		Handler:  s.getCreationHold,
		Resource: "creation", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: creationHoldAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
