package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/quotametrics"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGitHubQuotaMetricsPortJoinsBootAndStop(t *testing.T) {
	bootOptions := brokerBoot{
		LoadPolicy:    func(context.Context) (*policy.Current, error) { return nil, nil },
		StartListener: func(_ context.Context, _ *policy.Current, onConnected func()) { onConnected() },
		Listen:        listenTCP("127.0.0.1:0"),
		ListenMetrics: listenTCP("127.0.0.1:0"),
		ListenWait:    bootListenWait,
		Catchup:       func(context.Context, *policy.Current) error { return nil },
		Log:           orderingLog(),
	}
	for _, addr := range []string{"", "127.0.0.1:0"} {
		bootOptions.ListenGitHubQuotaMetrics = githubQuotaMetricsListen(addr)
		started, err := boot(t.Context(), bootOptions)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(started.EndServing)
		t.Cleanup(func() { started.Listener.Close(); started.MetricsListener.Close() })
		listener := started.GitHubQuotaMetricsListener
		if addr == "" {
			if listener != nil {
				t.Cleanup(func() { listener.Close() })
				t.Fatal("unset address acquired a quota socket")
			}
			continue
		}
		if listener == nil {
			t.Fatal("boot did not return the configured quota listener")
		}
		t.Cleanup(func() { listener.Close() })
		server := &http.Server{Handler: quotametrics.Handler(githubrate.NewQuotaObserver(nil, nil))}
		t.Cleanup(func() { server.Close() })
		served := make(chan error, 1)
		go func() { served <- server.Serve(listener) }()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+listener.Addr().String()+"/metrics", nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("quota scrape = %d, want 200", response.StatusCode)
		}
		quotaDrained := make(chan struct{})
		stop(t.Context(), brokerStop{
			Draining: func(bool) {},
			Shutdown: func(context.Context) error {
				testwait.Receive(t, "quota shutdown to run beside the API shutdown", quotaDrained)
				return nil
			},
			ShutdownGitHubQuotaMetrics: func(ctx context.Context) error {
				err := server.Shutdown(ctx)
				close(quotaDrained)
				return err
			},
			EndServing: started.EndServing,
			CloseStore: func() {},
			Log:        orderingLog(),
		})
		select {
		case err := <-served:
			if !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("quota Serve returned %v, want http.ErrServerClosed", err)
			}
		case <-testwait.Context(t).Done():
			t.Fatal("quota Serve did not exit after stop")
		}
		if _, err := listener.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("quota listener Accept returned %v after stop, want net.ErrClosed", err)
		}
	}
}
