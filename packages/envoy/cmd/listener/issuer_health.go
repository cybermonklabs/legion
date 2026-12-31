package main

import (
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	issuerCluster = "cluster"
	issuerGoogle  = "google"
	issuerAWS     = "aws"
)

func registerIssuerGauge(met *metrics.Registry, auth listenerAPIAuth) {
	met.NewGaugeSetFunc("envoy_listener_oidc_issuer_discovered",
		"1 once the listener has read the identity token issuer's discovery document, 0 while it has not and answers that issuer's tokens 503, by issuer (cluster, aws, google)",
		func() []metrics.GaugeSample {
			var samples []metrics.GaugeSample
			add := func(issuer string, discovered bool) {
				var value int64
				if discovered {
					value = 1
				}
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"issuer", issuer}}, Value: value})
			}
			if auth.verifier != nil {
				add(issuerCluster, auth.verifier.Discovered())
			}
			if auth.named != nil {
				add(issuerCluster, auth.named.verifier.Discovered())
			}
			if auth.aws != nil {
				add(issuerAWS, auth.aws.verifier.Discovered())
			}
			if auth.google != nil {
				add(issuerGoogle, auth.google.verifier.Discovered())
			}
			return samples
		})
}

func issuerHealthFields(auth listenerAPIAuth, health *listenerwire.Health) {
	if auth.verifier != nil {
		read := auth.verifier.Discovered()
		health.OIDC = &read
	}
	if auth.named != nil || auth.aws != nil {
		read := (health.OIDC == nil || *health.OIDC) &&
			(auth.named == nil || auth.named.verifier.Discovered()) &&
			(auth.aws == nil || auth.aws.verifier.Discovered())
		health.OIDC = &read
	}
	if auth.google != nil {
		read := auth.google.verifier.Discovered()
		health.Google = &read
	}
}
