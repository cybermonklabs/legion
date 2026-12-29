package census

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/strictjson"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/natsversion"
)

const (
	filesPrefix     = "census-files-v1 "
	teardownFix     = "fix-closed-client-teardown"
	patchedLookback = time.Minute
	stockLookback   = 30 * time.Minute
	offeredWord     = "levels="
)

// LoginReading is what census-files-v1 says of one server. Level is the login level it enforces,
// 0 for a file without one. Services names the login connections that answer sign-ins at the end of
// the census. ServicesEnded names each other one seen open or ended since the census began, including
// one not yet subscribed or refused by the hub. Only Services counts as signed in. A name the census
// cannot show is <withheld>. Clients holds admitted clients' totals, by kind and then level tag.
type LoginReading struct {
	Level         int            `json:"level"`
	Services      []string       `json:"services"`
	ServicesEnded []string       `json:"servicesEnded"`
	Clients       []LoginClients `json:"clients"`
}

// LoginClients are the clients of one server that a login service admitted, of one kind and with
// one level tag: how many are open, and when the last one ended, "" where none ended in the last
// 30 minutes. Level is nil for clients without exactly one tag that holds a level's number.
type LoginClients struct {
	Kind      string `json:"kind"`
	Level     *int   `json:"level,omitempty"`
	Open      int    `json:"open"`
	LastEnded string `json:"lastEnded"`
}

// HoldReading is the writer hold that the census ran in: the caller's own hold id and the phase
// that the broker's row held before and after the census, prepare or held.
type HoldReading struct {
	ID    string `json:"id"`
	Phase string `json:"phase"`
}

// EndedClientLookback is how long a client can still publish after build put it on its list of ended
// connections: a stock nats-server keeps the socket of a client that reads slowly until what waits
// for it is written, and a build that rule marks with fix-closed-client-teardown does not.
func EndedClientLookback(rule natsversion.HubRule, build natsversion.HubBuild) time.Duration {
	if rule.Carries(build, teardownFix) {
		return patchedLookback
	}
	return stockLookback
}

// OfferedLevels are the lowest and the highest login level that a login service offers, as the name
// of its connection says. offers is false for a name without exactly one word levels=<lowest>-<highest>,
// a withheld one among them: such a service offers no level.
func OfferedLevels(connectionName string) (lowest, highest int, offers bool) {
	for _, word := range strings.Fields(connectionName) {
		text, found := strings.CutPrefix(word, offeredWord)
		if !found {
			continue
		}
		first, last, _ := strings.Cut(text, "-")
		low, lowOK := natslevel.ParseNumber(first)
		high, highOK := natslevel.ParseNumber(last)
		if offers || !lowOK || !highOK || low > high {
			return 0, 0, false
		}
		lowest, highest, offers = low, high, true
	}
	return lowest, highest, offers
}

func admittedKind(connection Connection) (string, bool) {
	kind, id, found := strings.Cut(connection.AuthorizedUser, "/")
	if !found || len(kind) < 1 || len(kind) > 32 || id == "" || connection.State != "open" && (connection.State != "closed" || !connection.Named) {
		return "", false
	}
	for _, c := range kind {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return "", false
		}
	}
	return kind, true
}

type filesServer struct {
	Name      string               `json:"name"`
	Level     *int                 `json:"level"`
	Loaded    string               `json:"loaded"`
	Auth      []string             `json:"auth"`
	AuthEnded []string             `json:"authEnded"`
	Tags      *map[string][]string `json:"tags"`
	Named     []string             `json:"named"`
}

func readFiles(line []byte, servers []ServerReading) error {
	var record struct {
		Servers []filesServer `json:"servers"`
	}
	if err := strictjson.Unique(line); err != nil {
		return err
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return errors.New("census-files-v1 has a field of another type")
	}
	if len(record.Servers) != len(servers) {
		return errors.New("census-files-v1 does not name each server of the reading once")
	}
	for _, files := range record.Servers {
		index := slices.IndexFunc(servers, func(server ServerReading) bool { return server.Name == files.Name })
		if index < 0 || servers[index].Login != nil {
			return errors.New("census-files-v1 does not name each server of the reading once")
		}
		if err := files.join(&servers[index]); err != nil {
			return err
		}
	}
	return nil
}

func (files filesServer) join(server *ServerReading) error {
	if files.Level == nil || *files.Level < 0 || files.Auth == nil || files.AuthEnded == nil || files.Tags == nil || *files.Tags == nil || files.Named == nil {
		return errors.New("census-files-v1 lacks a key of a server")
	}
	if server.VarzAfter == nil || files.Loaded != server.VarzAfter.ConfigLoadTime {
		return errors.New("census-files-v1 names another configuration load time than the reading")
	}
	connections := make(map[string]*Connection, len(server.Connections))
	for i := range server.Connections {
		connections[server.Connections[i].CID] = &server.Connections[i]
	}
	for cid, tags := range *files.Tags {
		connection := connections[cid]
		if connection == nil {
			return errors.New("census-files-v1 tags a connection that the reading does not hold")
		}
		if level, tagged := natslevel.ParseTags(tags); tagged {
			connection.LoginLevel = &level
		}
	}
	for _, cid := range files.Named {
		connection := connections[cid]
		if connection == nil || connection.State != "closed" {
			return errors.New("census-files-v1 gives a name tag to a connection that the reading does not hold as ended")
		}
		connection.Named = true
	}
	clients, err := loginClients(*server)
	if err != nil {
		return err
	}
	server.Login = &LoginReading{Level: *files.Level, Services: files.Auth, ServicesEnded: files.AuthEnded, Clients: clients}
	return nil
}

func loginClients(server ServerReading) ([]LoginClients, error) {
	now, err := utc(server.VarzAfter.Now)
	if err != nil {
		return nil, err
	}
	since := now.Add(-stockLookback)
	type key struct {
		kind  string
		level int
	}
	const untagged = -1
	totals := map[key]*LoginClients{}
	last := map[key]time.Time{}
	for _, connection := range server.Connections {
		kind, admitted := admittedKind(connection)
		if !admitted {
			continue
		}
		var stop time.Time
		if connection.State != "open" {
			if stop, err = utc(connection.Stop); err != nil {
				return nil, err
			}
			if stop.Before(since) {
				continue
			}
		}
		at := key{kind, untagged}
		if connection.LoginLevel != nil {
			at.level = *connection.LoginLevel
		}
		total := totals[at]
		if total == nil {
			total = &LoginClients{Kind: kind, Level: connection.LoginLevel}
			totals[at] = total
		}
		if connection.State == "open" {
			total.Open++
		} else if total.LastEnded == "" || stop.After(last[at]) {
			total.LastEnded, last[at] = connection.Stop, stop
		}
	}
	clients := make([]LoginClients, 0, len(totals))
	for _, total := range totals {
		clients = append(clients, *total)
	}
	slices.SortFunc(clients, func(a, b LoginClients) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), cmp.Compare(tagOrder(a.Level), tagOrder(b.Level)))
	})
	return clients, nil
}

func tagOrder(level *int) int {
	if level == nil {
		return -1
	}
	return *level
}
