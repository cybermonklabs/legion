package builder

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type jobFault struct {
	kind     string
	region   string
	delay    time.Duration
	deadline time.Time
}

func parseFault(value string) (jobFault, error) {
	kind, data, hasData := strings.Cut(value, ":")
	fault := jobFault{kind: kind}
	switch kind {
	case "", "invariant":
		if !hasData {
			return fault, nil
		}
	case "fail-upload":
		if data != "" && !strings.Contains(data, ":") {
			fault.region = data
			return fault, nil
		}
	case "hold-publish":
		region, seconds, ok := strings.Cut(data, ":")
		n, err := strconv.Atoi(seconds)
		if ok && err == nil && n >= 1 && n <= 1800 {
			fault.region = region
			fault.delay = time.Duration(n) * time.Second
			return fault, nil
		}
	case "hold-publish-until":
		deadline, err := time.Parse(time.RFC3339, data)
		if err == nil {
			fault.deadline = deadline
			return fault, nil
		}
	}
	return jobFault{}, fmt.Errorf("invalid %q builder fault", kind)
}

func (f jobFault) holds(now time.Time) bool {
	return f.kind == "hold-publish-until" && now.Before(f.deadline)
}

func (f jobFault) delayFor(region string) time.Duration {
	if f.region == "" || f.region == region {
		return f.delay
	}
	return 0
}

func (f jobFault) failsUpload(region string) bool {
	return f.kind == "fail-upload" && f.region == region
}
