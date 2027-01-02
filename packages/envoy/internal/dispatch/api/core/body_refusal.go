package core

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// BodyRefusal is a refusal whose answer holds members beside its code and its error. Body gives the
// answer for the name that the answer's form spells Code with, and WriteHandlerError writes it whole.
type BodyRefusal struct {
	Code    apicode.Code
	Message string
	Body    func(name string) any
}

func (r *BodyRefusal) Error() string { return r.Message }
