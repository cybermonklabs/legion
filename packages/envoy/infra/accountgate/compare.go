package accountgate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

// Hub is a clustered hub. Service is a Service that selects its pods, whose Endpoints say where each
// server is.
type Hub struct{ Namespace, StatefulSet, Service string }

var errOtherServers = errors.New("declares other servers than when the comparison began. Run it again")

func (h Hub) servers(ctx context.Context, client kubernetes.Interface) (names []string, gap string, err error) {
	held, err := kubeclient.StatefulSet(ctx, client, h.Namespace, h.StatefulSet)
	if err != nil {
		return nil, "", err
	}
	first, count := kubeclient.DeclaredRange(held)
	return kubeclient.DeclaredServers(h.StatefulSet, first, count), statusGap(held), nil
}

func statusGap(hub *appsv1.StatefulSet) string {
	_, count := kubeclient.DeclaredRange(hub)
	switch {
	case hub.Status.ObservedGeneration != hub.Generation:
		return "its controller has not observed its last change, so its status does not tell which pods it has"
	case int(hub.Status.Replicas) <= count:
		return ""
	}
	return fmt.Sprintf("its status counts %d pods and it declares %d servers, so one that it does not declare still has a pod", hub.Status.Replicas, count)
}

func (h Hub) monitored(ctx context.Context, client kubernetes.Interface, names []string, port int) ([]natscensus.MonitoredServer, error) {
	held, err := client.CoreV1().Endpoints(h.Namespace).Get(ctx, h.Service, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the Endpoints %s/%s: %w", h.Namespace, h.Service, kubeclient.WithoutAddress(err))
	}
	servers := make([]natscensus.MonitoredServer, len(names))
	for i, name := range names {
		servers[i].Name = name
	}
	for _, subset := range held.Subsets {
		for _, address := range slices.Concat(subset.Addresses, subset.NotReadyAddresses) {
			var name string
			if address.TargetRef != nil {
				name = address.TargetRef.Name
			}
			i := slices.IndexFunc(servers, func(server natscensus.MonitoredServer) bool { return server.Name == name })
			if i < 0 {
				i, servers = len(servers), append(servers, natscensus.MonitoredServer{Name: name})
			}
			servers[i].URL = "http://" + net.JoinHostPort(address.IP, strconv.Itoa(port))
		}
	}
	return servers, nil
}

func (h Hub) compare(ctx context.Context, client kubernetes.Interface, port int, stores []natscensus.Store) (digest string, err error) {
	names, _, err := h.servers(ctx, client)
	if err != nil {
		return "", err
	}
	reads, end := context.WithCancel(ctx)
	defer end()
	var declared []natscensus.MonitoredServer
	return natsproof.Compare(reads, natsproof.Hub{
		Servers: names,
		File: func(context.Context) ([]byte, error) {
			file, err := hubfile.Now(ctx, client, h.Namespace, h.StatefulSet)
			return []byte(file.AuthConf), err
		},
		Read: func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
			now, gap, err := h.servers(ctx, client)
			if err != nil {
				return nil, err
			}
			if !slices.Equal(now, names) {
				end()
				return nil, fmt.Errorf("the StatefulSet %s/%s %w", h.Namespace, h.StatefulSet, errOtherServers)
			}
			servers, err := h.monitored(ctx, client, names, port)
			if err != nil {
				return nil, err
			}
			declared = servers[:len(names)]
			read, err := natscensus.ReadMonitoredAccounts(ctx, servers, 0)
			if gap != "" {
				err = errors.Join(err, fmt.Errorf("%w: the StatefulSet %s/%s: %s", natscensus.ErrPartial, h.Namespace, h.StatefulSet, gap))
			}
			return read, err
		},
	}, natsproof.Look{
		Stores: stores,
		Read: func(ctx context.Context) ([]natscensus.JSZ, error) {
			return natscensus.ReadMonitoredStores(ctx, declared, 0)
		},
	})
}
