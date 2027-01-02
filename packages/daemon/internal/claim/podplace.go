package claim

import (
	"crypto/sha256"
	"fmt"
	"regexp"
)

var (
	podPlaceName = regexp.MustCompile(`^place-[1-9][0-9]*$`)
	taskSlotName = regexp.MustCompile(`^task-[0-9a-f]{24}$`)
)

// PodPlace names the nth place that an issue's pod is built with before any agent needs it. An agent that
// the running pod has no slot for takes such a place, and its claim then has the name of the place.
func PodPlace(n int) Agent { return Agent(fmt.Sprintf("place-%d", n)) }

// IsPodPlace says whether name is one that PodPlace gives.
func IsPodPlace(name Agent) bool { return podPlaceName.MatchString(string(name)) }

// TaskSlot names the slot of an agent that has no name a slot can have, by a digest of key.
func TaskSlot(key string) Agent {
	sum := sha256.Sum256([]byte(key))
	return Agent(fmt.Sprintf("task-%x", sum[:12]))
}

// NamesNoRole says whether name is one that PodPlace or TaskSlot gives: it has the form of a role's name, and
// says nothing of the role of the agent in that slot.
func NamesNoRole(name Agent) bool { return IsPodPlace(name) || taskSlotName.MatchString(string(name)) }
