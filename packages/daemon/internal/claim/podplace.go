package claim

import (
	"fmt"
	"regexp"
)

var podPlaceName = regexp.MustCompile(`^place-[1-9][0-9]*$`)

// PodPlace names the nth place that an issue's pod is built with before any agent needs it. An agent that
// the running pod has no slot for takes such a place, and its claim then has the name of the place.
func PodPlace(n int) Agent { return Agent(fmt.Sprintf("place-%d", n)) }

// IsPodPlace says whether name is one that PodPlace gives.
func IsPodPlace(name Agent) bool { return podPlaceName.MatchString(string(name)) }
