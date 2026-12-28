//go:build unix

package natscallout

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/dispatchneeds"
	"github.com/sjawhar/envoy/natsgrant"
)

// The service adds denies to Dispatch's grant when it issues the user (issued). This reads that user, so it
// sees a deny that natsgrant.Dispatch does not hold. A hub that lists its protected consumers gives its static
// Dispatch user the same denies, as infra/gcp's TestCloudConfigNatsConfigurationIsCoresRenderingOfTheUsers
// requires. No test here reads a hub's own staticPublishDeny. A held hub's render keeps the grant of a
// Dispatch user (infra/core's heldGrant).
func TestDispatchsIssuedUserMayPerformWhatItsBuildDeclares(t *testing.T) {
	t.Parallel()
	const machine = "example-dispatch"
	now := time.Now()
	deps := Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"dispatch-token": {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
	})}
	request := serviceRequest("dispatch-token")
	decided, err := Decide(t.Context(), deps, exampleServices, request)
	require.NoError(t, err)
	document, err := dispatchneeds.Of(strings.Repeat("0123456789", 4))
	require.NoError(t, err)

	// refused holds each need that the user may not perform. inside holds, by need, each deny that reaches
	// only a part of what the need's pattern matches.
	read := func(t *testing.T, decision Decision) (refused []string, inside map[string][]string) {
		t.Helper()
		user, refusal := admit(config.GlobalNATSAccount, fixtureInventory(t), request, now, decision, nil)
		require.Nil(t, refusal)
		onMachine := strings.NewReplacer(dispatchneeds.Machine, bus.ListenerSpelling(machine))
		inside = map[string][]string{}
		for _, program := range document.Programs {
			require.NotEmpty(t, program.Needs, program.Program)
			for _, need := range program.Needs {
				subject, queue := onMachine.Replace(need.Subject), onMachine.Replace(need.Queue)
				rules := user.Sub
				if need.Act == dispatchneeds.Publish {
					rules = user.Pub
				}
				may := slices.ContainsFunc(rules.Allow, func(entry string) bool {
					allow, allowedQueue, _ := strings.Cut(entry, " ")
					return allowedQueue == queue && natsserver.SubjectMatchesFilter(subject, allow)
				})
				for _, entry := range rules.Deny {
					deny, _, _ := strings.Cut(entry, " ")
					switch {
					case natsserver.SubjectMatchesFilter(subject, deny):
						may = false
					case natsserver.SubjectsCollide(subject, deny):
						inside[subject] = append(inside[subject], deny)
					}
				}
				if !may {
					refused = append(refused, subject)
				}
			}
		}
		return refused, inside
	}

	t.Run("as the service issues it", func(t *testing.T) {
		t.Parallel()
		refused, inside := read(t, decided)
		require.Empty(t, refused, "a build of Dispatch performs these, and its user may not")

		// The listener declares notifications.> because a caller of its publish route names the topic. The list
		// cannot show whether a program publishes on one lane inside that pattern. Reading the code of both
		// programs found no publish of their own that Dispatch's user reaches on a lane below. Before you add a
		// lane here, read the code for one.
		const lane = bus.NotificationTopicPrefix + "envoy."
		require.Len(t, inside, 1, "a deny reaches a part of another need: %v", inside)
		require.ElementsMatch(t, []string{
			lane + "agentinput.cut",
			lane + "authority.>",
			lane + "brokerwake.>",
			lane + "catchup.visibility",
			lane + "catchup.witness",
			lane + "context.>",
			lane + "control.>",
			lane + "deadletter.*.*",
			lane + "deadletter.r.*.*",
			lane + "fanout.>",
			lane + "hold.barrier",
			lane + "kept.daemon.>",
			lane + "kept.session.>",
			lane + "mailbox.>",
			lane + "mark.*.*",
			lane + "mark.owner.>",
			lane + "ownerwake.>",
			lane + "resume.>",
			lane + "retire.>",
		}, inside[bus.NotificationTopicPrefix+">"], "the lanes inside notifications.> that Dispatch's user may not publish on")
	})
	// This control applies the same rules to a user that owns no consumer, which denies it more. The denies then
	// refuse operations that a build of Dispatch needs, and this test must name each one.
	t.Run("as the service would issue it to a user that owns no consumer", func(t *testing.T) {
		t.Parallel()
		decision := decided
		decision.Owner = natsgrant.ConsumerOwner{}
		refused, _ := read(t, decision)
		const create, remove, next, ack = "$JS.API.CONSUMER.CREATE.", "$JS.API.CONSUMER.DELETE.", "$JS.API.CONSUMER.MSG.NEXT.", "$JS.ACK."
		require.ElementsMatch(t, []string{
			create + "ENVOY_NOTIFICATIONS.delivery-events",
			create + "ENVOY_NOTIFICATIONS.delivery-events.notifications.github.>",
			remove + "ENVOY_NOTIFICATIONS.delivery-events",
			ack + "ENVOY_NOTIFICATIONS.delivery-events.>",
			create + "ENVOY_NOTIFICATIONS.delivery-jobs.notifications.github.*.*.job.>",
			remove + "ENVOY_NOTIFICATIONS.delivery-jobs",
			ack + "ENVOY_NOTIFICATIONS.delivery-jobs.>",
			create + "ENVOY_NOTIFICATIONS.legion-state-events.notifications.legion.*.state",
			remove + "ENVOY_NOTIFICATIONS.legion-state-events",
			ack + "ENVOY_NOTIFICATIONS.legion-state-events.>",
			create + "ENVOY_NOTIFICATIONS.dispatch-ci-notifications",
			next + "ENVOY_NOTIFICATIONS.dispatch-ci-notifications",
			ack + "ENVOY_NOTIFICATIONS.dispatch-ci-notifications.>",
			next + "ENVOY_CI_COPIES.dispatch-ci",
			ack + "ENVOY_CI_COPIES.dispatch-ci.>",
			next + "ENVOY_CI_RECEIPTS.dispatch-ci-receipts",
			ack + "ENVOY_CI_RECEIPTS.dispatch-ci-receipts.>",
			create + "ENVOY_NOTIFICATIONS.listener-" + machine,
			ack + "ENVOY_NOTIFICATIONS.listener-" + machine + ".>",
		}, refused)
	})
}
