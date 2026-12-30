//go:build testhooks

package main

import (
	"os"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/processcontrol"
)

func init() {
	raw, _ := os.LookupEnv(processcontrol.DescriptorsEnv)
	if raw == "" {
		return
	}
	metadata := sync.OnceValues(func() (processcontrol.Metadata, error) {
		build, err := releaseBuild()
		if err != nil {
			return processcontrol.Metadata{}, err
		}
		passes := make([]string, 0, len(releasePasses))
		for _, pass := range releasePasses {
			passes = append(passes, pass.Name)
		}
		return processcontrol.Metadata{Build: build, Passes: passes}, nil
	})
	if err := processcontrol.Start(raw, metadata); err != nil {
		panic(err)
	}
}
