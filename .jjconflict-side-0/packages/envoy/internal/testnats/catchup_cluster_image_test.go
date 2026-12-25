//go:build natslive

package testnats

import (
	"context"
	"net"
	"net/url"
	"testing"

	"github.com/docker/go-connections/nat"
)

// Each member of an image catch-up cluster publishes every port it exposes, the client's, the
// route's and the monitoring endpoint's, on one address alone: a loopback address of the test's
// host where the Docker daemon is local, as StartImage publishes its client port, and the address
// the test reaches a remote daemon at, never every interface, so no other host reaches the test
// accounts through the members' no_auth_user; and the member's client and monitoring URLs name the
// address and port each is published on.
func TestAnImageCatchupClusterPublishesItsPortsOnOneAddressAlone(t *testing.T) {
	local, err := localDaemon(context.Background())
	if err != nil {
		t.Fatalf("find where the Docker daemon publishes a container's ports: %v", err)
	}
	for i, ctr := range startCatchupImageContainers(t, HubImage, "") {
		info, err := ctr.Inspect(context.Background())
		if err != nil {
			t.Fatalf("inspect catch-up cluster member %s: %v", memberName(i), err)
		}
		for _, port := range catchupImagePorts {
			bindings := info.NetworkSettings.Ports[port]
			if len(bindings) == 0 {
				t.Errorf("member %s publishes no %s", memberName(i), port)
			}
			for _, binding := range bindings {
				ip := net.ParseIP(binding.HostIP)
				if ip == nil || ip.IsUnspecified() || (local && !ip.IsLoopback()) {
					t.Errorf("member %s publishes %s on %q:%s, want a loopback address alone for a local daemon and the daemon's address for a remote one", memberName(i), port, binding.HostIP, binding.HostPort)
				}
			}
		}
		for _, published := range []struct {
			port   nat.Port
			scheme string
		}{{imageClientPort, "nats"}, {imageMonitorPort, "http"}} {
			address := imagePortURL(t, ctr, published.port, published.scheme)
			parsed, err := url.Parse(address)
			if err != nil {
				t.Fatalf("member %s's URL %q of %s: %v", memberName(i), address, published.port, err)
			}
			binding := info.NetworkSettings.Ports[published.port][0]
			if parsed.Hostname() != binding.HostIP || parsed.Port() != binding.HostPort {
				t.Errorf("member %s's URL of %s is %s, want the published %s:%s", memberName(i), published.port, address, binding.HostIP, binding.HostPort)
			}
		}
	}
}

// A member publishes on loopback ports of the test's host where the Docker daemon is local, by
// localhost or a loopback address, and on the daemon's own address, each port of Docker's choosing,
// where it is remote; a daemon host that names every interface is refused.
func TestAnImageMemberPublishesOnLoopbackOrOnARemoteDaemonsAddress(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1", "::1"} {
		publishOn, err := publishingFor(host)
		if err != nil {
			t.Fatalf("the publishing of a daemon on %s: %v", host, err)
		}
		address, ports, err := publishOn(len(catchupImagePorts))
		if ip := net.ParseIP(address); err != nil || ip == nil || !ip.IsLoopback() || len(ports) != len(catchupImagePorts) {
			t.Errorf("a daemon on %s publishes on %q %v (%v), want a loopback address with a port for each", host, address, ports, err)
		}
	}
	publishOn, err := publishingFor("10.1.2.3")
	if err != nil {
		t.Fatalf("the publishing of a remote daemon: %v", err)
	}
	if address, ports, err := publishOn(len(catchupImagePorts)); err != nil || address != "10.1.2.3" || len(ports) != len(catchupImagePorts) {
		t.Errorf("a daemon on 10.1.2.3 publishes on %q %v (%v), want 10.1.2.3 with a port of Docker's choosing for each", address, ports, err)
	}
	for _, host := range []string{"0.0.0.0", "::"} {
		if _, err := publishingFor(host); err == nil {
			t.Errorf("a daemon on %s publishes with no error, want a refusal of every interface", host)
		}
	}
}
