package accountgate

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsproof"
)

// Hub is a clustered hub. Service is a Service that selects its pods, whose Endpoints say where each
// server is.
type Hub struct{ Namespace, StatefulSet, Service string }

func (h Hub) servers(ctx context.Context, client kubernetes.Interface) ([]string, error) {
	held, err := client.AppsV1().StatefulSets(h.Namespace).Get(ctx, h.StatefulSet, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the StatefulSet %s/%s: %w", h.Namespace, h.StatefulSet, kubeclient.WithoutAddress(err))
	}
	first, count := kubeclient.DeclaredRange(held)
	return kubeclient.DeclaredServers(h.StatefulSet, first, count), nil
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

func (h Hub) compare(ctx context.Context, client kubernetes.Interface, port int) (digest string, err error) {
	names, err := h.servers(ctx, client)
	if err != nil {
		return "", err
	}
	return natsproof.Compare(ctx, natsproof.Hub{
		Servers: names,
		File: func(ctx context.Context) ([]byte, error) {
			file, err := hubfile.Now(ctx, client, h.Namespace, h.StatefulSet)
			return []byte(file.AuthConf), err
		},
		Read: func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
			servers, err := h.monitored(ctx, client, names, port)
			if err != nil {
				return nil, err
			}
			return natscensus.ReadMonitoredAccounts(ctx, servers, 0)
		},
	})
}
