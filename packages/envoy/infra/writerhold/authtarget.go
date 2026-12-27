package writerhold

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/envoy/infra/authreplicas"
)

const (
	authTargetFlag           = "auth-target"
	authDeploymentFlag       = "auth-deployment"
	authPlacementMembersFlag = "auth-placement-members"
)

type authTarget struct {
	Deployment string `json:"deployment"`
	Namespace  string `json:"namespace"`
	Context    string `json:"context"`
}

func parseAuthTargets(rows []string) ([]authTarget, error) {
	if len(rows) == 0 {
		return nil, errors.New("--auth-target is required for an auth read")
	}
	targets := make([]authTarget, 0, len(rows))
	for i, row := range rows {
		var target authTarget
		decoder := json.NewDecoder(strings.NewReader(row))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&target); err != nil {
			return nil, fmt.Errorf("--auth-target row %d is not an object of deployment, namespace and context strings (not echoed)", i+1)
		}
		if decoder.Decode(new(any)) != io.EOF {
			return nil, fmt.Errorf("--auth-target row %d holds more than one JSON value (not echoed)", i+1)
		}
		for _, field := range []struct{ name, value string }{
			{"deployment", target.Deployment}, {"namespace", target.Namespace}, {"context", target.Context},
		} {
			if strings.TrimSpace(field.value) == "" {
				return nil, fmt.Errorf("--auth-target row %d names no %s", i+1, field.name)
			}
		}
		if slices.Contains(targets, target) {
			return nil, fmt.Errorf("--auth-target row %d repeats an earlier row", i+1)
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func onlyAuthTarget(targets []authTarget, selector string, matches func(authTarget) bool) (int, error) {
	index, matched := 0, 0
	for i, target := range targets {
		if matches(target) {
			index = i
			matched++
		}
	}
	if matched != 1 {
		return 0, fmt.Errorf("%s must match exactly one --auth-target row, and matches %d", selector, matched)
	}
	return index, nil
}

func memberAuthTargets(targets []authTarget, input, value string) ([]int, error) {
	if value == "" {
		return nil, fmt.Errorf("%s is required for this auth read", input)
	}
	members := strings.Split(value, ",")
	indices := make([]int, 0, len(members))
	for i, member := range members {
		if member == "" || member != strings.TrimSpace(member) || slices.Contains(members[:i], member) {
			return nil, fmt.Errorf("%s is not a comma-separated list of distinct Deployment names (not echoed)", input)
		}
		index, err := onlyAuthTarget(targets, input+" member "+member, func(t authTarget) bool { return t.Deployment == member })
		if err != nil {
			return nil, err
		}
		indices = append(indices, index)
	}
	return indices, nil
}

func (h HubFlags) selectAuthTargets(targets []authTarget, input string) ([]int, error) {
	switch input {
	case authFloorInput:
		namespace, name, ok := strings.Cut(h.AuthDeployment, "/")
		if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("--%s, <namespace>/<name>, is required with %s", authDeploymentFlag, authFloorInput)
		}
		index, err := onlyAuthTarget(targets, "--"+authDeploymentFlag, func(t authTarget) bool { return t.Namespace == namespace && t.Deployment == name })
		return []int{index}, err
	case pausedConsumerFloorInput:
		return memberAuthTargets(targets, "--"+authPlacementMembersFlag, h.AuthPlacementMembers)
	case authServicesInput:
		return memberAuthTargets(targets, authServicesInput, h.AuthServices)
	}
	return nil, fmt.Errorf("%s selects no auth inventory", input)
}

type authRoutes struct {
	targets []authTarget
	clients []kubernetes.Interface
	indices map[string][]int
}

func (h HubFlags) resolveAuthRoutes(inputs ...string) (authRoutes, error) {
	targets, err := parseAuthTargets(h.AuthTargets)
	if err != nil {
		return authRoutes{}, err
	}
	routes := authRoutes{targets: targets, indices: map[string][]int{}}
	if routes.clients, err = openAuthClients(targets); err != nil {
		return authRoutes{}, err
	}
	used := make([]bool, len(targets))
	for _, input := range slices.Concat(h.authInputs, inputs) {
		indices, err := h.selectAuthTargets(targets, input)
		if err != nil {
			return authRoutes{}, err
		}
		routes.indices[input] = indices
		for _, index := range indices {
			used[index] = true
		}
	}
	if i := slices.Index(used, false); i >= 0 {
		return authRoutes{}, fmt.Errorf("--auth-target row %d is outside this operation's auth inventories", i+1)
	}
	return routes, nil
}

func (h HubFlags) validateAuthRoutes() error {
	_, err := h.resolveAuthRoutes()
	return err
}

// openAuthClients builds no client through clientcmd's deferred loader, which falls back to the
// in-cluster configuration.
func openAuthClients(targets []authTarget) ([]kubernetes.Interface, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	config, err := rules.Load()
	if err != nil {
		return nil, errors.New("the kubeconfig that holds the --auth-target contexts does not load (not echoed)")
	}
	clients := make([]kubernetes.Interface, len(targets))
	byContext := map[string]kubernetes.Interface{}
	for i, target := range targets {
		client := byContext[target.Context]
		if client == nil {
			named := config.Contexts[target.Context]
			if named == nil || config.Clusters[named.Cluster] == nil || config.Clusters[named.Cluster].Server == "" {
				return nil, fmt.Errorf("--auth-target row %d names a context with no cluster in the kubeconfig (not echoed)", i+1)
			}
			rest, err := clientcmd.NewNonInteractiveClientConfig(*config, target.Context, &clientcmd.ConfigOverrides{}, rules).ClientConfig()
			if err != nil {
				return nil, fmt.Errorf("--auth-target row %d names a context that is not usable (not echoed)", i+1)
			}
			if client, err = kubernetes.NewForConfig(rest); err != nil {
				return nil, fmt.Errorf("--auth-target row %d names a context that opens no client (not echoed)", i+1)
			}
			byContext[target.Context] = client
		}
		clients[i] = client
	}
	return clients, nil
}

func (r authRoutes) deployments(input string) []authreplicas.Deployment {
	deployments := make([]authreplicas.Deployment, 0, len(r.indices[input]))
	for _, i := range r.indices[input] {
		deployments = append(deployments, authreplicas.Deployment{Client: r.clients[i], Namespace: r.targets[i].Namespace, Name: r.targets[i].Deployment})
	}
	return deployments
}
