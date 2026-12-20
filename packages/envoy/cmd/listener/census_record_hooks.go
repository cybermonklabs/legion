package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/logging"
)

// Each writer keeps its own hooks so parallel tests cannot arm another writer's panic or hold.
// The observation build replaces the factory in census_record_hooks_control.go. Other builds
// pass through without allocating, wrapping a writer, or retaining control state.
type censusRecordHooks interface {
	registrationRoute(wrapped http.HandlerFunc, next http.Handler) http.Handler
	registrationDecoded()
	registrationAnswered()
	recordBeforeIssue()
	recordIssued()
	processRecorded()
	stoppingBeforePending()
	socketUpgrade(w http.ResponseWriter) http.ResponseWriter
	socketBeforeAttach()
	socketLeft(pairing uint64)
	exiting()
}

// A variable, as in observation_hooks.go, keeps both vet builds on the same no-op defaults.
var startCensusRecordHooks = func(*logging.Logger) censusRecordHooks { return noCensusRecordHooks{} }

type noCensusRecordHooks struct{}

func (noCensusRecordHooks) registrationRoute(wrapped http.HandlerFunc, _ http.Handler) http.Handler {
	return wrapped
}

func (noCensusRecordHooks) registrationDecoded()                                    {}
func (noCensusRecordHooks) registrationAnswered()                                   {}
func (noCensusRecordHooks) recordBeforeIssue()                                      {}
func (noCensusRecordHooks) recordIssued()                                           {}
func (noCensusRecordHooks) processRecorded()                                        {}
func (noCensusRecordHooks) stoppingBeforePending()                                  {}
func (noCensusRecordHooks) socketUpgrade(w http.ResponseWriter) http.ResponseWriter { return w }
func (noCensusRecordHooks) socketBeforeAttach()                                     {}
func (noCensusRecordHooks) socketLeft(uint64)                                       {}
func (noCensusRecordHooks) exiting()                                                {}
