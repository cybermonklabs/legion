//go:build natslive

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/natsversion"
)

// relay stands before a NATS server and says for each new connection of which build the server is. It can
// end, silence or refuse connections, and keep back the answers to stored messages.
type relay struct {
	url, target string

	mu    sync.Mutex
	build natsversion.HubBuild
	away  bool
	held  string
	acks  []func()
	links []*link
}

type link struct {
	user, name string
	silent     bool
	closed     bool
	client     net.Conn
}

func startRelay(t *testing.T, target string) *relay {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	r := &relay{url: "nats://" + listener.Addr().String(), target: parsed.Host, build: listed}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go r.join(client)
		}
	}()
	return r
}

func (r *relay) with(change func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
}

func (r *relay) name(build natsversion.HubBuild) { r.with(func() { r.build = build }) }

func (r *relay) leave(away bool) {
	r.with(func() { r.away = away })
	if away {
		r.end("")
	}
}

func (r *relay) end(name string) {
	r.with(func() {
		for _, l := range r.links {
			if strings.HasSuffix(l.name, name) {
				_ = l.client.Close()
			}
		}
	})
}

func (r *relay) silence(name string) {
	r.with(func() {
		for _, l := range r.links {
			l.silent = l.silent || strings.HasSuffix(l.name, name)
		}
	})
}

func (r *relay) opened() (names []string) {
	r.with(func() {
		for _, l := range r.links {
			names = append(names, l.user+" "+l.name)
		}
	})
	return names
}

func (r *relay) open(name string) (open int) {
	r.with(func() {
		for _, l := range r.links {
			if !l.closed && strings.HasSuffix(l.name, name) {
				open++
			}
		}
	})
	return open
}

func (r *relay) holdAnswers(stream string) { r.with(func() { r.held = `"stream":"` + stream + `"` }) }

func (r *relay) answersHeld() (n int) {
	r.with(func() { n = len(r.acks) })
	return n
}

func (r *relay) releaseAnswers() {
	r.with(func() {
		r.held = ""
		for _, send := range r.acks {
			send()
		}
		r.acks = nil
	})
}

func (r *relay) join(client net.Conn) {
	defer client.Close()
	l := &link{client: client}
	var away bool
	var build natsversion.HubBuild
	r.with(func() { away, build = r.away, r.build })
	if away {
		return
	}
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		return
	}
	defer server.Close()
	fromServer, fromClient := bufio.NewReader(server), bufio.NewReader(client)
	info, err := operation(fromServer, build)
	if err != nil {
		return
	}
	if _, err := client.Write(info); err != nil {
		return
	}
	line, err := fromClient.ReadString('\n')
	if err != nil {
		return
	}
	var login struct{ User, Name string }
	if json.Unmarshal([]byte(strings.TrimPrefix(line, "CONNECT ")), &login) != nil {
		return
	}
	l.user, l.name = login.User, login.Name
	r.with(func() { r.links = append(r.links, l) })
	defer r.with(func() { l.closed = true })
	if _, err := io.WriteString(server, line); err != nil {
		return
	}
	go func() {
		defer server.Close()
		_, _ = io.Copy(server, fromClient)
	}()
	for {
		sent, err := operation(fromServer, build)
		if err != nil {
			return
		}
		r.with(func() {
			switch {
			case l.silent:
			case r.held != "" && bytes.Contains(sent, []byte(r.held)) && bytes.Contains(sent, []byte(`"seq":`)):
				r.acks = append(r.acks, func() { _, _ = client.Write(sent) })
			default:
				_, err = client.Write(sent)
			}
		})
		if err != nil {
			return
		}
	}
}

func operation(server *bufio.Reader, build natsversion.HubBuild) ([]byte, error) {
	line, err := server.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(line))
	switch {
	case len(fields) == 0:
		return line, nil
	case fields[0] == "INFO":
		info := map[string]any{}
		if err := json.Unmarshal(line[len("INFO "):], &info); err != nil {
			return nil, err
		}
		info["version"], info["git_commit"] = build.Version, build.GitCommit
		if build.GitCommit == "" {
			delete(info, "git_commit")
		}
		named, err := json.Marshal(info)
		return fmt.Appendf(nil, "INFO %s\r\n", named), err
	case fields[0] == "MSG" || fields[0] == "HMSG":
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return nil, err
		}
		payload := make([]byte, size+2)
		_, err = io.ReadFull(server, payload)
		return append(line, payload...), err
	}
	return line, nil
}
