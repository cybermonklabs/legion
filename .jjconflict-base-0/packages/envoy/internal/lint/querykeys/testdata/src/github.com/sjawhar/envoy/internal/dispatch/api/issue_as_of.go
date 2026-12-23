package api

import "net/url"

func refuseParameterAtCut(query url.Values, parameter string) bool {
	return query.Has(parameter) // allowed: querykeys.ReadsThroughAHelper pins it
}
