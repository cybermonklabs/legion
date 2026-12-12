package intake

import (
	"testing"

	"github.com/sjawhar/envoy/servicedurables"
)

// Every durable the daemon makes on the notification stream counts under its form's value of
// Envoy's durable label (servicedurables.Label), with its project left out, so the series of a
// service durable hold no project key: each project's wake, dispatch and github durables
// (OpenConsumers) under legion-go-wake, legion-go-dispatch and legion-go-github, for projects of
// one token and of several. A durable of an older release that the daemon deletes at each start
// (previousConsumerNames), legion-go-<project>-dispatch-server, is outside the list, and counts as
// other, as every durable outside it does.
func TestEveryDurableTheDaemonMakesHasItsEnvoyValue(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"acme", "infra-tools"} {
		for name, want := range map[string]string{
			wakeConsumerName(project):     "legion-go-wake",
			dispatchConsumerName(project): "legion-go-dispatch",
			githubConsumerName(project):   "legion-go-github",
		} {
			if got := servicedurables.Label(name); got != want {
				t.Errorf("the daemon's durable %s counts under %s, want %s", name, got, want)
			}
		}
		for _, name := range previousConsumerNames(project) {
			if got := servicedurables.Label(name); got != "other" {
				t.Errorf("the older releases' durable %s counts under %s, want other", name, got)
			}
		}
	}
}
