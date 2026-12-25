//go:build natslive

package catchup_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func TestATokenRenewalReplacesNoSendingOrPinnedSocket(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold, TokenLife: 5 * time.Minute})
	cluster.Callout().SetSendingLife(40 * time.Second)
	catchuptest.CreateStores(t, cluster)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	service := catchuptest.StartWith(t, cluster, func(config *catchup.Config) {
		catchup.SetHooks(config, catchup.Hooks{SendingLife: 40 * time.Second, PinnedRenewBefore: time.Minute, SendHeld: func(ctx context.Context, _ bus.SubjectWrite) {
			once.Do(func() {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
		}})
	})
	sender := catchup.SendingClientForTest(service)
	pinned, err := catchup.PinnedForTest(service)
	if err != nil {
		t.Fatal(err)
	}
	socket, pin := sender.Connection(), pinned.Connection()
	answered := make(chan error, 1)
	go func() {
		answered <- catchup.SendOnForTest(testwait.Context(t), service, sender, bus.SubjectWrite{Subject: queuedReplies + ".keeper", Data: []byte("held")})
	}()
	testwait.Receive(t, "the sending connection to hold a send", entered)
	cluster.RenewToken(t)
	later, err := os.ReadFile(cluster.TokenFile())
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(later))
	testwait.Until(t, "the reconnecting clients' keepers to present the later token", func() (bool, bool) {
		store, answer := false, false
		for _, dial := range cluster.Callout().Requests() {
			if dial.Token == token && dial.Admitted && !strings.HasSuffix(dial.Name, " probe") {
				if strings.HasPrefix(dial.Name, catchup.ServiceName+"-store") {
					store = true
				}
				if strings.HasPrefix(dial.Name, catchup.ServiceName+"-answer") {
					answer = true
				}
			}
		}
		return store && answer, store && answer
	})
	testwait.Span(t, time.Second+sendingDialTimeout+sendingRouteAllowance, "each token keeper has its one-second poll plus a probe dial and fixture routing allowance to replace a socket")
	if sender.Connection() != socket || pinned.Connection() != pin || !sender.Connected() || !pinned.Connected() || socket.Stats().Reconnects != 0 || pin.Stats().Reconnects != 0 {
		t.Error("renewing the token replaced a sending or pinned socket")
	}
	for _, dial := range cluster.Callout().Requests() {
		if dial.Token == token && dial.User == natscred.CatchupAnswerUser && dial.Name == socket.Opts.Name {
			t.Errorf("the held sending client reconnected with the later token: %s", dial.Name)
		}
	}
	close(release)
	testwait.Receive(t, "the held send to finish", answered)
}
