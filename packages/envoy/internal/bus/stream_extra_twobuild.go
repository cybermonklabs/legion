//go:build envoy_twobuild

package bus

import "slices"

func init() {
	streamSubjects = append(streamSubjects, "notifications.twobuild.>")
	streamCarriedSubjects = slices.Concat(streamSubjects, listenerOwnStreamLanes)
	streamCfg.Subjects = streamCarriedSubjects
}
