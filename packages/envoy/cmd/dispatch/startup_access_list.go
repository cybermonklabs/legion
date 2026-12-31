package main

import (
	"crypto/x509"
	"encoding/base64"
	"errors"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/accesslist"
	"github.com/sjawhar/envoy/natsgrant"
)

func accessListLacks(boot bootConfig) error {
	switch {
	case boot.NATSDisabled:
		return errors.New("Dispatch runs without NATS")
	case boot.AccessList.key == nil:
		return errors.New(accessListKeySetting + " is not set")
	case boot.MachineID == "":
		return errors.New(machineIDSetting + " is not set")
	case boot.NATSCredential.StaticUser():
		return errors.New("Dispatch connects as a static NATS user, whose grant holds none of the bucket's calls")
	}
	return nil
}

func (state *startupState) prepareAccessList() (closeBucket func()) {
	if lacks := accessListLacks(state.boot); lacks != nil {
		slog.Info("dispatch: gives no access list and keeps none outside its database", "reason", lacks)
		state.accessList = accesslist.Without(lacks)
		return func() {}
	}
	outside, err := envoybus.ConnectAccessList("dispatch-access-list", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential,
		natsgrant.DispatchReplyPrefix(state.boot.MachineID), state.natsTries.After(state.natsClient))
	if err != nil {
		slog.Error("dispatch: connect to the access list's bucket", "error", err)
		state.exitBoot()
	}
	key := state.boot.AccessList.key
	state.accessList, err = accesslist.New(accesslist.Config{DB: state.database.Pool, Outside: outside, Key: key, OldKeys: state.boot.AccessList.oldKeys})
	if err != nil {
		slog.Error("dispatch: make the access list's keeper", "error", err)
		state.exitBoot()
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		slog.Error("dispatch: name the access list's public key", "error", err)
		state.exitBoot()
	}
	slog.Info("dispatch: signs the access list", "public_key", base64.StdEncoding.EncodeToString(public))
	return func() { closeNATSOnExit(clock.Real(), "access-list", outside.Close) }
}

func (state *startupState) startAccessList() {
	if state.accessList.Kept() == nil {
		state.runner.startJob(jobAccessList, func() { state.accessList.Run(state.ctx, state.wakes.accessList) })
	}
}
