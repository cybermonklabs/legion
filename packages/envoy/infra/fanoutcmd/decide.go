package fanoutcmd

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/signkey"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	// hubServers is how many servers each set has in Kubernetes, and how many a cluster has elsewhere.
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

func (n note) stream() string {
	if n.store == signkey.Mailboxes {
		return native.MailboxStream
	}
	return bus.Stream
}

func (n note) isShownBy(server string) bool {
	return n.answers[server] == signkey.Right || n.answers[server] == signkey.EndedByAge
}

// at gives those of servers that showed answer.
func (n note) at(answer signkey.Answer, servers []string) []string {
	return slices.DeleteFunc(slices.Clone(servers), func(server string) bool { return n.answers[server] != answer })
}

// stays says why n must stay, and is empty for a note that each of servers proves in the same way. needs is
// how many servers the check has to ask. lacking are the keys of the entries of topology.LackingServers that
// count for these servers.
func (n note) stays(needs int, servers, lacking []string) string {
	wrong, unknown := n.at(signkey.Wrong, servers), n.at(signkey.Unknown, servers)
	switch {
	case len(servers) != needs:
		return fmt.Sprintf("the check needs %d servers, and the hub declares %d", needs, len(servers))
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

// wrongServers gives an entry of topology.LackingServers for each of servers, one whole set, that showed a
// wrong message where another showed the right one. notes are all of that set's stores, since an entry keeps
// its server from the lead of each of them. Where every server that answered would get an entry, none is
// better than the others and a later run could ask none of them, so none gets one. A server that alone showed
// another note's message gets none either, and none that gave no answer for one that nobody else showed: a repair
// would take its stores. isKnown says whether the hub has no note beside those that the command could read and
// place. Of any other one each server can hold the last message, so then none gets an entry. unnamed are the
// servers that showed a wrong message and get no entry.
func wrongServers(notes []note, isKnown bool, servers []string, now time.Time) (wrong []topology.LackingEntry, unnamed []string) {
	isBetter := false
	for _, server := range servers {
		entry := topology.LackingEntry{By: topology.ByPerson, Since: now.UTC().Truncate(time.Second), Server: server}
		var answered, isWrong bool
		mayHoldAlone := !isKnown
		var found []string
		for _, n := range notes {
			answered = answered || n.answers[server] != signkey.Unknown
			right := n.at(signkey.Right, servers)
			mayHoldAlone = mayHoldAlone || len(right) == 1 && right[0] == server ||
				n.answers[server] == signkey.Unknown && !slices.ContainsFunc(servers, n.isShownBy)
			if n.answers[server] != signkey.Wrong {
				continue
			}
			isWrong = true
			if len(right) != 0 {
				entry.Stores = withEach(entry.Stores, n.stream())
				found = append(found, fmt.Sprintf("number %d of %s is right at %s", n.sign.Seq, n.stream(), strings.Join(right, ", ")))
			}
		}
		switch {
		case len(found) != 0 && !mayHoldAlone:
			entry.Note = program + ": " + strings.Join(found, "; ")
			wrong = append(wrong, entry)
			continue
		case isWrong:
			unnamed = append(unnamed, server)
		}
		isBetter = isBetter || answered && len(found) == 0
	}
	if !isBetter {
		for _, entry := range wrong {
			unnamed = append(unnamed, entry.Server)
		}
		slices.SortFunc(unnamed, func(a, b string) int { return slices.Index(servers, a) - slices.Index(servers, b) })
		return nil, unnamed
	}
	return wrong, unnamed
}

func withEach(stores []string, more ...string) []string {
	for _, store := range more {
		if !slices.Contains(stores, store) {
			stores = append(stores, store)
		}
	}
	return stores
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
