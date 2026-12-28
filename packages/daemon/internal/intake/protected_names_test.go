package intake

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestProtectedConsumerNamesHoldEachDaemonDurable(t *testing.T) {
	for _, project := range []string{"INFRA", "LEGION"} {
		t.Run(project, func(t *testing.T) {
			token, err := listenerwire.LegionProjectToken(project)
			if err != nil {
				t.Fatal(err)
			}
			pc, err := natsgrant.NewProtectedConsumers([]string{project}, []string{"m"})
			if err != nil {
				t.Fatal(err)
			}
			names := consumernames.DaemonDurables(project)
			grant := pc.Deny(natsgrant.Listener("m"), natsgrant.SessionListenerOwner("m"))
			for _, name := range []string{dispatchConsumerName(project), githubConsumerName(project), WakeConsumerName(project), handoffConsumerName(token)} {
				if !slices.Contains(names, name) {
					t.Errorf("daemon durable %s absent from its family: %v", name, names)
				}
				for _, fixed := range []string{name, name + "%2"} {
					deny := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + fixed
					if !slices.Contains(grant.PublishDeny, deny) {
						t.Errorf("listener can delete daemon durable %s: missing %s", fixed, deny)
					}
				}
			}
		})
	}
}
