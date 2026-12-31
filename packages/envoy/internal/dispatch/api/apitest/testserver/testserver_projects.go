//go:build testhooks

package testserver

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/accesslist"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

type ProjectsTestOptions struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	AccessList               *accesslist.Keeper
	KeepsAccessList          bool
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            bool
	PrivateSwitches          core.PrivateSwitches
	RowRules                 core.RowRules
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	ExclusionRosterReaders   map[string]string
}

func projectsTestInput(options ProjectsTestOptions) api.ProjectsDepsInput {
	return api.ProjectsDepsInput{
		Admins:                   options.Admins,
		AccessAccounts:           options.AccessAccounts,
		AccessList:               cmp.Or(options.AccessList, accesslist.Without(errors.New("this test server was given none"))),
		PrivacyStores:            options.PrivacyStores,
		PrivateSwitch:            options.PrivateSwitch,
		PrivateSwitches:          options.PrivateSwitches,
		RowRules:                 options.RowRules,
		ProjectRepositoryReaders: options.ProjectRepositoryReaders,
		SessionMoveConsumers:     options.SessionMoveConsumers,
		ExclusionRosterReaders:   options.ExclusionRosterReaders,
	}
}

// RunAccessList runs a Keeper over database until end or the end of the test, and answers the key it signs with. No NATS
// answers it, so it numbers the list and gives it out, and stores nothing outside.
func RunAccessList(t testing.TB, database *store.Store) (keeper *accesslist.Keeper, key *ecdsa.PrivateKey, end func()) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make the access list's key: %v", err)
	}
	outside, err := envoybus.ConnectAccessList("dispatch", []string{"nats://127.0.0.1:1"}, func(string) (string, bool) { return "", false },
		natscred.Credential{}, natsgrant.DispatchReplyPrefix("example-dispatch"))
	if err != nil {
		t.Fatalf("connect to the access list's bucket: %v", err)
	}
	t.Cleanup(outside.Close)
	keeper, err = accesslist.New(accesslist.Config{DB: storetest.SecondProcess(t, database).Pool, Outside: outside, Key: key,
		Logger: slog.New(slog.NewTextHandler(&logtest.Buffer{}, nil))})
	if err != nil {
		t.Fatalf("make the access list's keeper: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { keeper.Run(ctx, nil) })
	end = func() {
		stop()
		running.Wait()
	}
	t.Cleanup(end)
	return keeper, key, end
}
