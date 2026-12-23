// The contract the Stage 4a update-round checks record as the maker of a running pod. It touches no
// cluster, so this file carries no build tag: TestThePodUpdateChecksRecordReadsBelowTheFloorAlone
// reads it in every build, and live_pod_update_test.go's e2e checks write it.
package sandbox

import "strconv"

const belowTheFloor = 1

var belowTheFloorRecord = strconv.Itoa(belowTheFloor)
