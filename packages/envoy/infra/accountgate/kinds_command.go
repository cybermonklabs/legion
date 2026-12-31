package accountgate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	clientsCommand = "accounts-clients"
	lookPrefix     = clientsCommand + "-look: "
	clientsBound   = 2 * time.Minute
	signInBound    = 10 * time.Second
	signInPause    = 500 * time.Millisecond
	silentTries    = 3

	signInSubject  = "$SYS.REQ.USER.AUTH"
	unnamedProgram = "unnamed"
)

var (
	lookForm    = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(lookPrefix) + `(\{.*\})$`)
	programForm = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	kindForm    = regexp.MustCompile(`^([-a-z0-9]{1,32})/.`)
)

const clientsUsageText = `usage: envoy-infra ` + clientsCommand + ` --namespace <ns> --statefulset <name> --service <name> [--monitor-port <port>] [--timeout <duration>]
  Counts the connections of each server of a clustered hub by the kind of client and by the account that they
  stand in, and shows which kinds each copy of a login program lets into an account of their own.
  It runs in a pod of the hub's cluster, with the rights and the way to the servers of envoy-infra ` + command + `.
  It signs in nowhere and writes nothing.
  Exit 0 when it has looked, also where a server did not answer, which the look then says, 1 when it cannot
  look at the hub, and 2 for a wrong command line. The output names servers, accounts, kinds and counts, and
  no client. Its last line is "` + lookPrefix + `" and the look as JSON.
`

// ClientsCommand is envoy-infra accounts-clients. The gates of the kinds start it in a Job and read its output.
func ClientsCommand(ctx context.Context, args []string, stdout, stderr io.Writer, open Opener) int {
	call := hubCall{name: clientsCommand, usage: clientsUsageText, bound: clientsBound, boundIs: "how long the look may take"}
	return call.run(ctx, args, stderr, open, func(ctx context.Context, hub Hub, client kubernetes.Interface, port int) error {
		look, err := hub.look(ctx, client, port)
		if err != nil {
			return err
		}
		text, err := json.Marshal(look)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(stdout, lookPrefix+string(text)); err != nil {
			return errors.New("could not print the look")
		}
		return nil
	})
}

func (h Hub) look(ctx context.Context, client kubernetes.Interface, port int) (ClientsLook, error) {
	names, _, err := h.servers(ctx, client)
	if err != nil {
		return ClientsLook{}, err
	}
	file, err := hubfile.Now(ctx, client, h.Namespace, h.StatefulSet)
	if err != nil {
		return ClientsLook{}, err
	}
	users, err := fileUsersOf([]byte(file.AuthConf))
	if err != nil {
		return ClientsLook{}, err
	}
	servers, err := h.monitored(ctx, client, names, port)
	if err != nil {
		return ClientsLook{}, err
	}
	reads := make([]serverReading, len(servers))
	bounded, cancel := context.WithTimeout(ctx, signInBound)
	defer cancel()
	for {
		var again []int
		for i, read := range reads {
			if !read.done(users) {
				again = append(again, i)
			}
		}
		if len(again) == 0 {
			break
		}
		asked := make([]natscensus.MonitoredServer, len(again))
		for i, server := range again {
			asked[i] = servers[server]
		}
		answers, err := natscensus.ReadMonitoredClients(bounded, asked, 0)
		for i, server := range again {
			if answers[i].Err == nil || err == nil {
				reads[server].take(answers[i])
			}
		}
		if err != nil || sleep(bounded, signInPause) != nil {
			break
		}
	}
	look := ClientsLook{At: time.Now().UTC(), Servers: make([]ServerLook, len(servers))}
	for i, read := range reads {
		look.Servers[i] = read.shown(servers[i].Name, users)
	}
	return look, ctx.Err()
}

func sleep(ctx context.Context, pause time.Duration) error {
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type fileUsers map[string]string

// fileUsersOf is what each user of a hub's file is, by the key that a server shows of it.
func fileUsersOf(authConf []byte) (fileUsers, error) {
	users, err := core.ConfUsers(authConf)
	if err != nil {
		return nil, err
	}
	known := fileUsers{}
	for _, user := range users {
		known[user.NKey] = ClientShared
		if user.Name == ClientDaemonUser {
			known[user.NKey] = ClientDaemonUser
		}
		if user.Subscribe != nil && slices.ContainsFunc(user.Subscribe.Allow, func(entry string) bool {
			subject, _, _ := strings.Cut(entry, " ")
			return subject == signInSubject
		}) {
			known[user.NKey] = ClientLoginService
		}
	}
	return known, nil
}

func (u fileUsers) count(kinds ...string) (count int) {
	for _, kind := range u {
		if slices.Contains(kinds, kind) {
			count++
		}
	}
	return count
}

func (u fileUsers) kindOf(c natscensus.ServerClient) string {
	if kind, ok := u[c.User]; ok {
		return kind
	}
	if admitted := kindForm.FindStringSubmatch(c.User); admitted != nil {
		return admitted[1]
	}
	return ClientUnknown
}

type serverReading struct {
	first, last natscensus.ServerClients
	answered    bool
	failed      int
}

func (r *serverReading) take(read natscensus.ServerClients) {
	switch {
	case read.Err != nil:
		r.failed++
	case !r.answered || read.ID != r.first.ID:
		r.first, r.last, r.answered = read, read, true
	default:
		r.last = read
	}
}

func (r serverReading) done(users fileUsers) bool {
	if !r.answered {
		return r.failed == silentTries
	}
	return !slices.ContainsFunc(r.open(), func(c natscensus.ServerClient) bool {
		return users.kindOf(c) == ClientUnknown && c.Account == globalAccount && r.last.Now.Sub(c.Started) < signInBound
	})
}

// open are the clients that were open at the first reading and still are at the last one, as that shows them.
func (r serverReading) open() (open []natscensus.ServerClient) {
	for _, c := range r.last.Clients {
		if c.Ended.IsZero() && slices.ContainsFunc(r.first.Clients, func(before natscensus.ServerClient) bool { return before.ID == c.ID }) {
			open = append(open, c)
		}
	}
	return open
}

func (r serverReading) shown(name string, users fileUsers) ServerLook {
	if !r.answered {
		return ServerLook{Name: name, Silent: true}
	}
	look := ServerLook{Name: name, Now: r.last.Now, EndedSince: r.last.EndedSince, Stores: r.last.Stores}
	for _, c := range r.last.Clients {
		if users[c.User] == ClientLoginService {
			look.Copies = append(look.Copies, copyOf(c))
		}
	}
	for _, c := range r.open() {
		kind := users.kindOf(c)
		i := slices.IndexFunc(look.Clients, func(count ClientCount) bool { return count.Kind == kind && count.Account == c.Account })
		if i < 0 {
			i, look.Clients = len(look.Clients), append(look.Clients, ClientCount{Kind: kind, Account: c.Account})
		}
		look.Clients[i].Count++
	}
	return look
}

func copyOf(c natscensus.ServerClient) LoginCopy {
	shown := LoginCopy{Program: unnamedProgram, Started: c.Started, Ended: c.Ended}
	if words := strings.Fields(c.Name); len(words) > 0 && programForm.MatchString(words[0]) {
		shown.Program = words[0]
	}
	kinds, _, err := natslayout.ParseKindsWord(c.Name)
	var offered error
	shown.Kinds = kinds.String()
	shown.Native, offered = natslayout.ParseNativeWord(c.Name)
	shown.Unreadable = err != nil || offered != nil
	return shown
}

func lookOf(output string) (look ClientsLook, err error) {
	found := lookForm.FindStringSubmatch(output)
	if found == nil {
		return ClientsLook{}, errors.New("it printed no look")
	}
	return look, json.Unmarshal([]byte(found[1]), &look)
}
