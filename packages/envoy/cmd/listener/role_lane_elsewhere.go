package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const roleLaneHandOverPause = 100 * time.Millisecond

var errRoleServiceRefusedLane = errors.New("the role service refused it")

func (f *roleForwarder) handOver(role string, item contracts.Envelope, origin string, sequence uint64) {
	f.pending.Go(func() {
		cfg := f.cfg
		cfg.roleLaneElsewhere.Inc([2]string{"side", string(cfg.sides.of(role).side)})
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), listenerLaneForwardTimeout)
		defer cancel()
		for {
			err := cfg.sides.atSide(ctx, rolelease.ActMessage, role, false, func() error {
				return keepRoleLaneMessage(cfg, role, item, origin, sequence, roleClaimUnread, "")
			}, func(roleSide) error {
				return cfg.passLaneMessage(ctx, role, item)
			})
			if err == nil {
				return
			}
			if errors.Is(err, errRoleServiceRefusedLane) || errors.Is(err, errRoleCallTooLarge) || cfg.clk().Sleep(ctx, roleLaneHandOverPause) != nil {
				applyDeliveryOutcome(cfg, item, deliveryOutcome{
					metricStatus: "failed",
					log: func(logger *logging.Logger) {
						logger.Error("listener could not hand a message that a program published on a role's subject to the side that serves the role",
							slog.String("role", role), slog.String("event_id", item.EventID),
							slog.String("source", item.Source), slog.String("source_session", item.SourceSession), slog.String("error", err.Error()))
					},
					exceptionReason: "delivery_failed",
				})
				return
			}
		}
	})
}

func (cfg listenerDeliveryHandlerConfig) passLaneMessage(ctx context.Context, role string, item contracts.Envelope) error {
	name, err := contracts.RoleClaimOf(role)
	if err != nil {
		return err
	}
	item.DedupeKey = cmp.Or(item.DedupeKey, item.EventID) + "." + textDigest(item)
	item.SourceSession = ""
	envelope, err := json.Marshal(item)
	if err != nil {
		return err
	}
	projects := contracts.SubjectProjects(item.Topic)
	slices.Sort(projects)
	answer, err := cfg.sides.service.send(ctx, roleCaller{
		Kind: native.RoleCallerUnnamed, Identity: native.RoleUnnamedIdentity, Scope: publicScope(native.RoleUnverified),
	}, native.RoleSendRequest{
		PublicationID: item.DedupeKey, Role: name.Role, Project: name.Project, Projects: projects, Envelope: envelope, DeliveryMode: native.RoleDeliveryOrdinary,
	})
	switch {
	case err != nil:
		return err
	case answer.Outcome == native.RoleSendOutcomeRefused:
		return fmt.Errorf("%w: %s", errRoleServiceRefusedLane, answer.Reason)
	case answer.Outcome == native.RoleSendOutcomeUnavailable:
		return fmt.Errorf("the role service took no message now: %s", answer.Reason)
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		metricStatus: "delivered",
		log: func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelInfo, "listener handed a message that a program published on a role's subject to the role service",
				"", item.Topic, item.EventID, "delivered", slog.String("role", role), slog.String("outcome", answer.Outcome))
		},
	})
	return nil
}
