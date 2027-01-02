package barrierread

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/natsversion"
)

const heldPhase = "held"

type judge struct {
	rule                             natsversion.HubRule
	firstCover, firstDeny, firstRule func(name string) (int, bool)
}

func currentJudge() judge {
	return judge{rule: natsversion.CurrentHubRule(), firstCover: firstCover, firstDeny: natslevel.FirstDeny, firstRule: natslevel.FirstRule}
}

// OldClient are the clients of one server, of one kind and with one level tag, that a login service
// below a level may have signed in, or that signed in as the buckets kind: Open of them are connected,
// and at EndedAt the last one ended, "" where none can still publish. Level is nil without a level tag.
// A server of which the census reports no login level gives one OldClient with no Kind, since any of
// its clients can be old.
type OldClient struct {
	Server  string
	Kind    string
	Level   *int
	Open    int
	EndedAt string
}

// OldClients are the clients of reading that a login service below level may have signed in, and that
// can still publish: each open one, and each one that ended so recently that its server may still take
// what it sent (census.EndedClientLookback). ClickHouse's reader does not count, since its grant
// publishes on no protected family of another writer. It judges the servers that reading holds, and
// none is no proof: Read also asks that each declared server is among them.
func OldClients(reading census.Reading, level int) []OldClient {
	return currentJudge().oldClients(reading, level)
}

func (j judge) oldClients(reading census.Reading, level int) []OldClient {
	var old []OldClient
	for _, s := range reading.Servers {
		if s.Login == nil || s.VarzAfter == nil {
			old = append(old, OldClient{Server: s.Name})
			continue
		}
		lookback := census.EndedClientLookback(j.rule, natsversion.HubBuild{Version: s.VarzAfter.Version, GitCommit: s.VarzAfter.GitCommit})
		for _, clients := range s.Login.Clients {
			if clients.Kind == natsgrant.KindClickHouse {
				continue
			}
			if clients.Level != nil && *clients.Level >= level {
				continue
			}
			left := OldClient{Server: s.Name, Kind: clients.Kind, Level: clients.Level, Open: clients.Open}
			if clients.LastEnded != "" && endedWithin(clients.LastEnded, s.VarzAfter.Now, lookback) {
				left.EndedAt = clients.LastEnded
			}
			if left.Open > 0 || left.EndedAt != "" {
				old = append(old, left)
			}
		}
	}
	return old
}

func (j judge) bucketsRule(in Inputs, reading census.Reading) error {
	if !slices.Contains(in.Rules, natslevel.RuleBucketsReleasedOnly) {
		return nil
	}
	if reading.Hold == nil {
		return &Refusal{Rule: RuleBucketsOutsideHold, Object: natslevel.RuleBucketsReleasedOnly,
			message: fmt.Sprintf("the rule %q keeps buckets clients out only while the writer hold is prepared or held, and this census ran outside a hold: run the read with --hold-id",
				natslevel.RuleBucketsReleasedOnly)}
	}
	if left := j.bucketsClients(reading); len(left) > 0 {
		return bucketsClientsLeft(left)
	}
	return nil
}

func (j judge) bucketsClients(reading census.Reading) []OldClient {
	var left []OldClient
	for _, s := range reading.Servers {
		if s.Login == nil || s.VarzAfter == nil {
			left = append(left, OldClient{Server: s.Name})
			continue
		}
		build := natsversion.HubBuild{Version: s.VarzAfter.Version, GitCommit: s.VarzAfter.GitCommit}
		for _, clients := range s.Login.Clients {
			if clients.Kind != natsgrant.KindBuckets {
				continue
			}
			ended := clients.LastEnded != "" && endedWithin(clients.LastEnded, s.VarzAfter.Now, census.EndedClientLookback(j.rule, build))
			if clients.Open == 0 && !ended {
				continue
			}
			client := OldClient{Server: s.Name, Kind: clients.Kind, Level: clients.Level, Open: clients.Open}
			if ended {
				client.EndedAt = clients.LastEnded
			}
			left = append(left, client)
		}
	}
	return left
}

func endedWithin(ended, now string, lookback time.Duration) bool {
	at, endedErr := time.Parse(time.RFC3339Nano, ended)
	read, nowErr := time.Parse(time.RFC3339Nano, now)
	return endedErr != nil || nowErr != nil || !at.Before(read.Add(-lookback))
}

func (j judge) neededLevel(in Inputs) (int, error) {
	needed := 0
	take := func(what, name string, first func(string) (int, bool)) error {
		level, recorded := first(name)
		if !recorded {
			return &Refusal{Rule: RuleNoLevelRecord, Object: name,
				message: fmt.Sprintf("no login level of this release promises the %s %q, so no level of the hub can prove it", what, name)}
		}
		needed = max(needed, level)
		return nil
	}
	judged := core.RequiredDenySubjects()
	if in.RoleLeaseKeys {
		judged = append(judged, natsgrant.RoleLeaseKeys()...)
	}
	for _, subject := range judged {
		if err := take("deny of", subject, j.firstCover); err != nil {
			return 0, err
		}
	}
	for _, subject := range in.Denies {
		if err := take("deny of", subject, j.firstDeny); err != nil {
			return 0, err
		}
	}
	for _, rule := range in.Rules {
		if err := take("rule", rule, j.firstRule); err != nil {
			return 0, err
		}
	}
	return needed, nil
}

func firstCover(subject string) (int, bool) {
	return natslevel.FirstCover(func(deny string) bool { return server.SubjectMatchesFilter(subject, deny) })
}

func checkServers(in Inputs, sts StatefulSet, reading census.Reading, needed int) error {
	if len(reading.Servers) == 0 {
		return &Refusal{Rule: RuleNoServer, Object: in.HubStatefulSet,
			message: fmt.Sprintf("the census reading holds no server of the hub %s, so nothing shows its login level", in.HubStatefulSet)}
	}
	if asked := in.Namespace + "/" + in.HubStatefulSet; reading.Hub.String() != asked {
		return &Refusal{Rule: RuleOtherHub, Object: reading.Hub.String(),
			message: fmt.Sprintf("the census reading is of the hub %q, and this read judges %s", reading.Hub, asked)}
	}
	if reading.Hub.UID != sts.UID || reading.Hub.Generation != sts.Generation {
		return &Refusal{Rule: RuleHubChanged, Object: in.HubStatefulSet,
			message: fmt.Sprintf("the StatefulSet %s changed after the census read it, so its servers can be at another login level now: run the check again", in.HubStatefulSet)}
	}
	declared := kubeclient.DeclaredServers(in.HubStatefulSet, sts.FirstOrdinal, sts.Replicas)
	silent := slices.Clone(declared)
	var undeclared, unread, below []string
	for _, s := range reading.Servers {
		switch {
		case !slices.Contains(declared, s.Name):
			undeclared = append(undeclared, s.Name)
			continue
		case s.VarzAfter == nil:
			continue
		case s.Login == nil:
			unread = append(unread, s.Name)
		case s.Login.Level < needed:
			below = append(below, s.Name)
		}
		silent = slices.DeleteFunc(silent, func(name string) bool { return name == s.Name })
	}
	for _, fault := range []struct {
		rule    Rule
		servers []string
		what    string
	}{
		{RuleServerUndeclared, undeclared, fmt.Sprintf("are none that the StatefulSet %s declares now, so the reading is of another time", in.HubStatefulSet)},
		{RuleServerSilent, silent, "gave the census no answer, and each server that the StatefulSet declares must give one"},
		{RuleNoLoginLevels, unread, "stand in a census reading without login levels: the hub's census does not print the line census-files-v1"},
		{RuleServerBelowLevel, below, fmt.Sprintf("take sign-in answers from login services below login level %d, which the denies and rules of this read need: raise the hub's loginLevel", needed)},
	} {
		if len(fault.servers) > 0 {
			return &Refusal{Rule: fault.rule, Servers: fault.servers, message: fmt.Sprintf("the hub's servers %s %s", strings.Join(fault.servers, ", "), fault.what)}
		}
	}
	return nil
}

func oldClientsLeft(old []OldClient, needed int) error {
	described := make([]string, len(old))
	for i, clients := range old {
		tag := "no level tag"
		if clients.Level != nil {
			tag = fmt.Sprintf("the tag of level %d", *clients.Level)
		}
		described[i] = fmt.Sprintf("%s has %d open %s clients with %s", clients.Server, clients.Open, clients.Kind, tag)
		if clients.EndedAt != "" {
			described[i] += ", and the last one that ended did so at " + clients.EndedAt
		}
	}
	return &Refusal{Rule: RuleOldClient, Clients: old,
		message: fmt.Sprintf("a login service below login level %d may have signed clients in that can still publish: %s; each open one must sign in again, and one that ended counts for up to 30 minutes",
			needed, strings.Join(described, "; "))}
}

func bucketsClientsLeft(left []OldClient) error {
	described := make([]string, len(left))
	for i, clients := range left {
		if clients.Kind == "" {
			described[i] = clients.Server + " gave the census no login level, so any of its clients can be a buckets client"
			continue
		}
		described[i] = fmt.Sprintf("%s has %d open buckets clients", clients.Server, clients.Open)
		if clients.EndedAt != "" {
			described[i] += ", and the last one that ended did so at " + clients.EndedAt
		}
	}
	return &Refusal{Rule: RuleBucketsClientLeft, Clients: left,
		message: fmt.Sprintf("a buckets client that signed in before the hold keeps its stream create until it ends, whatever its level tag, and some can still publish: %s; the held render's roll ends each open one, and one that ended counts for up to 30 minutes",
			strings.Join(described, "; "))}
}
