package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/metrics"
)

func registerIntakeSeries(s *seriesSampler, consumers *intake.Consumers, reg *metrics.Registry) {
	s.add("intake lag", 15*time.Second, func(ctx context.Context) error {
		var failures []error
		for _, lag := range consumers.Lag(ctx) {
			var name string
			switch {
			case strings.HasSuffix(lag.Name, "-dispatch"): name = "dispatch"
			case strings.HasSuffix(lag.Name, "-github"): name = "github"
			case strings.HasSuffix(lag.Name, "-wake"): name = "wake"
			default: continue
			}
			if lag.Unavailable != "" { failures = append(failures, fmt.Errorf("%s: %s", name, lag.Unavailable)); continue }
			reg.SetIntakeLag(name, int(lag.Waiting), lag.OldestAge)
		}
		return errors.Join(failures...)
	})
}
