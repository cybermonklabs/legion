package heldinputs

import (
	"context"
	"strings"
	"testing"

	contract "github.com/sjawhar/envoy/heldinputs"
)

func TestLoaderRefusesExistingClaimBeforeReadingFreshInputs(t *testing.T) {
	for _, key := range []string{"hold", "runner"} {
		t.Run(key, func(t *testing.T) {
			fixture, loader := loaderFixture(t)
			fixture.claim.Data[key] = "existing-run"
			if _, err := loader.LoadNew(context.Background(), contract.StreamsSessionAge, []string{"streams", "session-age"}); err == nil {
				t.Fatal("existing run loaded fresh inputs")
			}
			for _, call := range fixture.reads {
				if strings.Contains(call, "envoy-deploy-report") || strings.HasPrefix(call, "PUT ") {
					t.Fatal("existing run reached fresh inputs or a write", fixture.reads)
				}
			}
		})
	}
}
