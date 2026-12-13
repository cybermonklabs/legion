package writerhold

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Monitor is one declared server's HTTP monitoring port.
type Monitor interface {
	// Get reads path, with its query, and decodes the JSON answer into into.
	Get(ctx context.Context, path string, into any) error
}

// monitorRead bounds one read of a monitoring endpoint. A server that does not answer in it is
// UNKNOWN to the step that asked.
const monitorRead = 10 * time.Second

// maxMonitorAnswer bounds an answer's body: the largest is a /connz page of 1,024 connections.
const maxMonitorAnswer = 64 << 20

// httpMonitor reads the monitoring port at base, http://<host>:<port>.
type httpMonitor struct {
	base   string
	client *http.Client
}

// NewHTTPMonitor is the Monitor of the monitoring port at base, http://<host>:<port>, read through
// client (http.DefaultClient when nil).
func NewHTTPMonitor(base string, client *http.Client) Monitor {
	if client == nil {
		client = http.DefaultClient
	}
	return httpMonitor{base: strings.TrimSuffix(base, "/"), client: client}
}

func (m httpMonitor) Get(ctx context.Context, path string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, monitorRead)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.base+path, nil)
	if err != nil {
		return err
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMonitorAnswer))
	if err != nil {
		return fmt.Errorf("read the answer to %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		text := strings.TrimSpace(string(body))
		if len(text) > 200 {
			text = text[:200]
		}
		return fmt.Errorf("%s answered %d: %s", path, resp.StatusCode, text)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("%s answered a body that does not decode: %w", path, err)
	}
	return nil
}

// Varz is the part of a server's /varz the hold reads.
type Varz struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	Version    string `json:"version"`
	// ConfigDigest is the digest of the configuration the server runs (nats-server's
	// conf.ParseFileWithChecksDigest over its configuration file).
	ConfigDigest string `json:"config_digest"`
	// AuthTimeout is the server's authorization timeout, in seconds.
	AuthTimeout float64 `json:"auth_timeout"`
	// Start is when the server's process started (nats-server's s.start): the same for the
	// process's life, and new at each start.
	Start time.Time `json:"start"`
}

// Route is one route of a server's /routez.
type Route struct {
	RID        uint64 `json:"rid"`
	RemoteID   string `json:"remote_id"`
	RemoteName string `json:"remote_name"`
}

// Routez is the part of a server's /routez the hold reads.
type Routez struct {
	ServerID string  `json:"server_id"`
	Routes   []Route `json:"routes"`
}

// Leafz is the part of a server's /leafz the hold reads.
type Leafz struct {
	Leafnodes int `json:"leafnodes"`
}

// Gatewayz is the part of a server's /gatewayz the hold reads.
type Gatewayz struct {
	Name     string                     `json:"name"`
	Outbound map[string]json.RawMessage `json:"outbound_gateways"`
	Inbound  map[string]json.RawMessage `json:"inbound_gateways"`
}

// ConnInfo is the part of one /connz connection the hold reads. /connz leaves Account empty for a
// connection in $G (nats-server v2.15.1 monitor.go:471-473), so an empty Account is $G.
type ConnInfo struct {
	CID            uint64 `json:"cid"`
	Name           string `json:"name"`
	AuthorizedUser string `json:"authorized_user"`
	Account        string `json:"account"`
	IP             string `json:"ip"`
	Port           int    `json:"port"`
}

// Connz is one /connz page.
type Connz struct {
	ServerID    string     `json:"server_id"`
	Total       int        `json:"total"`
	Offset      int        `json:"offset"`
	Limit       int        `json:"limit"`
	Connections []ConnInfo `json:"connections"`
}

// Jsz is the part of a server's /jsz the recovery mode (accounts=true&streams=true) and the
// source-closure proof (acc=$G&streams=true&config=true&raft=true) read (nats-server v2.15.3
// server/monitor.go, JSInfo): the server's id, its JetStream meta group as the server sees it, and
// each account's streams the server holds a copy of.
type Jsz struct {
	ServerID string       `json:"server_id"`
	Meta     *JszMeta     `json:"meta_cluster"`
	Accounts []JszAccount `json:"account_details"`
}

// JszMeta is the part of /jsz's meta_cluster the recovery mode reads: the meta group's leader, by
// server name, which nats-server leaves out while the group has none.
type JszMeta struct {
	Leader string `json:"leader"`
}

// JszAccount is one account of /jsz's account_details, with its streams' stream_detail.
type JszAccount struct {
	Name    string      `json:"name"`
	Streams []JszStream `json:"stream_detail"`
}

// JszStream is one stream of an account's stream_detail: its name and its group as this server sees
// it, and, with raft=true and config=true, its Raft group's name and its configuration.
type JszStream struct {
	Name      string     `json:"name"`
	Cluster   JszCluster `json:"cluster"`
	RaftGroup string     `json:"stream_raft_group"`
	// Config is the configuration this server runs the stream with: nats-server answers the
	// stream's own (stream.config()), with only its placement and retention taken from the meta
	// layer's assignment (targetStreamConfig), so a member that has not installed an update still
	// shows its old sources here.
	Config *JszStreamConfig `json:"config"`
}

// JszStreamConfig is the part of a stream's running configuration the hold reads.
type JszStreamConfig struct {
	Sources []JszStreamSource `json:"sources"`
}

// JszStreamSource is one source of a stream's running configuration, by the stream it reads.
type JszStreamSource struct {
	Name string `json:"name"`
}

// JszCluster is the part of a stream's cluster the recovery mode reads: its group's leader, by
// server name, "" while the group has none.
type JszCluster struct {
	Leader string `json:"leader"`
}

// RaftzGroup is the part of one raft group of /raftz the hold reads. ID, Leader and each key of
// Peers are node ids, ID this server's own.
type RaftzGroup struct {
	ID        string `json:"id"`
	Term      uint64 `json:"term"`
	Leader    string `json:"leader"`
	Committed uint64 `json:"committed"`
	Applied   uint64 `json:"applied"`
	// Peers are the group's other members: /raftz leaves this server out.
	Peers map[string]RaftzPeer `json:"peers"`
}

// RaftzPeer is one other member of a raft group as this server sees it: its server name, and Known
// false while a membership change of it is pending.
type RaftzPeer struct {
	Name  string `json:"name"`
	Known bool   `json:"known"`
}

// Raftz is /raftz: each account's raft groups, by group name.
type Raftz map[string]map[string]RaftzGroup

// IPQueuez is /ipqueuesz: the server's internal queues, by name. With all=true it lists every
// registered queue, an idle one included; without, only those holding work. Its queues filter keeps
// only the names holding the filter's text.
type IPQueuez map[string]IPQueue

// IPQueue is one internal queue of /ipqueuesz.
type IPQueue struct {
	Pending    int `json:"pending"`
	InProgress int `json:"in_progress"`
}

// Healthz is the part of a server's /healthz answer the hold reads.
type Healthz struct {
	Status string `json:"status"`
	Error  string `json:"error"`
}
