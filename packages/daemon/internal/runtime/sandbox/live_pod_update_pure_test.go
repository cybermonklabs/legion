// The contract the Stage 4a update-round checks record as the maker of a running pod. It touches no
// cluster, so this file carries no build tag: TestThePodUpdateChecksRecordReadsBelowTheFloorAlone
// reads it in every build, and live_pod_update_test.go's e2e checks write it.
package sandbox

import "strconv"

// belowTheFloor is the contract the update-round checks write as the maker of a running pod
// (contractAnnotation): one below every floor a daemon of this release can hold, since the first
// floor stands for every daemon before the record (api.DaemonAPIFirstFloor). A pod recorded so
// gives the floor kind (Contracts.Below), which breaks, and so is what a round is opened on: the Sandbox
// keeps the pod it has and every process in it keeps running, and the only thing that has moved
// is the record of the daemon that made it. A move of the operator's configuration (the disk, the
// image, a volume) drains, and opens no round at all.
const belowTheFloor = 1

// belowTheFloorRecord is belowTheFloor as the annotation holds it.
var belowTheFloorRecord = strconv.Itoa(belowTheFloor)
