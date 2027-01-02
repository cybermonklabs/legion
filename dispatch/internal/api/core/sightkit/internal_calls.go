package sightkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

// InternalPrefix is the root of the calls that only Dispatch's own programs make. The public
// document and the index of /api/v2 name none of them.
const InternalPrefix = routing.InternalRoot

// Program is a program that an internal call is for. It gives the program no right: the row's caller
// rule decides who may call.
type Program string

// The programs that call /api/internal.
const (
	AnyProgram   Program = "any program"
	LegionDaemon Program = "the Legion daemon"
	WebPage      Program = "the web page"
	LegionWorker Program = "the dispatch command of a Legion worker"

	LegionTool   Program = "the plugins' legion tool"
	PrivacyStore Program = "a store that holds a copy"
)

// InternalAddress is the address of a row under InternalPrefix. An empty Method or Pattern is the
// row's own.
type InternalAddress struct {
	Programs []Program
	Method   string
	Pattern  string
}

// Stated says that the row has an address under InternalPrefix.
func (address InternalAddress) Stated() bool {
	return len(address.Programs) > 0 || address.Method != "" || address.Pattern != ""
}

// RowAddress is the method and the pattern that a row declares, without the prefix.
type RowAddress struct {
	Method  string
	Pattern string
}
