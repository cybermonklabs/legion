//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type SightPlanted struct{ Word, What, Where string }

const (
	SightHiddenSessionTitle   = "An agent at work planted05sessiontitle"
	SightHiddenSessionFolder  = "/w/planted05sessionfolder"
	SightHiddenSessionMachine = "planted05sessionmachine"
	SightHiddenAgentSession   = "session-of-control-in-HIDDEN"
	SightHiddenAgentTitle     = "An agent of the member planted90sessiontitle"
	SightHiddenAgentFolder    = "/w/planted90sessionfolder"
	SightHiddenAgentMachine   = "planted90sessionmachine"
	SightSeenAgentSession     = "session-of-control-in-SEEN"
)

type SightRunReport struct {
	Worker, Outsider TourCaller
	Receipt          report.Receipt
	Launch           SightLaunch
}

// sightLaunch is a confirmed launch whose attempt holds no report. A launch whose attempt holds a
// report is no longer current (authorizeTaskLaunch), so the launch row reads this one.
type SightLaunch struct {
	Run    string
	Worker TourCaller
}
