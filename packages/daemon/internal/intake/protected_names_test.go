package intake

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestProtectedConsumerNamesHoldEachDaemonDurable(t *testing.T) {
	for _, project := range []string{"INFRA", "LEGION"} {
		t.Run(project, func(t *testing.T) {
			consumers, err := natsgrant.DaemonConsumers(project)
			if err != nil {
				t.Fatal(err)
			}
			pc, err := natsgrant.NewProtectedConsumers([]string{project}, []string{"m"})
			if err != nil {
				t.Fatal(err)
			}
			names := consumernames.DaemonDurables(project)
			grant := pc.Deny(natsgrant.Listener("m"), natsgrant.SessionListenerOwner("m"))
<<<<<<< 12de77c8958298e3fb36b9cab3d87f1ecd582090
			for _, consumer := range consumers {
				name := consumer.Name
=======
			for _, name := range []string{dispatchConsumerName(project), githubConsumerName(project), WakeConsumerName(project), keptConsumerName(project), handoffConsumerName(token)} {
>>>>>>> refs/up/9239now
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
