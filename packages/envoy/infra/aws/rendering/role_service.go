package rendering

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	RoleServiceContainerName = "role-service"
	RoleServicePort          = 9040
)

// RoleService is aws:RoleService's service task, every value resolved: envoy-role-service beside its token writer for
// Audience. Each of Dispatches is an identity that Dispatch sends as, to every project. Its health check reads /readyz, so ECS keeps the task it replaces until the new one serves sends.
type RoleService struct {
	Image, Audience  string
	NatsURLs         []string
	Dispatches       []string
	LogGroup, Region string
}

// DispatchesOf is the machine id of each dispatch entry of names, the auth service's NatsServiceNames: the identities
// that Dispatch sends to a role as.
func DispatchesOf(names []string) []string {
	var dispatches []string
	for _, name := range names {
		if machine, ok := strings.CutPrefix(name, natsgrant.KindDispatch+"/"); ok {
			dispatches = append(dispatches, machine)
		}
	}
	return dispatches
}

func trustedScopes(dispatches []string) (string, error) {
	type row struct {
		Kind     string          `json:"kind"`
		Identity string          `json:"identity"`
		Scope    json.RawMessage `json:"scope"`
	}
	var everyProject struct {
		Scope json.RawMessage `json:"scope"`
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &native.CanonicalScope{Scope: native.RoleScopeAll}})
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(authority, &everyProject); err != nil {
		return "", err
	}
	rows := make([]row, len(dispatches))
	for i, machine := range dispatches {
		rows[i] = row{native.RoleCallerDispatch, machine, everyProject.Scope}
	}
	table, err := json.Marshal(rows)
	return string(table), err
}

func RoleServiceContainerDefinitions(s RoleService) (string, error) {
	trusted, err := trustedScopes(s.Dispatches)
	if err != nil {
		return "", err
	}
	reader := tokenReader{}
	service := core.Object{
		{Key: "name", Value: RoleServiceContainerName},
		{Key: "image", Value: s.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/usr/local/bin/envoy-role-service"}},
		{Key: "portMappings", Value: []core.Object{portMapping(RoleServicePort)}},
		{Key: "environment", Value: []core.Object{
			environment("NATS_URLS", strings.Join(s.NatsURLs, ",")),
			environment("ENVOY_ALLOW_REMOTE_NATS", "1"),
			reader.environment(),
			environment("ENVOY_ROLE_LISTEN_ADDR", ":"+strconv.Itoa(RoleServicePort)),
			environment("ENVOY_ROLE_TRUSTED_SCOPES", trusted),
		}},
		{Key: "mountPoints", Value: []core.Object{reader.mount()}},
		reader.dependsOn(),
		{Key: "healthCheck", Value: healthCheck(fmt.Sprintf("curl -sf http://127.0.0.1:%d/readyz || exit 1", RoleServicePort), 30)},
		{Key: "logConfiguration", Value: logConfiguration(s.LogGroup, s.Region, RoleServiceContainerName)},
	}
	writer := TokenWriter{Image: s.Image, Audience: s.Audience, LogGroup: s.LogGroup, Region: s.Region}.container()
	return core.PyJSON([]core.Object{service, writer}, core.PyJSONOptions{EnsureASCII: true}), nil
}
