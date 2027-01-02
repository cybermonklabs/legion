package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	firstConnectionWaitSetting = "DISPATCH_CONNECTION_WAIT_FIRST"
	laterConnectionWaitSetting = "DISPATCH_CONNECTION_WAIT_LATER"
	requestShareSetting        = "DISPATCH_CONNECTION_REQUEST_SHARE"
)

var _ = declareSettingGroup(settingGroup{
	Order: 34,
	Settings: []setting{
		{Name: firstConnectionWaitSetting, Default: fmt.Sprintf("`%s`", connwait.DefaultBounds.First), Required: "no",
			Description: "How long a request waits in all for its first pooled database connection, a positive Go duration such as `500ms`." +
				" Past it Dispatch refuses the request with 429 `OVERLOADED`, or with 503 `DATABASE_BUSY` where the request has called another service." +
				" It holds on the shared pool and on the event horizon pool, and never for background work."},
		{Name: laterConnectionWaitSetting, Default: fmt.Sprintf("`%s`", connwait.DefaultBounds.Later), Required: "no",
			Description: "How long a request waits for each connection after its first, a Go duration no shorter than `" + firstConnectionWaitSetting + "`." +
				" Past it Dispatch refuses the request with 503 `DATABASE_BUSY`. A request that has committed waits without a limit."},
		{Name: requestShareSetting, Default: fmt.Sprintf("`%v`", store.DefaultRequestShare), Required: "no",
			Description: "The share of the shared pool's connections, above 0 and at most 1, up to which Dispatch lets a new request in." +
				" A new request waits while the connections that requests have or wait for reach that share, and is refused past `" + firstConnectionWaitSetting + "`." +
				" A request that has had a connection never waits for that. At 1, requests that have started only go before new ones; a lower share keeps connections free for the server's own work."},
	},
})

func connectionWaits(env settingValues, problems *settingProblems) connwait.Bounds {
	bounds := connwait.DefaultBounds
	read := func(name string, bound *time.Duration) {
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return
		}
		value, err := time.ParseDuration(raw)
		if err != nil || value <= 0 {
			problems.invalid(name, fmt.Errorf("%s=%q (expected a positive Go duration, such as %s)", name, raw, *bound))
			return
		}
		*bound = value
	}
	read(firstConnectionWaitSetting, &bounds.First)
	read(laterConnectionWaitSetting, &bounds.Later)
	if !problems.has(firstConnectionWaitSetting, laterConnectionWaitSetting) && bounds.Check() != nil {
		problems.group("invalid", fmt.Errorf("%s=%s is longer than %s=%s; a later wait is no shorter than the first",
			firstConnectionWaitSetting, bounds.First, laterConnectionWaitSetting, bounds.Later), firstConnectionWaitSetting, laterConnectionWaitSetting)
	}
	return bounds
}

func requestShare(env settingValues, problems *settingProblems) float64 {
	raw := strings.TrimSpace(env.get(requestShareSetting))
	if raw == "" {
		return store.DefaultRequestShare
	}
	share, err := strconv.ParseFloat(raw, 64)
	if err != nil || store.CheckRequestShare(share) != nil {
		problems.invalid(requestShareSetting, fmt.Errorf("%s=%q (expected a number above 0 and at most 1, such as 0.5)", requestShareSetting, raw))
		return store.DefaultRequestShare
	}
	return share
}

func registerConnectionWaitMetrics(registry *metrics.Registry, bounds connwait.Bounds) {
	registry.NewFloatGauge("dispatch_db_first_connection_wait_bound_seconds",
		"How long a request waits in all for its first pooled connection before Dispatch refuses it ("+firstConnectionWaitSetting+").").Set(bounds.First.Seconds())
	registry.NewFloatGauge("dispatch_db_later_connection_wait_bound_seconds",
		"How long a request waits for each connection after its first before Dispatch refuses it ("+laterConnectionWaitSetting+").").Set(bounds.Later.Seconds())
}
