package rendering

import (
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	RoleServiceContainerName = "role-service"
	RoleServicePort          = 9040
	AuthorityServiceUser     = "role_generation_service"
)

// AuthorityServiceAddress names the runtime's IAM database user and verifies the RDS server's certificate.
func AuthorityServiceAddress(endpoint string) string {
	return "postgres://" + AuthorityServiceUser + "@" + endpoint + ":5432/" + AuthorityDatabase +
		"?sslmode=verify-full&sslrootcert=" + rdsCABundle
}

// RoleService contains the resolved inputs of the runtime task and its own token writer.
type RoleService struct {
	Image, Audience  string
	NatsURLs         []string
	AuthorityAddress string
	LogGroup, Region string
	ProjectAccess    ProjectAccess
}

func (s RoleService) Check() error {
	if err := CheckNatsAudience("natsAudience", s.Audience); err != nil {
		return err
	}
	if s.ProjectAccess.URL != nil && s.ProjectAccess.Audience != nil && s.Audience == *s.ProjectAccess.Audience {
		return core.InputErrorf("projectAccessAudience", "projectAccessAudience and natsAudience must differ: each writer requests a token for its own receiver")
	}
	if len(s.NatsURLs) == 0 {
		return core.InputErrorf("natsUrls", "natsUrls must name the hub")
	}
	for _, server := range s.NatsURLs {
		if strings.TrimSpace(server) == "" || strings.ContainsAny(server, "\r\n") {
			return core.InputErrorf("natsUrls", "natsUrls must contain nonempty server addresses without line breaks")
		}
	}
	address, err := url.Parse(s.AuthorityAddress)
	if err != nil || strings.ContainsAny(s.AuthorityAddress, "\r\n") || address == nil || address.Host == "" || address.Path == "" || address.Path == "/" || address.Fragment != "" {
		return core.InputErrorf("authorityAddress", "authorityAddress must name a generation authority without line breaks or a fragment")
	}
	switch address.Scheme {
	case "postgres", "postgresql":
		if _, password := address.User.Password(); password {
			return core.InputErrorf("authorityAddress", "authorityAddress must not contain a password; the runtime signs in as its IAM database user")
		}
	case "gs":
		if address.User != nil || address.RawQuery != "" {
			return core.InputErrorf("authorityAddress", "a Cloud Storage authority must name only its bucket and object")
		}
	default:
		return core.InputErrorf("authorityAddress", "authorityAddress must use postgres://, postgresql:// or gs://")
	}
	return s.ProjectAccess.Check()
}

// RoleServiceContainerDefinitions renders the runtime and its independently renewable service credentials.
func RoleServiceContainerDefinitions(s RoleService) (string, error) {
	if err := s.Check(); err != nil {
		return "", err
	}
	reader := tokenReader{}
	env := []core.Object{
		environment("AWS_REGION", s.Region),
		environment("ENVOY_ALLOW_REMOTE_NATS", "1"),
		environment("NATS_URLS", strings.Join(s.NatsURLs, ",")),
		reader.environment(),
		environment("ENVOY_ROLE_GENERATION_OBJECT", s.AuthorityAddress),
		environment("ENVOY_ROLE_LISTEN_ADDR", ":9040"),
		environment("ENVOY_ROLE_FIRST_USE_MOVES", "false"),
	}
	mounts := []core.Object{reader.mount()}
	dependencies := []core.Object{{{Key: "containerName", Value: NatsTokenWriterName}, {Key: "condition", Value: "HEALTHY"}}}
	writer := TokenWriter{Image: s.Image, Audience: s.Audience, LogGroup: s.LogGroup, Region: s.Region, Essential: true}
	containers := []core.Object{nil, writer.container()}
	if p := s.ProjectAccess; p.Mode != nil && *p.Mode == "named-only" {
		env = append(env, environment("ENVOY_ROLE_PROJECT_ACCESS_MODE", "named-only"))
	} else {
		env = append(env, environment("ENVOY_ROLE_PROJECT_ACCESS_URL", *p.URL),
			environment("ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", DispatchTokenFile))
		mounts = append(mounts, mountAt(DispatchTokenVolume, dispatchTokenDir, true))
		dependencies = append(dependencies, core.Object{{Key: "containerName", Value: DispatchTokenWriterName}, {Key: "condition", Value: "HEALTHY"}})
		writer.Audience = *p.Audience
		containers = append(containers, writer.containerAt(DispatchTokenWriterName, DispatchTokenVolume, dispatchTokenDir))
		if p.Tailnet != nil {
			env = append(env, environment("ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL", ProjectAccessProxyURL))
			containers = append(containers, projectAccessTailnet(*p.Tailnet, s.LogGroup, s.Region))
		}
	}
	service := core.Object{
		{Key: "name", Value: RoleServiceContainerName},
		{Key: "image", Value: s.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-role-service"}},
		{Key: "portMappings", Value: []core.Object{portMapping(RoleServicePort)}},
		{Key: "environment", Value: env},
		{Key: "mountPoints", Value: mounts},
		{Key: "dependsOn", Value: dependencies},
		{Key: "healthCheck", Value: healthCheck("curl -sf http://127.0.0.1:9040/healthz || exit 1", 30)},
		{Key: "logConfiguration", Value: logConfiguration(s.LogGroup, s.Region, RoleServiceContainerName)},
	}
	containers[0] = service
	return core.PyJSON(containers, core.PyJSONOptions{EnsureASCII: true}), nil
}
