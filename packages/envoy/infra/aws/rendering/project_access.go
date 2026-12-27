package rendering

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	DispatchTokenWriterName  = "dispatch-token-writer"
	DispatchTokenVolume      = "dispatch-token"
	dispatchTokenDir         = "/run/envoy-dispatch-token"
	DispatchTokenFile        = dispatchTokenDir + "/token"
	ProjectAccessTailnetName = "project-access-tailnet"
	ProjectAccessProxyURL    = "socks5h://127.0.0.1:1055"
)

// ProjectAccess preserves whether each authority input was supplied.
type ProjectAccess struct {
	Mode, URL, Audience, SecurityGroupID *string
	Tailnet                              *Tailnet
}

// ProjectAccessPublic validates the selector and the presence of its dependent inputs.
func ProjectAccessPublic(mode *string, url, audience, securityGroup, tailnet bool) (bool, error) {
	selected := "public"
	if mode != nil {
		selected = *mode
	}
	switch selected {
	case "named-only":
		for _, input := range []struct {
			name     string
			supplied bool
		}{
			{"projectAccessUrl", url}, {"projectAccessAudience", audience},
			{"projectAccessSecurityGroupId", securityGroup}, {"projectAccessTailnet", tailnet},
		} {
			if input.supplied {
				return false, core.InputErrorf(input.name, "%s is not permitted in named-only mode", input.name)
			}
		}
		return false, nil
	case "public":
	default:
		return false, core.InputErrorf("projectAccessMode", "projectAccessMode must be public or named-only; omit it for public")
	}
	if !url {
		return false, core.InputErrorf("projectAccessUrl", "projectAccessUrl is required in public mode")
	}
	if !audience {
		return false, core.InputErrorf("projectAccessAudience", "projectAccessAudience is required in public mode")
	}
	if securityGroup && tailnet {
		return false, core.InputErrorf("projectAccessTailnet", "projectAccessTailnet and projectAccessSecurityGroupId are mutually exclusive")
	}
	if !securityGroup && !tailnet {
		return false, core.InputErrorf("projectAccessSecurityGroupId", "public mode requires projectAccessSecurityGroupId or complete projectAccessTailnet inputs")
	}
	return true, nil
}

// CheckProjectAccessAudience requires the narrow receiver's single audience.
func CheckProjectAccessAudience(audience string) error {
	if err := CheckNatsAudience("projectAccessAudience", audience); err != nil {
		return err
	}
	if audience != "envoy-dispatch" {
		return core.InputErrorf("projectAccessAudience", "projectAccessAudience must be envoy-dispatch, the public-visibility receiver's audience")
	}
	return nil
}

var (
	projectAccessImage    = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	projectAccessHostname = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	projectAccessTag      = regexp.MustCompile(`^tag:[a-zA-Z][a-zA-Z0-9-]*$`)
)

// CheckProjectAccessTailnet validates the client-only enrollment inputs known before resource resolution.
func CheckProjectAccessTailnet(image, hostname string, tags []string, secretSupplied bool) error {
	if !projectAccessImage.MatchString(image) {
		return core.InputErrorf("projectAccessTailnet.image", "projectAccessTailnet.image must be pinned by sha256 digest")
	}
	if !secretSupplied {
		return core.InputErrorf("projectAccessTailnet.clientSecretArn", "projectAccessTailnet.clientSecretArn is required for this client's own auth_keys OAuth credential")
	}
	if !projectAccessHostname.MatchString(hostname) {
		return core.InputErrorf("projectAccessTailnet.hostname", "projectAccessTailnet.hostname must be a single DNS label")
	}
	if len(tags) == 0 {
		return core.InputErrorf("projectAccessTailnet.tags", "projectAccessTailnet.tags must name this client's authorized tags")
	}
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if !projectAccessTag.MatchString(tag) || seen[tag] {
			return core.InputErrorf("projectAccessTailnet.tags", "projectAccessTailnet.tags must contain distinct tag:<name> entries")
		}
		seen[tag] = true
	}
	return nil
}

// CheckProjectAccessURL requires the HTTPS origin whose certificate the role service verifies.
func CheckProjectAccessURL(raw string) error {
	address, err := url.Parse(raw)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil ||
		address.RawQuery != "" || address.ForceQuery || address.Fragment != "" || strings.Contains(raw, "#") || strings.HasSuffix(address.Host, ":") ||
		strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) ||
		(address.Port() != "" && address.Port() != "443") {
		return core.InputErrorf("projectAccessUrl", "projectAccessUrl must be an HTTPS URL on port 443 without credentials, whitespace, a query or a fragment")
	}
	return nil
}

func (p ProjectAccess) Check() error {
	public, err := ProjectAccessPublic(p.Mode, p.URL != nil, p.Audience != nil, p.SecurityGroupID != nil, p.Tailnet != nil)
	if err != nil || !public {
		return err
	}
	if err := CheckProjectAccessURL(*p.URL); err != nil {
		return err
	}
	if err := CheckProjectAccessAudience(*p.Audience); err != nil {
		return err
	}
	if p.SecurityGroupID != nil && strings.TrimSpace(*p.SecurityGroupID) == "" {
		return core.InputErrorf("projectAccessSecurityGroupId", "projectAccessSecurityGroupId must name the HTTPS front door's security group")
	}
	if t := p.Tailnet; t != nil {
		if err := CheckProjectAccessTailnet(t.Image, t.Hostname, t.Tags, strings.TrimSpace(t.SecretArn) != ""); err != nil {
			return err
		}
		if strings.ContainsAny(t.SecretArn, "\r\n") {
			return core.InputErrorf("projectAccessTailnet.clientSecretArn", "projectAccessTailnet.clientSecretArn must contain no line break")
		}
	}
	return nil
}

func projectAccessTailnet(t Tailnet, group, region string) core.Object {
	return core.Object{
		{Key: "name", Value: ProjectAccessTailnetName},
		{Key: "image", Value: t.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
		{Key: "command", Value: []string{`mkdir -p /var/lib/tailscale; export TS_AUTHKEY="${TS_OAUTH_SECRET}?ephemeral=true&preauthorized=true"; unset TS_OAUTH_SECRET; exec /usr/local/bin/containerboot`}},
		{Key: "environment", Value: []core.Object{
			environment("TS_HOSTNAME", t.Hostname), environment("TS_USERSPACE", "true"),
			environment("TS_SOCKS5_SERVER", "127.0.0.1:1055"), environment("TS_ACCEPT_DNS", "false"),
			environment("TS_AUTH_ONCE", "true"), environment("TS_STATE_DIR", tailnetStateDir),
			environment("TS_EXTRA_ARGS", "--advertise-tags="+strings.Join(t.Tags, ",")),
		}},
		{Key: "secrets", Value: []core.Object{secret("TS_OAUTH_SECRET", t.SecretArn)}},
		{Key: "logConfiguration", Value: logConfiguration(group, region, ProjectAccessTailnetName)},
	}
}
