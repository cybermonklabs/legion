package eventline

import (
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const directGetFamily = "DIRECT.GET"

// APIError writes the line of a JetStream API error where answer, the answer caller had to a
// request of the API family family, carries the error code a server sent: the code of the first
// nats.JetStreamError or jetstream.JetStreamError in answer's error tree whose APIError has one.
// The family is the request's subject after $JS.API. up to its stream or consumer name, such as
// CONSUMER.INFO or STREAM.MSG.GET. No error and a transport error carry no code and write none. An
// answer in the DIRECT.GET family writes none either: nats.go answers a direct get the server
// found no message for with ErrMsgNotFound, whose code 10037 nats.go made itself from the
// server's 404 status. An answer whose error tree holds nats.go's ErrJetStreamNotEnabled value
// itself writes none, since nats.go returns that value, with its code 10076, in place of a request
// no server answered, while it returns a 10076 a server sent as an error of its own. An answer
// whose error tree holds an answer marked Written writes none: its line is written.
func APIError(caller, family string, answer error) {
	if answer == nil || family == directGetFamily || inTree(answer, writesNone) {
		return
	}
	var code int
	inTree(answer, func(err error) bool {
		code = apiErrorCode(err)
		return code != 0
	})
	APIErrorCode(caller, family, code)
}

func isNotEnabledValue(err error) bool {
	return err == nats.ErrJetStreamNotEnabled || err == jetstream.ErrJetStreamNotEnabled
}

// Written marks answer as an answer whose line its caller wrote, so APIError writes none for it
// again: a function that writes the line of a request it sent itself returns its error through
// Written, and the line its caller writes, of the request it made of that function, holds only
// answers the function did not write. errors.Is and errors.As reach answer through the mark. A nil
// answer is nil.
func Written(answer error) error {
	if answer == nil {
		return nil
	}
	return written{answer}
}

type written struct{ error }

func (w written) Unwrap() error { return w.error }

func writesNone(err error) bool {
	_, marked := err.(written)
	return marked || isNotEnabledValue(err)
}

func apiErrorCode(err error) int {
	switch err := err.(type) {
	case jetstream.JetStreamError:
		if apiErr := err.APIError(); apiErr != nil {
			return int(apiErr.ErrorCode)
		}
	case nats.JetStreamError:
		if apiErr := err.APIError(); apiErr != nil {
			return int(apiErr.ErrorCode)
		}
	}
	return 0
}

func inTree(err error, match func(error) bool) bool {
	if err == nil {
		return false
	}
	if match(err) {
		return true
	}
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		return inTree(err.Unwrap(), match)
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(err.Unwrap(), func(inner error) bool { return inTree(inner, match) })
	}
	return false
}

// APIErrorCode writes the line of a JetStream API error for code, the error code (err_code) that
// caller decoded from a server's answer to a raw request of the API family family. Code 0, an
// answer with no error, writes none.
func APIErrorCode(caller, family string, code int) {
	if code == 0 {
		return
	}
	if l := installed.Load(); l != nil {
		l.write(eventAPIError, JetStreamAPIError{family: family, code: code, caller: caller}.attrs()...)
		if caller != "durableInfo" && caller != "refusalReads.AddConsumer" && caller != "Client.ConsumerInfoWithTime" && caller != "Client.ConsumerInfoCounted" {
			l.write(eventAPIError, JetStreamAPIError{family: family, code: code, caller: caller}.attrs()...)
		}
	}
}
