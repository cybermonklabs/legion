package plant

import (
	"os"
	"strconv"
	"testing"
	"time"
)

var run int

// Runs the suite twice, as a TestMain that repeats the suite per protocol does.
func TestMain(m *testing.M) {
	code := 0
	for run = 1; run <= 2; run++ {
		if c := m.Run(); c != 0 {
			code = c
		}
	}
	if os.Getenv("PLANT_EXIT_ZERO") == "1" {
		code = 0
	}
	os.Exit(code)
}

func TestFast(t *testing.T) {}

func TestPlantedFail(t *testing.T) {
	if os.Getenv("PLANT_FAIL_RUN") == strconv.Itoa(run) {
		t.Fatal("planted failure")
	}
}

// PLANT_SECOND_RUN_SLEEP is how long the case sleeps in the second run only.
func TestSecondRunSleep(t *testing.T) {
	if run != 2 {
		return
	}
	d, err := time.ParseDuration(os.Getenv("PLANT_SECOND_RUN_SLEEP"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(d)
}
