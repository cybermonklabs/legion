package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

const (
	roleCheckWait  = 10 * time.Second
	roleCheckEvery = time.Second
)

var errRolesMoved = fmt.Errorf("Envoy's role service serves roles that %s=%s would send through the listener; set %s=%s",
	roleDeliverySetting, deliveryListener, roleDeliverySetting, roleDeliveryService)

type servedRoles interface {
	ListenerServesAll(ctx context.Context) (bool, error)
}

func (state *startupState) checkWhoServesRoles() {
	boot, clk, logger := state.boot, clock.Real(), slog.Default()
	if boot.RoleCaller.MachineID == "" {
		logger.Info("dispatch: Envoy was not asked who serves roles: the server has no machine id", "setting", machineIDSetting)
		return
	}
	client, err := connectRoleService(boot.RoleCaller, state.envoyConfig.Envoy.NatsURLs, state.env.lookup, boot.NATSCredential)
	if err != nil {
		slog.Error("dispatch: connect the role service", "error", err)
		state.exitBoot()
	}
	err = requireListenerServesAll(state.ctx, dispatchenvoy.NewRoleReader(boot.RoleCaller, client, clk, logger), clk, logger)
	client.Close()
	if err != nil {
		slog.Error("dispatch: refusing the start", "error", err)
		state.exitBoot()
	}
}

func requireListenerServesAll(ctx context.Context, served servedRoles, clk clock.Clock, log *slog.Logger) error {
	start := clk.Now()
	checking, cancel := clk.WithTimeout(ctx, roleCheckWait)
	defer cancel()
	for {
		all, err := served.ListenerServesAll(checking)
		switch {
		case err == nil && all:
			return nil
		case err == nil:
			return errRolesMoved
		case errors.Is(err, envoybus.ErrNobodyListens):
			log.Info("dispatch: no role service that holds roles runs, so the listener serves them all")
			return nil
		}
		if !errors.Is(err, envoybus.ErrRefused) && clk.Sleep(checking, roleCheckEvery) == nil && checking.Err() == nil {
			continue
		}
		if ctx.Err() == nil {
			log.Error("dispatch: Envoy did not say who serves roles; starting with every role at the listener",
				"setting", roleDeliverySetting, "waited", clk.Now().Sub(start), "error", err)
		}
		return nil
	}
}
