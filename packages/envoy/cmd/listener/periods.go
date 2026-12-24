package main

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/session"
)

const periodCapEnvVar = "ENVOY_PERIOD_CAP"

const (
	interestReapInterval   = 5 * time.Minute
	interestMarkerInterval = 5 * time.Minute
	mergeStateRetryMax     = time.Minute
)

// readPeriodCap reads periodCapEnvVar: unset or blank is no cap, and anything but a positive Go
// duration is refused naming the variable, so a typo never runs a test at production's periods.
func readPeriodCap(lookup func(string) (string, bool)) (time.Duration, error) {
	raw, _ := lookup(periodCapEnvVar)
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, nil
	}
	limit, err := time.ParseDuration(value)
	if err != nil || limit <= 0 {
		return 0, fmt.Errorf("invalid %s %q: want a positive Go duration such as 5s, or unset for production's periods", periodCapEnvVar, value)
	}
	return limit, nil
}

// listenerIntervals are the periods the listener's settings give three of its loops; the
// consumers' inactive threshold is derived from the uncapped values.
type listenerIntervals struct {
	sessionReap, roleClaimReap, sessionConsumerSweep time.Duration
}

func readListenerIntervals(logger *slog.Logger, lookup func(string) (string, bool)) (listenerIntervals, error) {
	sessionReap, err := envconf.PositiveDuration(logger, lookup, "ENVOY_SESSION_REAP_INTERVAL", defaultSessionReapInterval)
	if err != nil {
		return listenerIntervals{}, err
	}
	roleClaimReap, err := envconf.PositiveDuration(logger, lookup, "ENVOY_ROLE_CLAIM_REAP_INTERVAL", defaultRoleClaimReapInterval)
	if err != nil {
		return listenerIntervals{}, err
	}
	sessionConsumerSweep, err := envconf.PositiveDuration(logger, lookup, "ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL", defaultSessionConsumerSweepInterval)
	if err != nil {
		return listenerIntervals{}, err
	}
	return listenerIntervals{sessionReap: sessionReap, roleClaimReap: roleClaimReap, sessionConsumerSweep: sessionConsumerSweep}, nil
}

// listenerPeriods is the period of each periodic loop of the listener that can send a JetStream
// request, the ceiling of each retry loop of that work, and the ceiling of the relay's
// redelivery delay. Every loop and retry reads its period here and nowhere else.
type listenerPeriods struct {
	keep                    time.Duration
	streamSubjects          time.Duration
	selfHealth              time.Duration
	missingBucketLog        time.Duration
	interestReap            time.Duration
	roleClaimReap           time.Duration
	sessionReap             time.Duration
	sessionConsumerSweep    time.Duration
	keptRoleSweep           time.Duration
	interestMarkers         time.Duration
	edgeRepositories        time.Duration
	listenerReady           time.Duration
	presence                time.Duration
	privateProjects         time.Duration
	ciRepairsRetry          time.Duration
	ciRepairsDeniedRetry    time.Duration
	mergeStateRetryMax      time.Duration
	mergeStatePublish       time.Duration
	mergeStateScan          time.Duration
	legionAgentsRetryMax    time.Duration
	knownSessionSweep       time.Duration
	knownSessionMarkerPurge time.Duration
	ciExpiryRetry           time.Duration
	ciExpirySweep           time.Duration
	relayNakDelayMax        time.Duration
}

// listenerPeriodsUnder is each period of listenerPeriods under limit: production's, or limit
// where production's is longer. A limit of zero changes none.
func listenerPeriodsUnder(limit time.Duration, set listenerIntervals) listenerPeriods {
	capped := func(period time.Duration) time.Duration {
		if limit > 0 && period > limit {
			return limit
		}
		return period
	}
	return listenerPeriods{
		keep:                    capped(bus.DefaultKeepInterval),
		streamSubjects:          capped(bus.StreamSubjectsRefresh),
		selfHealth:              capped(listenerSelfHealthInterval),
		missingBucketLog:        capped(missingBucketLogInterval),
		interestReap:            capped(interestReapInterval),
		roleClaimReap:           capped(set.roleClaimReap),
		sessionReap:             capped(set.sessionReap),
		sessionConsumerSweep:    capped(set.sessionConsumerSweep),
		keptRoleSweep:           capped(roleWakeInterval),
		interestMarkers:         capped(interestMarkerInterval),
		edgeRepositories:        capped(edgeRepositoryRefresh),
		listenerReady:           capped(listenerReadyInterval),
		presence:                capped(listenerPresenceInterval),
		privateProjects:         capped(privateProjectsRefresh),
		ciRepairsRetry:          capped(ciRepairsRetry),
		ciRepairsDeniedRetry:    capped(ciRepairsDeniedRetry),
		mergeStateRetryMax:      capped(mergeStateRetryMax),
		mergeStatePublish:       capped(mergestate.PublishInterval),
		mergeStateScan:          capped(mergestate.ScanInterval),
		legionAgentsRetryMax:    capped(legionAgentRetryMaxWait),
		knownSessionSweep:       capped(session.KnownSessionSweepInterval),
		knownSessionMarkerPurge: capped(kvchunk.MarkerGrace),
		ciExpiryRetry:           capped(cistore.ExpiryRetry),
		ciExpirySweep:           capped(cistore.ExpirySweep),
		relayNakDelayMax:        capped(relayNakDelayMax),
	}
}
