package daemon

import (
	"fmt"
	"testing"
)

func TestTheSecondPauseTwelveTimes(t *testing.T) {
	for i := range 12 {
		t.Run(fmt.Sprint(i), TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels)
	}
}
