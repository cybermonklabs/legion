package fanoutcmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/fanout/turnon"
)

func standInTokens() oauth2.TokenSource {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: standInToken})
}

func stackSources(t *testing.T, s *turnOnStack) turnon.Sources {
	t.Helper()
	src, closeSources, err := buildSources(t.Context(), s.apis(), turnOnSettings{natsURLs: []string{"nats://nats.envoy.svc:4222"}, creds: "turn-on.creds", object: testObject, release: testRelease})
	if err != nil {
		t.Fatalf("buildSources: %v", err)
	}
	t.Cleanup(closeSources)
	return src
}

// The owner's Deployment is read on the cluster its entry names, reached through GKE, never through
// the cluster the read runs in: a Deployment of the owner's name and label planted there leaves the
// named cluster's unlabelled one to fail the owner check.
func TestTheOwnerReadGoesThroughTheNamedCluster(t *testing.T) {
	t.Parallel()
	s := newTurnOnStack(t)
	s.owner.put(t, stackOwner.Namespace, stackOwner.Deployment, map[string]string{"app.kubernetes.io/name": "example-owner"})
	s.inCluster.put(t, stackOwner.Namespace, stackOwner.Deployment, ownerServesLabels())
	labels, err := stackSources(t, s).Owners.OwnerLabels(t.Context(), stackOwner)
	if err != nil {
		t.Fatalf("OwnerLabels: %v", err)
	}
	if _, ok := labels[standInLabel]; ok {
		t.Errorf("the owner read answered the labels %v, which hold the planted Deployment's label", labels)
	}
	owner := deploymentPath(stackOwner.Namespace, stackOwner.Deployment)
	if !s.owner.got(owner) || s.inCluster.got(owner) {
		t.Errorf("the named cluster got the owner's read %t and the read's own cluster %t; want the named cluster alone", s.owner.got(owner), s.inCluster.got(owner))
	}
	s.gkeMu.Lock()
	gets := slices.Clone(s.gkeGets)
	s.gkeMu.Unlock()
	if !slices.Equal(gets, []string{"/v1/" + ownerCluster}) {
		t.Errorf("GKE was asked %v, want the named cluster's get alone", gets)
	}
	report := turnon.Judge(turnon.Reading{
		Inputs: turnon.Inputs{Owners: turnon.Owners{{Owner: stackOwner, On: true}}, OwnerServesLabel: standInLabel},
		Owners: []turnon.OwnerReading{{Owner: stackOwner, Labels: labels}},
	})
	if c, ok := reportCheck(report, "owner.controller"); !ok || c.Result != turnon.Fail {
		t.Errorf("owner.controller is %+v (found %t), want failed", c, ok)
	}
}

// A cluster whose GKE answer gives no endpoint, as one with only a DNS-based endpoint does, or no
// CA certificate is refused before any Kubernetes request.
func TestAClusterWithoutEndpointOrCAIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		lacks, names string
	}{{"endpoint", "endpoint"}, {"ca", "CA"}} {
		t.Run("no "+row.lacks, func(t *testing.T) {
			s := newTurnOnStack(t)
			s.clusters[ownerCluster] = gkeCluster{kube: s.owner, lacks: row.lacks}
			labels, err := stackSources(t, s).Owners.OwnerLabels(t.Context(), stackOwner)
			if err == nil || !strings.Contains(err.Error(), row.names) {
				t.Errorf("OwnerLabels = %v, %v; want a refusal naming the %s", labels, err, row.names)
			}
			if got := s.owner.getCount(); got != 0 {
				t.Errorf("the owner's cluster took %d requests, want none", got)
			}
		})
	}
}

// The policy reader lists a display name's alert policies, each with its severity, its PromQL
// conditions' query, duration and evaluation interval, and its notification channels, from Cloud
// Monitoring, as mm-fixtures' captured answers give them.
func TestThePolicyReaderReadsPoliciesAndChannels(t *testing.T) {
	t.Parallel()
	const displayName = "EXAMPLE-0000 example-component: an example series is above 0"
	const channelName = "projects/example-project/notificationChannels/00000000000000000003"
	policies, channels := readCaptured(t, "alert-policies.json"), readCaptured(t, "notification-channels.json")
	start := func(t *testing.T, policies, channels []byte, status int) (turnon.PolicyReader, *[]string) {
		t.Helper()
		var mu sync.Mutex
		var filters []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			filters = append(filters, r.URL.Path+"?"+r.URL.Query().Get("filter"))
			mu.Unlock()
			switch {
			case r.Header.Get("Authorization") != "Bearer "+standInToken:
				answer(w, http.StatusUnauthorized, googleError(http.StatusUnauthorized))
			case status != http.StatusOK:
				answer(w, status, googleError(status))
			case r.URL.Path == "/v3/projects/example-project/alertPolicies" && r.URL.Query().Get("filter") == `display_name = "`+displayName+`"`:
				answer(w, http.StatusOK, policies)
			case r.URL.Path == "/v3/projects/example-project/alertPolicies":
				answer(w, http.StatusOK, []byte(`{}`))
			case r.URL.Path == "/v3/projects/example-project/notificationChannels" && r.URL.Query().Get("filter") == `name = "`+channelName+`"`:
				answer(w, http.StatusOK, channels)
			default:
				answer(w, http.StatusNotFound, googleError(http.StatusNotFound))
			}
		}))
		t.Cleanup(server.Close)
		reader, err := newPolicyReader(t.Context(), server.URL+"/", standInTokens(), "example-project")
		if err != nil {
			t.Fatal(err)
		}
		return reader, &filters
	}
	captured := turnon.Policy{
		Name: "projects/example-project/alertPolicies/00000000000000000001", DisplayName: displayName, Enabled: true, Severity: "ERROR",
		Conditions: []turnon.Condition{{
			Query:              `max by (example_label_a, example_label_b) (last_over_time(custom_googleapis_com:example_metric{monitored_resource="global",project_id="example-project"}[25h])) > 0`,
			EvaluationInterval: time.Minute,
		}},
		Channels: []turnon.Channel{{Name: channelName, Type: "pubsub", Enabled: true}},
	}
	condition := func(t *testing.T, change func(condition map[string]any)) []byte {
		t.Helper()
		policy := decodeObject(t, policies)
		change(policy["alertPolicies"].([]any)[0].(map[string]any)["conditions"].([]any)[0].(map[string]any))
		return encodeObject(t, policy)
	}

	t.Run("the captured policy and its channel", func(t *testing.T) {
		reader, filters := start(t, policies, channels, http.StatusOK)
		got, err := reader.Policies(t.Context(), displayName)
		if err != nil || !reflect.DeepEqual(got, []turnon.Policy{captured}) {
			t.Errorf("Policies = %+v, %v; want %+v", got, err, captured)
		}
		want := []string{"/v3/projects/example-project/alertPolicies?display_name = \"" + displayName + "\"", "/v3/projects/example-project/notificationChannels?name = \"" + channelName + "\""}
		if !slices.Equal(*filters, want) {
			t.Errorf("the reader asked %q, want %q", *filters, want)
		}
	})
	t.Run("a display name no policy has", func(t *testing.T) {
		reader, _ := start(t, policies, channels, http.StatusOK)
		if got, err := reader.Policies(t.Context(), "envoy_marks_guard_failing"); err != nil || len(got) != 0 {
			t.Errorf("Policies = %+v, %v; want none", got, err)
		}
	})
	t.Run("a policy with a validity error and a channel disabled and unverified", func(t *testing.T) {
		policy := decodeObject(t, policies)
		policy["alertPolicies"].([]any)[0].(map[string]any)["validity"] = map[string]any{"code": 3, "message": "the condition's query does not parse"}
		channel := decodeObject(t, channels)
		channel["notificationChannels"].([]any)[0].(map[string]any)["enabled"] = false
		channel["notificationChannels"].([]any)[0].(map[string]any)["verificationStatus"] = "UNVERIFIED"
		reader, _ := start(t, encodeObject(t, policy), encodeObject(t, channel), http.StatusOK)
		got, err := reader.Policies(t.Context(), displayName)
		want := captured
		want.Validity = "the condition's query does not parse"
		want.Channels = []turnon.Channel{{Name: channelName, Type: "pubsub", Verification: "UNVERIFIED"}}
		if err != nil || !reflect.DeepEqual(got, []turnon.Policy{want}) {
			t.Errorf("Policies = %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("a duration of 300s, a second condition of another kind and no severity", func(t *testing.T) {
		policy := decodeObject(t, policies)
		first := policy["alertPolicies"].([]any)[0].(map[string]any)
		delete(first, "severity")
		first["conditions"].([]any)[0].(map[string]any)["conditionPrometheusQueryLanguage"].(map[string]any)["duration"] = "300s"
		first["conditions"] = append(first["conditions"].([]any), map[string]any{"displayName": "a threshold", "conditionThreshold": map[string]any{"duration": "60s"}})
		reader, _ := start(t, encodeObject(t, policy), channels, http.StatusOK)
		got, err := reader.Policies(t.Context(), displayName)
		want := captured
		want.Severity = ""
		want.Conditions = []turnon.Condition{{Query: captured.Conditions[0].Query, Duration: 300 * time.Second, EvaluationInterval: time.Minute}, {}}
		if err != nil || !reflect.DeepEqual(got, []turnon.Policy{want}) {
			t.Errorf("Policies = %+v, %v; want %+v", got, err, want)
		}
	})
	for _, field := range []string{"duration", "evaluationInterval"} {
		t.Run("a "+field+" that is no duration", func(t *testing.T) {
			body := condition(t, func(c map[string]any) {
				c["conditionPrometheusQueryLanguage"].(map[string]any)[field] = "five minutes"
			})
			reader, _ := start(t, body, channels, http.StatusOK)
			if got, err := reader.Policies(t.Context(), displayName); err == nil || !strings.Contains(err.Error(), "five minutes") || !strings.Contains(err.Error(), captured.Name) {
				t.Errorf("Policies = %+v, %v; want an error naming the policy and its %s", got, err, field)
			}
		})
	}
	t.Run("a channel the project does not answer", func(t *testing.T) {
		reader, _ := start(t, policies, []byte(`{}`), http.StatusOK)
		if got, err := reader.Policies(t.Context(), displayName); err == nil || !strings.Contains(err.Error(), channelName) {
			t.Errorf("Policies = %+v, %v; want an error naming %s", got, err, channelName)
		}
	})
	t.Run("a refused list", func(t *testing.T) {
		reader, _ := start(t, policies, channels, http.StatusForbidden)
		if got, err := reader.Policies(t.Context(), displayName); err == nil || !strings.Contains(err.Error(), "403") {
			t.Errorf("Policies = %+v, %v; want the 403", got, err)
		}
	})
}

// The series reader sends each selector to Managed Prometheus' query API for the project, with the
// stack's project_id, cluster and namespace among its labels, and each query as written, and
// answers its vector, as mm-fixtures' captured answer gives one.
func TestTheSeriesReaderAnswersPromQL(t *testing.T) {
	t.Parallel()
	captured := decodeObject(t, readCaptured(t, "prometheus-query.json"))
	start := func(t *testing.T, answerWith func(query string) (int, []byte)) (turnon.SeriesReader, *[]string) {
		t.Helper()
		var mu sync.Mutex
		var queries []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query().Get("query")
			mu.Lock()
			queries = append(queries, query)
			mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer "+standInToken || r.URL.Path != "/v1/projects/example-project/location/global/prometheus/api/v1/query" {
				answer(w, http.StatusUnauthorized, googleError(http.StatusUnauthorized))
				return
			}
			status, body := answerWith(query)
			answer(w, status, body)
		}))
		t.Cleanup(server.Close)
		return newSeriesReader(server.URL+"/", "example-project", turnon.Stack{ProjectID: "example-project", Cluster: "example-cluster", Namespace: "envoy"}, standInTokens()), &queries
	}
	filtered := func(query string) (int, []byte) {
		name, matchers, ok := parseSelector(query)
		if !ok {
			return http.StatusBadRequest, []byte(`{"status":"error","errorType":"bad_data","error":"invalid parameter \"query\""}`)
		}
		var result []any
		for _, s := range captured["data"].(map[string]any)["result"].([]any) {
			metric := s.(map[string]any)["metric"].(map[string]any)
			matches := metric["__name__"] == name
			for label, value := range matchers {
				matches = matches && metric[label] == value
			}
			if matches {
				result = append(result, s)
			}
		}
		body, err := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
		if err != nil {
			return http.StatusInternalServerError, []byte(err.Error())
		}
		return http.StatusOK, body
	}

	t.Run("up within the stack, as captured", func(t *testing.T) {
		raw := readCaptured(t, "prometheus-query.json")
		reader, queries := start(t, func(query string) (int, []byte) {
			if query != `up{cluster="example-cluster",namespace="envoy",project_id="example-project"}` {
				return http.StatusBadRequest, []byte(`{"status":"error","errorType":"bad_data","error":"unexpected query"}`)
			}
			return http.StatusOK, raw
		})
		samples, err := reader.Select(t.Context(), turnon.Selector{Name: "up"})
		if err != nil || len(samples) != 5 {
			t.Fatalf("Select = %+v, %v; want the five captured samples (queries %q)", samples, err, *queries)
		}
		first := samples[0]
		if first.Value != 1 || first.Labels["job"] != "envoy-listener" || first.Labels["instance"] != "envoy-listener-0000000000-00000:9020" || first.Labels["__name__"] != "up" {
			t.Errorf("the first sample is %+v, want the captured listener's up at 1", first)
		}
	})
	t.Run("a job's targets", func(t *testing.T) {
		reader, queries := start(t, filtered)
		samples, err := reader.Select(t.Context(), turnon.Selector{Name: "up", Labels: map[string]string{"job": "envoy-nats"}})
		if err != nil || len(samples) != 3 {
			t.Fatalf("Select = %+v, %v; want the three envoy-nats targets", samples, err)
		}
		if want := []string{`up{cluster="example-cluster",job="envoy-nats",namespace="envoy",project_id="example-project"}`}; !slices.Equal(*queries, want) {
			t.Errorf("the reader sent %q, want %q", *queries, want)
		}
	})
	t.Run("a query as written", func(t *testing.T) {
		reader, queries := start(t, filtered)
		const query = `up{job="envoy-nats",namespace="envoy"}`
		samples, err := reader.Query(t.Context(), query)
		if err != nil || len(samples) != 3 {
			t.Fatalf("Query = %+v, %v; want the three envoy-nats targets", samples, err)
		}
		if want := []string{query}; !slices.Equal(*queries, want) {
			t.Errorf("the reader sent %q, want %q", *queries, want)
		}
	})
	for _, row := range []struct {
		name, body string
		status     int
	}{
		{"the query API's own refusal", `{"status":"error","errorType":"bad_data","error":"invalid parameter \"query\""}`, http.StatusBadRequest},
		{"Google's refusal", string(googleError(http.StatusForbidden)), http.StatusForbidden},
		{"a matrix", `{"status":"success","data":{"resultType":"matrix","result":[]}}`, http.StatusOK},
		{"a value that is no number", `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"__name__":"up"},"value":[1798128984.266,"one"]}]}}`, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			reader, _ := start(t, func(string) (int, []byte) { return row.status, []byte(row.body) })
			if samples, err := reader.Select(t.Context(), turnon.Selector{Name: "up"}); err == nil {
				t.Errorf("Select = %+v, want an error", samples)
			}
		})
	}
}
