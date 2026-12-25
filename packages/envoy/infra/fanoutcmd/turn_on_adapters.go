package fanoutcmd

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	monitoring "google.golang.org/api/monitoring/v3"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

// gkeOwners reads an owner's Deployment on the cluster its entry names, reached through GKE's
// clusters.get alone, as agent-infra's cluster.KubeconfigOf does, and never through the cluster
// the read runs in.
type gkeOwners struct {
	gkeEndpoint string
	tokens      oauth2.TokenSource
}

func (g gkeOwners) OwnerLabels(ctx context.Context, owner turnon.Owner) (map[string]string, error) {
	name := "projects/" + owner.Project + "/locations/" + owner.Location + "/clusters/" + owner.Cluster
	outcome, endpoint, ca := getCluster(ctx, g.gkeEndpoint, g.tokens, name)
	switch o := outcome.(type) {
	case noAnswer:
		return nil, fmt.Errorf("GKE's get of %s got no answer: %s", name, o.err)
	case clusterAnswered:
		switch {
		case o.status != http.StatusOK:
			return nil, fmt.Errorf("GKE answered %d to the get of %s", o.status, name)
		case !o.endpoint:
			return nil, fmt.Errorf("GKE's answer for %s gives no endpoint, as a cluster with only a DNS-based endpoint answers, and the read reaches an owner's cluster by that endpoint alone", name)
		case !o.ca:
			return nil, fmt.Errorf("GKE's answer for %s gives no CA certificate that parses, and the read trusts that CA alone", name)
		}
	}
	status, body, err := newKubeAPI(endpoint, ca, g.tokens).getDeployment(ctx, owner.Namespace, owner.Deployment)
	if err != nil {
		return nil, fmt.Errorf("the get of the Deployment %s/%s on %s got no answer: %w", owner.Namespace, owner.Deployment, name, err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("the Kubernetes API of %s answered %d to the get of the Deployment %s/%s", name, status, owner.Namespace, owner.Deployment)
	}
	var deployment struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(body, &deployment); err != nil {
		return nil, fmt.Errorf("the Deployment %s/%s on %s does not decode: %w", owner.Namespace, owner.Deployment, name, err)
	}
	return deployment.Metadata.Labels, nil
}

// fanoutDeployment reads fan-out's Deployment, name, in Envoy's namespace through the read's own
// cluster.
type fanoutDeployment struct {
	kube      kubeAPI
	namespace string
	name      string
}

func (f fanoutDeployment) FanoutEnv(ctx context.Context) ([]map[string]string, error) {
	status, body, err := f.kube.getDeployment(ctx, f.namespace, f.name)
	if err != nil {
		return nil, fmt.Errorf("the get of the Deployment %s/%s got no answer: %w", f.namespace, f.name, err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("the Kubernetes API answered %d to the get of the Deployment %s/%s", status, f.namespace, f.name)
	}
	var deployment struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Env []struct {
							Name      string          `json:"name"`
							Value     string          `json:"value"`
							ValueFrom json.RawMessage `json:"valueFrom"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &deployment); err != nil {
		return nil, fmt.Errorf("the Deployment %s/%s does not decode: %w", f.namespace, f.name, err)
	}
	var env []map[string]string
	for _, container := range deployment.Spec.Template.Spec.Containers {
		vars := map[string]string{}
		for _, v := range container.Env {
			if v.ValueFrom == nil {
				vars[v.Name] = v.Value
			}
		}
		env = append(env, vars)
	}
	return env, nil
}

// serviceAccountDir is where the read's pod has its service account's token, CA and namespace.
const serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// readInCluster is the read's own cluster as its pod's service account reaches it.
func readInCluster() (inClusterConfig, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return inClusterConfig{}, errors.New("KUBERNETES_SERVICE_HOST or KUBERNETES_SERVICE_PORT is unset: the read runs in no cluster")
	}
	pem, err := os.ReadFile(filepath.Join(serviceAccountDir, "ca.crt"))
	if err != nil {
		return inClusterConfig{}, err
	}
	ca := x509.NewCertPool()
	if !ca.AppendCertsFromPEM(pem) {
		return inClusterConfig{}, errors.New("the service account's ca.crt holds no certificate")
	}
	namespace, err := os.ReadFile(filepath.Join(serviceAccountDir, "namespace"))
	if err != nil {
		return inClusterConfig{}, err
	}
	return inClusterConfig{
		endpoint:  net.JoinHostPort(host, port),
		ca:        ca,
		tokens:    serviceAccountToken(filepath.Join(serviceAccountDir, "token")),
		namespace: strings.TrimSpace(string(namespace)),
	}, nil
}

// serviceAccountToken gives the projected token the kubelet keeps fresh in path, read at each
// request.
type serviceAccountToken string

func (path serviceAccountToken) Token() (*oauth2.Token, error) {
	token, err := os.ReadFile(string(path))
	if err != nil {
		return nil, err
	}
	return &oauth2.Token{AccessToken: strings.TrimSpace(string(token)), TokenType: "Bearer"}, nil
}

// promSeries answers selectors from Managed Prometheus' query API for project, each scoped to each
// of the stack's project_id, cluster and namespace that is set, and queries as written.
type promSeries struct {
	client   *http.Client
	endpoint string
	project  string
	stack    turnon.Stack
}

const googleAPIs = "https://monitoring.googleapis.com/"

func newSeriesReader(endpoint, project string, stack turnon.Stack, tokens oauth2.TokenSource) turnon.SeriesReader {
	if endpoint == "" {
		endpoint = googleAPIs
	}
	return promSeries{
		client:   &http.Client{Transport: &oauth2.Transport{Source: tokens, Base: http.DefaultTransport}},
		endpoint: endpoint,
		project:  project,
		stack:    stack,
	}
}

func (p promSeries) Select(ctx context.Context, s turnon.Selector) ([]turnon.Sample, error) {
	labels := maps.Clone(s.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	for label, value := range map[string]string{"project_id": p.stack.ProjectID, "cluster": p.stack.Cluster, "namespace": p.stack.Namespace} {
		if value != "" {
			labels[label] = value
		}
	}
	return p.Query(ctx, turnon.Selector{Name: s.Name, Labels: labels}.String())
}

func (p promSeries) Query(ctx context.Context, query string) ([]turnon.Sample, error) {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	address := p.endpoint + "v1/projects/" + url.PathEscape(p.project) + "/location/global/prometheus/api/v1/query?query=" + url.QueryEscape(query)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", query, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", query, err)
	}
	var answer struct {
		Status    string `json:"status"`
		ErrorType string `json:"errorType"`
		Error     string `json:"error"`
		Data      struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	decodeErr := json.Unmarshal(body, &answer)
	switch {
	case response.StatusCode != http.StatusOK && answer.Status == "error":
		return nil, fmt.Errorf("query %s: answered %d, %s: %s", query, response.StatusCode, answer.ErrorType, answer.Error)
	case response.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("query %s: answered %d: %s", query, response.StatusCode, strings.TrimSpace(string(body)))
	case decodeErr != nil:
		return nil, fmt.Errorf("query %s: the answer does not decode: %w", query, decodeErr)
	case answer.Status != "success":
		return nil, fmt.Errorf("query %s: answered status %q, %s: %s", query, answer.Status, answer.ErrorType, answer.Error)
	case answer.Data.ResultType != "vector":
		return nil, fmt.Errorf("query %s: answered a %s, want a vector", query, answer.Data.ResultType)
	}
	samples := make([]turnon.Sample, 0, len(answer.Data.Result))
	for _, r := range answer.Data.Result {
		var text string
		if len(r.Value) != 2 || json.Unmarshal(r.Value[1], &text) != nil {
			return nil, fmt.Errorf("query %s: a sample's value %s is no [time, value] pair", query, r.Value)
		}
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("query %s: a sample's value %q is no number", query, text)
		}
		samples = append(samples, turnon.Sample{Labels: r.Metric, Value: value})
	}
	return samples, nil
}

// monitoringPolicies reads alert policies and their notification channels from Cloud Monitoring.
type monitoringPolicies struct {
	service *monitoring.Service
	project string
}

func newPolicyReader(ctx context.Context, endpoint string, tokens oauth2.TokenSource, project string) (turnon.PolicyReader, error) {
	options := []option.ClientOption{option.WithTokenSource(tokens)}
	if endpoint != "" {
		options = append(options, option.WithEndpoint(endpoint))
	}
	service, err := monitoring.NewService(ctx, options...)
	if err != nil {
		return nil, err
	}
	return monitoringPolicies{service: service, project: project}, nil
}

func (m monitoringPolicies) Policies(ctx context.Context, displayName string) ([]turnon.Policy, error) {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	var found []*monitoring.AlertPolicy
	err := m.service.Projects.AlertPolicies.List("projects/"+m.project).Filter("display_name = "+strconv.Quote(displayName)).Pages(ctx, func(page *monitoring.ListAlertPoliciesResponse) error {
		found = append(found, page.AlertPolicies...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the alert policies of the display name %q: %w", displayName, err)
	}
	policies := make([]turnon.Policy, 0, len(found))
	for _, p := range found {
		policy := turnon.Policy{Name: p.Name, DisplayName: p.DisplayName, Enabled: p.Enabled, Severity: p.Severity}
		if p.Validity != nil && p.Validity.Code != 0 {
			policy.Validity = p.Validity.Message
			if policy.Validity == "" {
				policy.Validity = "status code " + strconv.FormatInt(p.Validity.Code, 10)
			}
		}
		for _, c := range p.Conditions {
			condition, err := policyCondition(c)
			if err != nil {
				return nil, fmt.Errorf("the policy %s: %w", p.Name, err)
			}
			policy.Conditions = append(policy.Conditions, condition)
		}
		for _, name := range p.NotificationChannels {
			channel, err := m.channel(ctx, name)
			if err != nil {
				return nil, fmt.Errorf("the policy %s: %w", p.Name, err)
			}
			policy.Channels = append(policy.Channels, channel)
		}
		policies = append(policies, policy)
	}
	return policies, nil
}

// policyCondition is c as the read judges it: for a PromQL condition its query, duration and
// evaluation interval, each time as Cloud Monitoring answers it, "300s" or "0s", and absent for 0;
// for a condition of another kind none of them.
func policyCondition(c *monitoring.Condition) (turnon.Condition, error) {
	promQL := c.ConditionPrometheusQueryLanguage
	if promQL == nil {
		return turnon.Condition{}, nil
	}
	condition := turnon.Condition{Query: promQL.Query}
	for _, field := range []struct {
		name, value string
		into        *time.Duration
	}{
		{"duration", promQL.Duration, &condition.Duration},
		{"evaluationInterval", promQL.EvaluationInterval, &condition.EvaluationInterval},
	} {
		if field.value == "" {
			continue
		}
		d, err := time.ParseDuration(field.value)
		if err != nil {
			return turnon.Condition{}, fmt.Errorf("the condition %s's %s %q is no duration", c.Name, field.name, field.value)
		}
		*field.into = d
	}
	return condition, nil
}

func (m monitoringPolicies) channel(ctx context.Context, name string) (turnon.Channel, error) {
	var found []*monitoring.NotificationChannel
	err := m.service.Projects.NotificationChannels.List("projects/"+m.project).Filter("name = "+strconv.Quote(name)).Pages(ctx, func(page *monitoring.ListNotificationChannelsResponse) error {
		found = append(found, page.NotificationChannels...)
		return nil
	})
	if err != nil {
		return turnon.Channel{}, fmt.Errorf("list the notification channel %s: %w", name, err)
	}
	if len(found) != 1 {
		return turnon.Channel{}, fmt.Errorf("the project answers %d notification channels named %s, want one", len(found), name)
	}
	c := found[0]
	return turnon.Channel{Name: c.Name, Type: c.Type, Enabled: c.Enabled, Verification: c.VerificationStatus}, nil
}
