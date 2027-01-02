//go:build envoy_twobuild

package bus

import "slices"

func init() {
	const root = "notifications.twobuild.>"
	streamSubjects = append(streamSubjects, root)
	streamRootReach[root] = rootProtected
	streamCarriedSubjects = slices.Concat(streamSubjects, listenerOwnStreamLanes)
	streamCfg.Subjects = streamCarriedSubjects
}
