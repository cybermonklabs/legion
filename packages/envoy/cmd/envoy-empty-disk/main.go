// Command envoy-empty-disk admits a hub's empty JetStream disk before nats-server starts.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/emptydisk"
	"github.com/cybermonklabs/legion/packages/envoy/hubcompare"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

type peerFlags []string

func (p *peerFlags) String() string         { return strings.Join(*p, ",") }
func (p *peerFlags) Set(value string) error { *p = append(*p, value); return nil }

func run(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("envoy-empty-disk", flag.ContinueOnError)
	flags.SetOutput(stderr)
	server := flags.String("server", "", "this server's exact NATS server_name")
	serverNames := flags.String("servers", "", "three comma-separated NATS server names")
	otherNames := flags.String("other-servers", "", "optional comma-separated server names of another hub, whose lacking-server entries do not hold this server")
	namespace := flags.String("namespace", "", "hub namespace for peer DNS")
	headless := flags.String("headless-service", "envoy-nats-headless", "headless Service for peer DNS")
	port := flags.Int("monitor-port", 8222, "each peer's monitoring port")
	storeRoot := flags.String("store-dir", "", "configured jetstream.store_dir root, before NATS appends jetstream")
	permissionFile := flags.String("permission-file", "/etc/envoy-empty-disks/"+emptydisk.PermissionDataKey, "projected temporary permissions file")
	lackingDir := flags.String("lacking-dir", "/etc/envoy-lacking-servers", "projected envoy-lacking-servers ConfigMap directory")
	var explicitPeers peerFlags
	flags.Var(&explicitPeers, "peer", "peer name=monitoring URL; repeat for both other servers instead of DNS")
	refuse := func(err error) int { fmt.Fprintf(stderr, "envoy-empty-disk: %v\n", err); return 2 }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		return refuse(errors.New("positional arguments are not accepted"))
	}
	servers := strings.Split(*serverNames, ",")
	if *server == "" || len(servers) != 3 || !slices.Contains(servers, *server) {
		return refuse(errors.New("--server and --servers must name this server and its two distinct peers"))
	}
	for i, name := range servers {
		if !dnsLabel(name) || slices.Contains(servers[:i], name) {
			return refuse(errors.New("--servers requires three distinct DNS-label server names"))
		}
	}
	var others []string
	if *otherNames != "" {
		others = strings.Split(*otherNames, ",")
	}
	for _, name := range others {
		if !dnsLabel(name) || slices.Contains(servers, name) {
			return refuse(errors.New("--other-servers requires DNS-label server names that are not in --servers"))
		}
	}
	if *storeRoot == "" || !filepath.IsAbs(*storeRoot) {
		return refuse(errors.New("--store-dir requires the absolute configured jetstream.store_dir root"))
	}
	if *port < 1 || *port > 65535 {
		return refuse(errors.New("--monitor-port must be between 1 and 65535"))
	}
	if !filepath.IsAbs(*permissionFile) || !filepath.IsAbs(*lackingDir) {
		return refuse(errors.New("permission and lacking mount paths must be absolute"))
	}
	peers := make([]hubcompare.Endpoint, 0, 2)
	if len(explicitPeers) != 0 {
		if len(explicitPeers) != 2 {
			return refuse(errors.New("--peer must name both other servers exactly once"))
		}
		for _, value := range explicitPeers {
			name, address, ok := strings.Cut(value, "=")
			if !ok || name == *server || !slices.Contains(servers, name) {
				return refuse(errors.New("--peer requires another declared server name=URL"))
			}
			for _, peer := range peers {
				if peer.Name == name {
					return refuse(errors.New("--peer repeats a server"))
				}
			}
			endpoint := hubcompare.Endpoint{Name: name, URL: address}
			if _, err := endpoint.Origin(); err != nil {
				return refuse(err)
			}
			peers = append(peers, endpoint)
		}
	} else {
		if !dnsLabel(*namespace) || !dnsLabel(*headless) {
			return refuse(errors.New("--namespace and --headless-service require DNS labels"))
		}
		for _, name := range servers {
			if name != *server {
				peers = append(peers, hubcompare.Endpoint{Name: name, URL: "http://" + net.JoinHostPort(name+"."+*headless+"."+*namespace+".svc.cluster.local", strconv.Itoa(*port))})
			}
		}
	}
	client := redirects.Refused(&http.Client{Timeout: 5 * time.Second})
	defer client.CloseIdleConnections()
	source := emptydisk.FileSource{Files: os.DirFS("/"), PermissionFile: *permissionFile, LackingDir: *lackingDir, Peers: peers, Monitor: hubcompare.Monitor{Client: client}, Server: *server}
	gate := emptydisk.Gate{StoreDir: *storeRoot, Server: *server, Servers: servers, OtherServers: others, Source: source, Log: slog.New(slog.NewJSONHandler(stderr, nil))}
	if err := gate.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "envoy-empty-disk: %v\n", err)
		return 1
	}
	return 0
}

func dnsLabel(value string) bool {
	if len(value) == 0 || len(value) > 63 {
		return false
	}
	for i, ch := range value {
		if ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' {
			continue
		}
		if ch == '-' && i > 0 && i < len(value)-1 {
			continue
		}
		return false
	}
	return true
}
