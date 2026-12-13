package bus_test

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAProxyDialThatFindsNoServerPreservesTheNoServersIdentity(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testsocks5.StartClosed(t, hostOf(t, uri))
	urls := []string{withHost(t, uri, unresolvable)}
	dialClock := clocktest.New(time.Now())
	options := bus.Answered(t, bus.WithName(t.Name()), bus.WithEnvironment(proxied(proxy.Addr)), bus.WithDialClock(dialClock))
	connect := func() (*bus.Client, error) {
		timeout := 24 * time.Hour
		if giveUp, bounded := testwait.GiveUpAt(t); bounded {
			timeout = time.Until(giveUp)
			if timeout <= 0 {
				return nil, context.DeadlineExceeded
			}
		}
		return bus.Connect(urls, append(options, bus.WithConnectTimeout(timeout))...)
	}

	failed, err := bus.CallOnDialClock(t, dialClock, "connect through the closed proxy", connect)
	if failed != nil {
		bustest.Close(t, failed)
	}
	if !errors.Is(err, natsgo.ErrNoServers) {
		t.Fatalf("proxy dial finding no server answered %v, want errors.Is(nats.ErrNoServers)", err)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("proxy dial finding no server answered %v, want errors.Is(syscall.ECONNREFUSED): the proxy's own dial error", err)
	}
	if !strings.Contains(err.Error(), proxy.Addr) {
		t.Fatalf("proxy dial finding no server answered %v, want the proxy address %s", err, proxy.Addr)
	}

	proxy.Open(t)
	opened, err := bus.CallOnDialClock(t, dialClock, "connect through the opened proxy", connect)
	if err != nil {
		t.Fatalf("connect through the opened proxy: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, opened) })
	if proxy.Accepted() == 0 {
		t.Fatalf("the opened proxy accepted no connection")
	}
}
