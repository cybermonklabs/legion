package main

import (
	"errors"
	"net"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProjectVisibilityVerifierUsesConfiguredIssuerSocket(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	first := issuer.PublishKey(t, "first")
	socket := testtmp.Socket(t, "issuer.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: issuer, ReadHeaderTimeout: readHeaderTimeout}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		<-serveDone
	})
	settings := visibilitySettings(issuer.URL())
	settings[oidcIssuerSocketsSetting] = "machine=" + socket
	boot := resolveWith(t, settings)
	verify := func(verifier *oidc.VerifierSet, key *oidctest.Key) error {
		_, _, err := verifier.VerifyClaims(t.Context(), issuer.Mint(t, key,
			issuer.Claims("system:serviceaccount:envoy:role-service", "envoy-dispatch")))
		return err
	}
	verifier := serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))
	if err := verify(verifier, first); err != nil {
		t.Fatalf("verify through configured socket: %v", err)
	}
	rotated := issuer.PublishKey(t, "rotated")
	if err := verify(verifier, rotated); err != nil {
		t.Fatalf("refresh keys through configured socket: %v", err)
	}
	refreshVerifier := serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))
	if err := verify(refreshVerifier, rotated); err != nil {
		t.Fatalf("warm the stopped-socket control without consuming its missing-key refresh: %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	third := issuer.PublishKey(t, "third")
	if err := verify(refreshVerifier, third); !errors.Is(err, oidc.ErrIssuerUnavailable) {
		t.Errorf("required key refresh with stopped socket = %v, want issuer unavailable", err)
	}
	undiscovered := serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t)))
	if err := verify(undiscovered, first); !errors.Is(err, oidc.ErrIssuerUnavailable) {
		t.Errorf("required discovery with stopped socket = %v, want issuer unavailable", err)
	}
	boot.OIDCIssuerSockets = nil
	if err := verify(serviceTokenVerifier(boot, oidc.WithWaitArm(testwait.BoundArm(t))), third); err != nil {
		t.Fatalf("TCP control must remain reachable while socket is stopped: %v", err)
	}
}
