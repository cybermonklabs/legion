package main

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

type censusRecordHooks interface {
	registrationRoute(wrapped http.HandlerFunc, next http.Handler) http.Handler
	registrationDecoded()
	registrationAnswered()
	stoppingBeforeRecord()
	socketUpgrade(w http.ResponseWriter) http.ResponseWriter
	socketBeforeAttach()
	socketLeft(pairing uint64)
	exiting()
}

var startCensusRecordHooks = func(*logging.Logger) censusRecordHooks { return noCensusRecordHooks{} }

type noCensusRecordHooks struct{}

func (noCensusRecordHooks) registrationRoute(wrapped http.HandlerFunc, _ http.Handler) http.Handler {
	return wrapped
}

func (noCensusRecordHooks) registrationDecoded()                                    {}
func (noCensusRecordHooks) registrationAnswered()                                   {}
func (noCensusRecordHooks) stoppingBeforeRecord()                                   {}
func (noCensusRecordHooks) socketUpgrade(w http.ResponseWriter) http.ResponseWriter { return w }
func (noCensusRecordHooks) socketBeforeAttach()                                     {}
func (noCensusRecordHooks) socketLeft(uint64)                                       {}
func (noCensusRecordHooks) exiting()                                                {}
