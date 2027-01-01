package fanoutcmd

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	hubServers = 3
	// turnsLimit is the time that all turns of a run may take.
	turnsLimit = 30 * time.Minute
)

// note is one slice's note of a loss, with what the servers of its store said of it.
type note struct {
	slice    int
	key      string
	subject  string
	revision uint64
	notedAt  time.Time
	sign     native.FanoutSign
	store    signkey.Store
	answers  map[string]signkey.Answer
}

func (n note) String() string {
	id := "a stored time alone"
	switch {
	case n.sign.LookSum != "":
		id = fmt.Sprintf("sum %s above number %d", n.sign.LookSum, n.sign.LookSeq)
	case n.sign.WriteID != "":
		id = "writer id " + n.sign.WriteID
	case n.sign.PublicationDigest != "":
		id = "digest " + n.sign.PublicationDigest
	}
	return fmt.Sprintf("%s: number %d, %s, stored %s, store %s", n.key, n.sign.Seq, id, time.UnixMilli(int64(n.sign.StoredAt)).UTC().Format(time.RFC3339Nano), n.sign.Store)
}

func (n note) isShownBy(server string) bool {
	return n.answers[server] == signkey.Right || n.answers[server] == signkey.EndedByAge
}

// stays says why n must stay, and is empty for a note that each of servers proves in the same way.
// lacking are the keys of the entries of topology.LackingServers that count for these servers.
func (n note) stays(servers, lacking []string) string {
	var wrong, unknown []string
	for _, server := range servers {
		switch n.answers[server] {
		case signkey.Wrong:
			wrong = append(wrong, server)
		case signkey.Unknown:
			unknown = append(unknown, server)
		}
	}
	switch {
	case len(servers) != hubServers:
		return fmt.Sprintf("the check needs %d servers, and the hub declares %d", hubServers, len(servers))
	case len(wrong) == len(servers):
		return "no server has the noted messages, so the way on is a recovery without a restore, under new identities"
	case len(wrong) != 0:
		reason := "the noted messages are not at " + strings.Join(wrong, ", ")
		if len(unknown) != 0 {
			reason += ", and nothing is known of " + strings.Join(unknown, ", ")
		}
		return reason
	case len(lacking) != 0:
		return topology.LackingServers + " has the entry " + strings.Join(lacking, ", ")
	case len(unknown) != 0:
		return "nothing is known of " + strings.Join(unknown, ", ")
	case slices.ContainsFunc(servers, func(server string) bool { return n.answers[server] != n.answers[servers[0]] }):
		return "its messages ended by age at some servers alone, so run the command again"
	}
	return ""
}

// turnsFit says whether turns of the lead may start at now. The hub's machines can restart from 02:00Z to
// 08:00Z, unless the operator's freeze is in force, and no turn may be open then. freezeEnds is the zero
// time for no freeze.
func turnsFit(now, freezeEnds time.Time) bool {
	end := now.Add(turnsLimit)
	if isQuiet(now) && isQuiet(end) {
		return true
	}
	return now.Before(freezeEnds) && (end.Before(freezeEnds) || isQuiet(freezeEnds) && isQuiet(end))
}

func isQuiet(at time.Time) bool {
	hour := at.UTC().Hour()
	return hour < 2 || hour >= 8
}
