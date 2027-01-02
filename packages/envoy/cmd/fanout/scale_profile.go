package main

import (
	"fmt"
	"os"
	"os/signal"
	"runtime/pprof"
	"syscall"
)

func init() {
	to := os.Getenv("SCALE_PROFILE")
	if to == "" {
		return
	}
	asked := make(chan os.Signal, 8)
	signal.Notify(asked, syscall.SIGUSR1)
	go func() {
		for i := 0; ; i++ {
			<-asked
			f, err := os.Create(fmt.Sprintf("%s.%d", to, i))
			if err != nil {
				return
			}
			_ = pprof.StartCPUProfile(f)
			<-asked
			pprof.StopCPUProfile()
			_ = f.Close()
		}
	}()
}
