//go:build unix

package natscallout

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// Every grant the auth service answers names a durable of the notification stream only by a
// wildcard or as natsgrant.NotificationDurables lists it, by its name or its family's prefix:
// each kind with a grant at the hub, under every operator phase, read from the grants themselves
// (admittedServiceGrants), and the grants no kind reaches, the hosts' and a session's. The writer
// hold's census declares a consumer of each listed durable (packages/envoy/infra/streams), so a kind
// whose grant reads another durable fails here, before a census names that durable as undeclared.
func TestEveryNotificationDurableAGrantNamesIsListed(t *testing.T) {
	t.Parallel()
	kinds := config.NATSServiceKinds()
	phases := operatorPhases
	grants := map[string][]natsgrant.Permissions{}
	for _, kind := range kinds {
		admitted := admittedServiceGrants(t, kind, phases)
		require.NotEmpty(t, admitted, "the sample entry of the kind %s was admitted no grant, so none of its grants is read here", kind)
		grants[string(kind)] = admitted
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	grants["host"] = []natsgrant.Permissions{natsgrant.Host("example-machine")}
	grants["listener host"] = []natsgrant.Permissions{natsgrant.ListenerHost("example-machine", natslayout.StoreAccountWords())}
	grants["webhook listener host"] = []natsgrant.Permissions{natsgrant.WebhookListenerHost("example-machine", natslayout.StoreAccountWords())}
	grants["session"] = []natsgrant.Permissions{session, natsgrant.SessionPattern()}

	listed := func(durable string) bool {
		return slices.ContainsFunc(natsgrant.NotificationDurables(), func(entry natsgrant.NotificationDurable) bool {
			if entry.Family {
				return strings.HasPrefix(durable, entry.Name)
			}
			return durable == entry.Name
		})
	}
	named := map[string]bool{}
	for name, admitted := range grants {
		for _, grant := range admitted {
			for _, durable := range notificationDurables(grant.Publish) {
				named[durable] = true
				require.True(t, listed(durable), "the %s grant names the notification stream's durable %q, which natsgrant.NotificationDurables does not list, so a hold's census names it as undeclared", name, durable)
			}
		}
	}
	for _, durable := range []string{natsgrant.OSSVFindDurable, natsgrant.ProofFrontierDurablePrefix + reviewedProject, bus.ListenerDurable("example-machine")} {
		require.True(t, named[durable], "no grant named %s, so the reading of the grants above found nothing: %v", durable, named)
	}
}

// notificationDurables are the durables of the notification stream that subjects name literally:
// the consumer of each $JS.API.CONSUMER.<action>.<stream>.<consumer>[.<filter>] and
// $JS.ACK.<stream>.<consumer>.> subject on bus.Stream, but a wildcard one.
func notificationDurables(subjects []string) []string {
	var durables []string
	for _, subject := range subjects {
		tokens := strings.Split(subject, ".")
		var consumer int
		switch {
		case len(tokens) > 3 && tokens[0] == "$JS" && tokens[1] == "ACK" && tokens[2] == bus.Stream:
			consumer = 3
		case len(tokens) > 3 && tokens[0] == "$JS" && tokens[1] == "API" && tokens[2] == "CONSUMER":
			stream := slices.Index(tokens[3:], bus.Stream)
			if stream < 0 || 3+stream+1 >= len(tokens) {
				continue
			}
			consumer = 3 + stream + 1
		default:
			continue
		}
		if durable := tokens[consumer]; durable != "*" && durable != ">" {
			durables = append(durables, durable)
		}
	}
	return durables
}
