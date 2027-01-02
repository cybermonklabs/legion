package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	dispatchAWSIssuer        = "DISPATCH_OIDC_AWS_ISSUER"
	dispatchAWSAudience      = "DISPATCH_OIDC_AWS_AUDIENCE"
	dispatchAWSServiceIssuer = "aws:role"
)

type awsServiceTokenConfig struct {
	issuer, audience string
	roles            []string
}

func collectAWSServiceIssuer(env settingValues, boot *bootConfig, problems *settingProblems) {
	issuer, audience, err := oidc.ConfigFromEnv(env.get, dispatchAWSIssuer, dispatchAWSAudience)
	if err != nil {
		problems.invalid(dispatchAWSIssuer, err)
		return
	}
	if issuer == "" {
		return
	}
	if slices.ContainsFunc(boot.OIDCIssuers, func(other oidc.NamedIssuer) bool { return other.URL == issuer }) {
		problems.invalid(dispatchAWSIssuer, fmt.Errorf("an issuer is named by both DISPATCH_OIDC_ISSUER and %s", dispatchAWSIssuer))
		return
	}
	if _, err := awsoidc.NewVerifier(issuer, audience); err != nil {
		problems.invalid(dispatchAWSIssuer, err)
		return
	}
	boot.AWSServiceTokens.issuer, boot.AWSServiceTokens.audience = issuer, audience
}

func collectAWSServiceRoles(boot *bootConfig, problems *settingProblems) {
	var roles []string
	add := func(subject core.ServiceSubject) {
		if subject.Issuer == dispatchAWSServiceIssuer && !slices.Contains(roles, subject.Subject) {
			roles = append(roles, subject.Subject)
		}
	}
	for _, list := range [][]core.ServiceSubject{boot.AccessAccounts, boot.ProjectRepositoryReaders, boot.SessionMoveConsumers} {
		for _, subject := range list {
			add(subject)
		}
	}
	for subject := range boot.PrivacyStores {
		add(subject)
	}
	if boot.AWSServiceTokens.issuer != "" && len(roles) == 0 && !problems.stop() {
		problems.invalid(dispatchAWSIssuer, fmt.Errorf("%s requires at least one IAM role in a Dispatch service account route list", dispatchAWSIssuer))
	}
	boot.AWSServiceTokens.roles = roles
}

type dispatchServiceTokenVerifier struct {
	projected *oidc.VerifierSet
	aws       *awsoidc.Verifier
	config    awsServiceTokenConfig
}

func (v *dispatchServiceTokenVerifier) VerifyClaims(ctx context.Context, raw string, into ...any) (string, oidc.Claims, error) {
	if v.aws != nil {
		issuer, err := oidc.UnverifiedIssuer(raw)
		if err != nil {
			return "", oidc.Claims{}, fmt.Errorf("%w: %w", oidc.ErrMalformed, err)
		}
		if issuer == v.config.issuer {
			role, err := v.aws.VerifyRole(ctx, raw, v.config.roles, into...)
			if err != nil {
				return "", oidc.Claims{}, err
			}
			return dispatchAWSServiceIssuer, oidc.Claims{Subject: role.ARN, Issuer: role.Issuer, Expiry: role.Expiry}, nil
		}
	}
	if v.projected == nil {
		return "", oidc.Claims{}, oidc.ErrIssuer
	}
	issuer, claims, err := v.projected.VerifyClaims(ctx, raw, into...)
	if err == nil && awsoidc.ValidRoleARN(claims.Subject) {
		return "", oidc.Claims{}, oidc.ErrIssuer
	}
	return issuer, claims, err
}

func (v *dispatchServiceTokenVerifier) Discovered() bool {
	return (v.projected == nil || v.projected.Discovered()) && (v.aws == nil || v.aws.Discovered())
}

func (v *dispatchServiceTokenVerifier) Discover(ctx context.Context) error {
	var group sync.WaitGroup
	var projected, aws error
	if v.projected != nil {
		group.Go(func() { projected = v.projected.Discover(ctx) })
	}
	if v.aws != nil {
		group.Go(func() { aws = v.aws.Discover(ctx) })
	}
	group.Wait()
	return errors.Join(projected, aws)
}

func (v *dispatchServiceTokenVerifier) Run(ctx context.Context) {
	var group sync.WaitGroup
	if v.projected != nil {
		group.Go(func() { v.projected.Run(ctx) })
	}
	if v.aws != nil {
		group.Go(func() { v.aws.Run(ctx) })
	}
	group.Wait()
}
