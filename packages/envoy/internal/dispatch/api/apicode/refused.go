package apicode

import "fmt"

// Refused is the refusal of a request as an error: its code, which carries the name and the
// status that each version answers it with, and its message. The server writes it for the
// version of the request that it answers.
type Refused struct {
	Code    Code
	Message string
	// StatusOverride is the original answer's status, which ANSWER_NOT_KEPT answers with.
	StatusOverride int
	// RetryAfter is the Retry-After the answer carries, in whole seconds, and 0 for an answer
	// that carries none. Only a refusal that knows when the caller may come back sets it.
	RetryAfter int
	// Scope is the OAuth scope a missing-scope refusal names, from which the server writes the
	// challenge header, and is empty for every other refusal.
	Scope string
	// Input is the member of the request's body, or the key of its query, that the refusal rests on,
	// and is empty for a refusal that rests on none.
	Input string
	// Body makes the body of a refusal that holds more than a code and a message, from the code's name at
	// the version that answers, and is nil for every other refusal.
	Body  func(name string) any
	Cause error
}

func (r *Refused) Error() string { return r.Message }

// Unwrap returns the refusal's Cause.
func (r *Refused) Unwrap() error { return r.Cause }

// Refuse returns the refusal with the code and the formatted message.
func Refuse(code Code, format string, args ...any) *Refused {
	return &Refused{Code: code, Message: fmt.Sprintf(format, args...)}
}

// RefuseWithBody is Refuse for a refusal whose body holds more than a code and a message.
func RefuseWithBody(code Code, message string, body func(name string) any) *Refused {
	return &Refused{Code: code, Message: message, Body: body}
}

// RefuseInput is Refuse for a refusal that rests on input, a member of the request's body or a key of
// its query.
func RefuseInput(input string, code Code, format string, args ...any) *Refused {
	refused := Refuse(code, format, args...)
	refused.Input = input
	return refused
}
