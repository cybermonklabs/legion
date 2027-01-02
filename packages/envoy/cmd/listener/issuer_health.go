package main

import (
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	issuerCluster = "cluster"
	issuerGoogle  = "google"
)

func registerIssuerGauge(met *metrics.Registry, auth listenerAPIAuth) {
	met.NewGaugeSetFunc("envoy_listener_oidc_issuer_discovered",
		"1 once the listener has read the identity token issuer's discovery document, 0 while it has not and answers that issuer's tokens 503, by issuer (cluster, google)",
		func() []metrics.GaugeSample {
			var samples []metrics.GaugeSample
			add := func(issuer string, verifier *oidc.LazyVerifier) {
				var value int64
				if verifier.Discovered() {
					value = 1
				}
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"issuer", issuer}}, Value: value})
			}
			if auth.verifier != nil {
				add(issuerCluster, auth.verifier)
			}
			if auth.google != nil {
				add(issuerGoogle, auth.google.verifier)
			}
			return samples
		})
}

func issuerHealthFields(auth listenerAPIAuth, health *listenerwire.Health) {
	if auth.verifier != nil {
		read := auth.verifier.Discovered()
		health.OIDC = &read
	}
	if auth.google != nil {
		read := auth.google.verifier.Discovered()
		health.Google = &read
	}
	if auth.ends != nil {
		answered := auth.ends.AnsweredOnce()
		health.ServiceEnds = &answered
	}
}
