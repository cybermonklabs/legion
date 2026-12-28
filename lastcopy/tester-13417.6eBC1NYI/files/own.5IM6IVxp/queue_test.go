package queue

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func env(name string, def time.Duration) time.Duration {
	if v := os.Getenv(name); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			panic(err)
		}
		return d
	}
	return def
}

func leaves() int {
	if v := os.Getenv("LEAVES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			panic(err)
		}
		return n
	}
	return 4
}

// TestCase is declared first so it holds a slot, starts its parallel leaves and returns;
// its leaves then queue behind the neighbours for -test.parallel slots.
func TestCase(t *testing.T) {
	t.Parallel()
	for i := range leaves() {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			time.Sleep(env("LEAF", 50*time.Millisecond))
		})
	}
}

func TestBusy1(t *testing.T) { t.Parallel(); time.Sleep(env("BUSY", 0)) }
func TestBusy2(t *testing.T) { t.Parallel(); time.Sleep(env("BUSY", 0)) }
func TestBusy3(t *testing.T) { t.Parallel(); time.Sleep(env("BUSY", 0)) }
func TestBusy4(t *testing.T) { t.Parallel(); time.Sleep(env("BUSY", 0)) }
