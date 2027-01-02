package core

import (
	"net/http"
)

func (route ApiRoute) TagsItsAnswers() bool {
	return route.Method == http.MethodGet && route.Shape.NoETag == "" &&
		(route.Version == ApiV2 || route.Shape.TaggedAtV1 != "")
}
