package projectaccesstest

import (
	"fmt"
	"os"
	"sync"
	"time"
)

var t104Once sync.Once

func t104Stall(s *Server) {
	if os.Getenv("T104_PLACE") == "down" {
		t104Once.Do(func() {
			go func() {
				time.Sleep(10 * time.Second)
				before := s.Calls()
				s.SetDown(true)
				fmt.Fprintf(os.Stderr, "t104: the stand-in answers 503 down from 10s after the removal\n")
				time.Sleep(25 * time.Second)
				s.SetDown(false)
				fmt.Fprintf(os.Stderr, "t104: the stand-in is up again 35s after the removal; %d calls came while down\n", s.Calls()-before)
			}()
		})
		return
	}
	if os.Getenv("T104_PLACE") != "trade" {
		return
	}
	t104Once.Do(func() {
		go func() {
			time.Sleep(10 * time.Second)
			before := s.Calls()
			s.SetStall(4500 * time.Millisecond)
			fmt.Fprintf(os.Stderr, "t104: the stand-in stalls each answer 4.5s from 10s after the removal\n")
			time.Sleep(40 * time.Second)
			s.SetStall(0)
			fmt.Fprintf(os.Stderr, "t104: the stand-in answers again 50s after the removal; %d calls came in the stall\n", s.Calls()-before)
		}()
	})
}
