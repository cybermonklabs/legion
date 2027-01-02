package dispatchhttp

import (
	"errors"
	"strings"
)

// NoRouteRollingReleaseMessage is what a read says when every attempt met a Dispatch process with no
// route for it.
const NoRouteRollingReleaseMessage = "The Dispatch process that answered does not offer this action yet, because a new release of Dispatch is in progress. Try again in one minute."

const noRouteMessagePrefix = "no route for "

// ErrTimedOut is the failure of a read that its deadline stopped, in the words of the DOMException
// that AbortSignal.timeout gives.
var ErrTimedOut = errors.New("The operation timed out.")

// ServiceError is an answer of Dispatch, or of whatever answers in its place, that refused the
// read: DispatchServiceError and its gateway and no-route forms.
type ServiceError struct {
	Code         string
	Status       int
	Message      string
	Hint         string
	RetryAfterMs float64
	Gateway      bool
	NoRoute      bool
}

func (e *ServiceError) Error() string { return e.Message }

// DispatchCode is the code messageFor puts before the text.
func (e *ServiceError) DispatchCode() string { return e.Code }

// DispatchHint is the hint messageFor puts after the text.
func (e *ServiceError) DispatchHint() string { return e.Hint }

// StatusCode is the HTTP status of the answer.
func (e *ServiceError) StatusCode() int { return e.Status }

func noRouteError() *ServiceError {
	return &ServiceError{Code: "NOT_FOUND", Status: 404, Message: NoRouteRollingReleaseMessage, NoRoute: true}
}

func isNoRoute(err error) bool {
	var service *ServiceError
	if !errors.As(err, &service) {
		return false
	}
	return service.Status == 404 && (service.Code == "NOT_FOUND" || service.Code == "NO_ROUTE") && strings.HasPrefix(service.Message, noRouteMessagePrefix)
}

// AnsweredByOlderBuild is answeredByOlderBuild(error): the read met a Dispatch process that does
// not serve its route.
func AnsweredByOlderBuild(err error) bool {
	var service *ServiceError
	if errors.As(err, &service) && service.NoRoute {
		return true
	}
	return isNoRoute(err)
}

// UnreachableError is DispatchUnreachableError: the connection failed before Dispatch answered.
type UnreachableError struct {
	Message        string
	ReachedNothing bool
	Failure        string
}

func (e *UnreachableError) Error() string { return e.Message }

type brokenBodyError struct{ message string }

func (e *brokenBodyError) Error() string { return e.message }

const connectionClosedText = "ECONNRESET: The socket connection was closed unexpectedly. For more information, pass `verbose: true` in the second argument to fetch()"
