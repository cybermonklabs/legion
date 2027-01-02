package sightkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// InternalPrefix is the root of the calls that only Dispatch's own programs make. The public
// document and the index of /api/v2 name none of them.
const InternalPrefix = routing.InternalRoot

// Program is the program that an internal call is for.
type Program = routing.Program

// The programs that call /api/internal, for the rows that name one.
const (
	AnyProgram   = routing.AnyProgram
	LegionDaemon = routing.LegionDaemon
	WebPage      = routing.WebPage
	LegionWorker = routing.LegionWorker
	LegionTool   = routing.LegionTool
	PrivacyStore = routing.PrivacyStore
)

// InternalAddress is the address of a row under InternalPrefix.
type InternalAddress = routing.InternalAddress

// RowAddress is the method and the pattern that a row declares, without the prefix.
type RowAddress struct {
	Method  string
	Pattern string
}
