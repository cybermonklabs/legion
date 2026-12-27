package rendering

import (
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/oidc"
)

// DispatchServiceIdentity configures service verification independently from browser sign-in.
type DispatchServiceIdentity struct {
	Issuer, Audience         string
	STSIssuers               []string
	ProjectVisibilityReaders []string
}

func (s DispatchServiceIdentity) Check() error {
	if s.Issuer == "" {
		if s.Audience != "" {
			return core.InputErrorf("oidcIssuer", "oidcIssuer is required with oidcAudience")
		}
		if len(s.STSIssuers) > 0 {
			return core.InputErrorf("oidcStsIssuers", "oidcStsIssuers requires named oidcIssuer entries")
		}
		if len(s.ProjectVisibilityReaders) > 0 {
			return core.InputErrorf("projectVisibilityReaders", "projectVisibilityReaders requires named oidcIssuer entries and oidcAudience")
		}
		return nil
	}
	if err := CheckNatsAudience("oidcAudience", s.Audience); err != nil {
		return err
	}
	issuers, err := oidc.ParseNamedIssuers("oidcIssuer", s.Issuer)
	if err != nil {
		return core.InputErrorf("oidcIssuer", "%v", err)
	}
	known := make(map[string]bool, len(issuers))
	for _, issuer := range issuers {
		if issuer.Name == "" {
			return core.InputErrorf("oidcIssuer", "oidcIssuer must use named <alias>=<https issuer URL> entries")
		}
		if err := CheckStsIssuer("oidcIssuer", issuer.URL); err != nil {
			return err
		}
		known[issuer.Name] = true
	}
	sts := make(map[string]bool, len(s.STSIssuers))
	for _, name := range s.STSIssuers {
		if !known[name] || sts[name] {
			return core.InputErrorf("oidcStsIssuers", "oidcStsIssuers must name distinct configured issuer aliases")
		}
		sts[name] = true
	}
	if len(s.ProjectVisibilityReaders) > 0 && s.Audience != "envoy-dispatch" {
		return core.InputErrorf("oidcAudience", "oidcAudience must be envoy-dispatch when projectVisibilityReaders is configured; migrate existing clients explicitly before changing their audience")
	}
	seen := make(map[string]bool, len(s.ProjectVisibilityReaders))
	for _, entry := range s.ProjectVisibilityReaders {
		subject, issuer, named := strings.Cut(entry, "=")
		if !named || subject == "" || !known[issuer] || seen[entry] ||
			strings.ContainsAny(entry, ",") || strings.ContainsFunc(entry, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return core.InputErrorf("projectVisibilityReaders", "projectVisibilityReaders must contain distinct <subject>=<configured issuer alias> entries")
		}
		if sts[issuer] && !roleARN.MatchString(subject) {
			return core.InputErrorf("projectVisibilityReaders", "a projectVisibilityReaders entry for an STS issuer must name a stable IAM role ARN")
		}
		seen[entry] = true
	}
	return nil
}

func (s DispatchServiceIdentity) environment() []core.Object {
	if s.Issuer == "" {
		return nil
	}
	env := []core.Object{environment("DISPATCH_OIDC_ISSUER", s.Issuer), environment("DISPATCH_OIDC_AUDIENCE", s.Audience)}
	if len(s.STSIssuers) > 0 {
		env = append(env, environment("DISPATCH_OIDC_STS_ISSUERS", strings.Join(s.STSIssuers, ",")))
	}
	if len(s.ProjectVisibilityReaders) > 0 {
		env = append(env, environment("DISPATCH_PROJECT_VISIBILITY_READERS", strings.Join(s.ProjectVisibilityReaders, ",")))
	}
	return env
}
