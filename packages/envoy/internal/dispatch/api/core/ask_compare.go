package core

import "github.com/sjawhar/envoy/internal/dispatch/reviewer"

// AskCompare is what compares a new ask with the answered ones: the model that reads them.
type AskCompare struct {
	Model reviewer.Model `json:"-" dispatch:"private"`
}
