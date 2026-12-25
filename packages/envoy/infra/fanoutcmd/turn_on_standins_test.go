package fanoutcmd

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	standInProject   = "example-project"
	standInNamespace = "envoy"
	inClusterToken   = "token-of-the-in-cluster-service-account"
	testObject       = "gs://example-marks-on/marks-on"
	testMarkOwner    = "example-mark-owner"
	testRelease      = "hub-a"
	testPartitions   = 2
)

var testPopulation = turnon.Population{Live: 4_000, StartsPerMinute: 3}

// roomFor is the smallest byte limit that holds need outside a 30% free room.
func roomFor(need uint64) int64 {
	return int64((need*10 + 6) / 7)
}

// memoryStores stands in for the NATS reads: the streams, durables and subjects it holds, each a
// stream or durable it lacks answering ErrMissing.
type memoryStores struct {
	mu        sync.Mutex
	streams   map[string]turnon.StreamInfo
	consumers map[string]turnon.ConsumerInfo
	subjects  map[string][]string
	reads     atomic.Int64
}

// passingStores are the stores of a stack sized for population with one owner and partitions
// partitions, each as topology's fixed settings declare it, and each partition's end durable as
// scan provisions it.
func passingStores(population turnon.Population, partitions uint32) *memoryStores {
	marks, ends := topology.SessionMarksFixedSettings(), topology.SessionEndsFixedSettings()
	marks.Stream.MaxBytes = roomFor(topology.SessionMarksNeedBytes(population.Live, population.StartsPerMinute))
	ends.Stream.MaxBytes = roomFor(topology.SessionEndsNeedBytes(population.Live, population.StartsPerMinute, 1))
	fanout := topology.FanoutStateFixedSettings()
	fanoutConfig := fanout.Config()
	fanoutConfig.MaxBytes = roomFor(topology.FanoutMarkTermsBytes(population.Live, population.StartsPerMinute, 1, partitions))
	notifications := turnon.StreamInfo{}
	notifications.Config.Name = "ENVOY_NOTIFICATIONS"
	notifications.Config.Subjects = []string{"notifications.>"}
	m := &memoryStores{
		streams: map[string]turnon.StreamInfo{
			"KV_" + native.MarksBucket:  {Config: *marks.Stream, AllowAtomic: marks.AllowAtomic},
			"KV_" + native.EndsBucket:   {Config: *ends.Stream, AllowAtomic: ends.AllowAtomic},
			"KV_" + native.FanoutBucket: {Config: fanoutConfig, AllowAtomic: fanout.AllowAtomic},
			"ENVOY_NOTIFICATIONS":       notifications,
		},
		consumers: map[string]turnon.ConsumerInfo{},
		subjects:  map[string][]string{},
	}
	for p := range partitions {
		config := scan.EndReaderConsumerConfig(p)
		m.consumers["KV_"+native.EndsBucket+"/"+config.Durable] = turnon.ConsumerInfo{Config: config}
	}
	return m
}

func (m *memoryStores) StreamInfo(_ context.Context, stream string) (turnon.StreamInfo, error) {
	m.reads.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	info, ok := m.streams[stream]
	if !ok {
		return turnon.StreamInfo{}, fmt.Errorf("STREAM.INFO %s: %w", stream, turnon.ErrMissing)
	}
	return info, nil
}

func (m *memoryStores) ConsumerInfo(_ context.Context, stream, durable string) (turnon.ConsumerInfo, error) {
	m.reads.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	info, ok := m.consumers[stream+"/"+durable]
	if !ok {
		return turnon.ConsumerInfo{}, fmt.Errorf("CONSUMER.INFO %s %s: %w", stream, durable, turnon.ErrMissing)
	}
	return info, nil
}

func (m *memoryStores) list(stream, filter string) ([]string, error) {
	m.reads.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.streams[stream]; !ok {
		return nil, fmt.Errorf("list %s: %w", stream, turnon.ErrMissing)
	}
	var keys []string
	for _, subject := range m.subjects[stream] {
		if subjectMatches(filter, subject) {
			keys = append(keys, subject)
		}
	}
	return keys, nil
}

func (m *memoryStores) ListRecords(_ context.Context, stream, filter string) ([]string, error) {
	return m.list(stream, filter)
}

func (m *memoryStores) ListKeys(_ context.Context, stream, filter string) ([]string, error) {
	return m.list(stream, filter)
}

func (m *memoryStores) plant(stream, subject string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subjects[stream] = append(m.subjects[stream], subject)
}

func (m *memoryStores) setMaxBytes(stream string, limit int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := m.streams[stream]
	info.Config.MaxBytes = limit
	m.streams[stream] = info
}

// subjectMatches reports whether the NATS subject filter matches subject.
func subjectMatches(filter, subject string) bool {
	f, s := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range f {
		switch {
		case token == ">":
			return len(s) > i
		case i >= len(s):
			return false
		case token != "*" && token != s[i]:
			return false
		}
	}
	return len(f) == len(s)
}

// kubeCluster stands in for one cluster's Kubernetes API: the Deployments it holds, by namespace
// and name, each the body it answers with 200, every other one answering 404; it answers only the
// token it is given.
type kubeCluster struct {
	server      *httptest.Server
	token       string
	mu          sync.Mutex
	deployments map[string][]byte
	gets        []string
}

func newKubeCluster(t *testing.T, token string) *kubeCluster {
	t.Helper()
	k := &kubeCluster{token: token, deployments: map[string][]byte{}}
	notFound := readCaptured(t, "deployment-not-found.json")
	k.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		k.gets = append(k.gets, r.URL.Path)
		body, ok := k.deployments[r.URL.Path]
		k.mu.Unlock()
		switch {
		case r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+k.token:
			answer(w, http.StatusUnauthorized, []byte(`{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
		case !ok:
			answer(w, http.StatusNotFound, notFound)
		default:
			answer(w, http.StatusOK, body)
		}
	}))
	t.Cleanup(k.server.Close)
	return k
}

func deploymentPath(namespace, name string) string {
	return "/apis/apps/v1/namespaces/" + namespace + "/deployments/" + name
}

// put holds a Deployment of namespace and name built from the captured Deployment, with labels in
// place of its own and each container's environment env.
func (k *kubeCluster) put(t *testing.T, namespace, name string, labels map[string]string, env ...map[string]string) {
	t.Helper()
	deployment := decodeObject(t, readCaptured(t, "deployment.json"))
	metadata := deployment["metadata"].(map[string]any)
	metadata["name"], metadata["namespace"] = name, namespace
	asLabels := map[string]any{}
	for k, v := range labels {
		asLabels[k] = v
	}
	metadata["labels"] = asLabels
	if len(env) > 0 {
		template := deployment["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		var containers []any
		for i, vars := range env {
			var list []any
			for _, name := range slices.Sorted(maps.Keys(vars)) {
				list = append(list, map[string]any{"name": name, "value": vars[name]})
			}
			list = append(list, map[string]any{"name": "FROM_A_SECRET", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "s", "key": "k"}}})
			containers = append(containers, map[string]any{"name": "container-" + strconv.Itoa(i), "image": "example", "env": list})
		}
		template["containers"] = containers
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.deployments[deploymentPath(namespace, name)] = encodeObject(t, deployment)
}

func (k *kubeCluster) remove(namespace, name string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.deployments, deploymentPath(namespace, name))
}

func (k *kubeCluster) got(path string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Contains(k.gets, path)
}

func (k *kubeCluster) getCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.gets)
}

func (k *kubeCluster) ca() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(k.server.Certificate())
	return pool
}

// gkeCluster is a cluster the GKE stand-in answers: the Kubernetes stand-in it names, and lacks,
// "endpoint" for a cluster with only a DNS-based endpoint or "ca" for one with no CA.
type gkeCluster struct {
	kube  *kubeCluster
	lacks string
}

// turnOnStack is a stack where every check of the turn-on read passes, on stand-ins: GKE and the
// owner's cluster, the cluster fan-out runs in, Cloud Monitoring's policies and channels, Managed
// Prometheus, Cloud Storage's marks-on object and the NATS reads.
type turnOnStack struct {
	stores     *memoryStores
	gke        *httptest.Server
	gkeMu      sync.Mutex
	clusters   map[string]gkeCluster
	gkeGets    []string
	owner      *kubeCluster
	inCluster  *kubeCluster
	monitoring *httptest.Server
	prometheus *httptest.Server
	storage    *httptest.Server
	object     atomic.Int64
	requests   atomic.Int64
	seriesMu   sync.Mutex
	series     []promSample
	policiesMu sync.Mutex
	policies   map[string]map[string]any
}

type promSample struct {
	labels map[string]string
	value  string
}

const ownerCluster = "projects/" + standInProject + "/locations/us-west1/clusters/example-cluster"

var stackOwner = turnon.Owner{Key: "controller", Project: standInProject, Location: "us-west1", Cluster: "example-cluster", Namespace: "example-namespace", Deployment: "example-owner"}

// stackCluster is the cluster of the stack the read judges, which its series carry.
const stackCluster = "example-cluster"

// declaredPolicies are the policy bodies Cloud Monitoring answers for a stack whose policies are
// in the declared form, each from template, the captured policy: for each rule the owner marks
// answers, under its alert name, one PromQL condition of its expression rendered for the stack,
// its for and 30 seconds; for the target-down policy, its query over fan-out's up within the
// stack, 300 seconds and 30 seconds; each enabled, of severity ERROR.
func declaredPolicies(t *testing.T, template map[string]any) map[string]map[string]any {
	t.Helper()
	file, err := alertrules.Parse(alerts.DeliveryRules)
	if err != nil {
		t.Fatal(err)
	}
	group, err := file.RenderForStack(nil, alertrules.Stack{ProjectID: standInProject, Cluster: stackCluster, Namespace: standInNamespace, CatchupDeployment: testRelease + "-catchup"})
	if err != nil {
		t.Fatal(err)
	}
	policy := func(name, query string, duration time.Duration) map[string]any {
		body := decodeObject(t, encodeObject(t, template))
		body["displayName"] = name
		body["enabled"] = true
		body["severity"] = "ERROR"
		body["conditions"] = []any{map[string]any{
			"displayName": name,
			"conditionPrometheusQueryLanguage": map[string]any{
				"query": query, "duration": fmt.Sprintf("%ds", int64(duration.Seconds())), "evaluationInterval": "30s",
			},
		}}
		return body
	}
	up := fmt.Sprintf(`up{project_id=%q,cluster=%q,namespace=%q,job=%q}`, standInProject, stackCluster, standInNamespace, turnon.FanoutJob(testRelease))
	policies := map[string]map[string]any{
		turnon.FanoutTargetDownPolicy: policy(turnon.FanoutTargetDownPolicy, up+" == 0 or (absent_over_time("+up+"[5m]) and on () (count_over_time("+up+"[20h]) > 0))", 300*time.Second),
	}
	for _, rule := range group.Rules {
		if rule.Annotations["owner"] != "marks" {
			continue
		}
		duration, err := time.ParseDuration(rule.For)
		if err != nil {
			t.Fatal(err)
		}
		policies[rule.Alert] = policy(rule.Alert, rule.Expr, duration)
	}
	return policies
}

func ownerServesLabels() map[string]string {
	return map[string]string{standInLabel: "restore-last-intent.lane-reader.owner-lane", "app.kubernetes.io/name": "example-owner"}
}

func fanoutEnv() map[string]string {
	return map[string]string{
		service.MarksOnObjectSetting: testObject,
		service.OwnerLanesSetting:    testMarkOwner,
		service.PartitionsSetting:    strconv.Itoa(testPartitions),
	}
}

func newTurnOnStack(t *testing.T) *turnOnStack {
	t.Helper()
	s := &turnOnStack{stores: passingStores(testPopulation, testPartitions), clusters: map[string]gkeCluster{}}
	s.object.Store(http.StatusNotFound)
	s.owner = newKubeCluster(t, standInToken)
	s.owner.put(t, stackOwner.Namespace, stackOwner.Deployment, ownerServesLabels())
	s.clusters[ownerCluster] = gkeCluster{kube: s.owner}
	s.inCluster = newKubeCluster(t, inClusterToken)
	s.inCluster.put(t, standInNamespace, turnon.FanoutJob(testRelease), map[string]string{"app.kubernetes.io/name": turnon.FanoutJob(testRelease)}, fanoutEnv(), map[string]string{"OTHER": "x"})

	clusterTemplate := decodeObject(t, readCaptured(t, "cluster.json"))
	s.gke = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		s.gkeMu.Lock()
		s.gkeGets = append(s.gkeGets, r.URL.Path)
		cluster, ok := s.clusters[strings.TrimPrefix(r.URL.Path, "/v1/")]
		s.gkeMu.Unlock()
		switch {
		case r.Header.Get("Authorization") != "Bearer "+standInToken:
			answer(w, http.StatusUnauthorized, googleError(http.StatusUnauthorized))
			return
		case r.Method != http.MethodGet || !ok:
			answer(w, http.StatusNotFound, googleError(http.StatusNotFound))
			return
		}
		body := decodeObject(t, encodeObject(t, clusterTemplate))
		address := cluster.kube.server.Listener.Addr().String()
		body["endpoint"] = address
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cluster.kube.server.Certificate().Raw})
		body["masterAuth"].(map[string]any)["clusterCaCertificate"] = base64.StdEncoding.EncodeToString(ca)
		switch cluster.lacks {
		case "endpoint":
			delete(body, "endpoint")
			body["controlPlaneEndpointsConfig"] = map[string]any{"dnsEndpointConfig": map[string]any{"endpoint": address, "allowExternalTraffic": true}}
		case "ca":
			delete(body["masterAuth"].(map[string]any), "clusterCaCertificate")
		}
		answer(w, http.StatusOK, encodeObject(t, body))
	}))
	t.Cleanup(s.gke.Close)

	policy := decodeObject(t, readCaptured(t, "alert-policies.json"))["alertPolicies"].([]any)[0].(map[string]any)
	s.policies = declaredPolicies(t, policy)
	channels := readCaptured(t, "notification-channels.json")
	channelName := policy["notificationChannels"].([]any)[0].(string)
	displayName := regexp.MustCompile(`^display_name = "(.*)"$`)
	s.monitoring = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		filter := r.URL.Query().Get("filter")
		switch {
		case r.Header.Get("Authorization") != "Bearer "+standInToken:
			answer(w, http.StatusUnauthorized, googleError(http.StatusUnauthorized))
		case r.URL.Path == "/v3/projects/"+standInProject+"/alertPolicies" && displayName.MatchString(filter):
			name := displayName.FindStringSubmatch(filter)[1]
			s.policiesMu.Lock()
			found, ok := s.policies[name]
			s.policiesMu.Unlock()
			if !ok {
				answer(w, http.StatusOK, []byte(`{}`))
				return
			}
			answer(w, http.StatusOK, encodeObject(t, map[string]any{"alertPolicies": []any{found}, "totalSize": 1}))
		case r.URL.Path == "/v3/projects/"+standInProject+"/notificationChannels" && filter == `name = "`+channelName+`"`:
			answer(w, http.StatusOK, channels)
		default:
			answer(w, http.StatusNotFound, googleError(http.StatusNotFound))
		}
	}))
	t.Cleanup(s.monitoring.Close)

	s.series = passingSeries()
	s.prometheus = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+standInToken || r.URL.Path != "/v1/projects/"+standInProject+"/location/global/prometheus/api/v1/query" {
			answer(w, http.StatusUnauthorized, googleError(http.StatusUnauthorized))
			return
		}
		name, matchers, ok := parseSelector(r.URL.Query().Get("query"))
		if !ok {
			answer(w, http.StatusBadRequest, []byte(`{"status":"error","errorType":"bad_data","error":"invalid parameter \"query\""}`))
			return
		}
		s.seriesMu.Lock()
		var result []any
		for _, sample := range s.series {
			if sample.labels["__name__"] != name {
				continue
			}
			matches := true
			for label, value := range matchers {
				matches = matches && sample.labels[label] == value
			}
			if matches {
				result = append(result, map[string]any{"metric": sample.labels, "value": []any{1798128984.266, sample.value}})
			}
		}
		s.seriesMu.Unlock()
		answer(w, http.StatusOK, encodeObject(t, map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}}))
	}))
	t.Cleanup(s.prometheus.Close)

	s.storage = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		status := int(s.object.Load())
		switch {
		case r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/example-marks-on/o/marks-on":
			answer(w, http.StatusBadRequest, []byte(`{"error":{"code":400,"message":"unexpected request"}}`))
		case status != http.StatusOK:
			answer(w, status, fmt.Appendf(nil, `{"error":{"code":%d,"message":"%s"}}`, status, http.StatusText(status)))
		default:
			answer(w, http.StatusOK, []byte(`{"kind":"storage#object","bucket":"example-marks-on","name":"marks-on","generation":"1"}`))
		}
	}))
	t.Cleanup(s.storage.Close)
	return s
}

var selectorPattern = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?$`)

var matcherPattern = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)=("(?:[^"\\]|\\.)*")`)

// parseSelector reads an instant vector selector of label equalities alone.
func parseSelector(query string) (string, map[string]string, bool) {
	parts := selectorPattern.FindStringSubmatch(query)
	if parts == nil {
		return "", nil, false
	}
	matchers := map[string]string{}
	rest := parts[2]
	for _, m := range matcherPattern.FindAllStringSubmatchIndex(rest, -1) {
		value, err := strconv.Unquote(rest[m[4]:m[5]])
		if err != nil {
			return "", nil, false
		}
		matchers[rest[m[2]:m[3]]] = value
	}
	if strings.Count(rest, "=") != len(matchers) {
		return "", nil, false
	}
	return parts[1], matchers, true
}

func sample(name, job, instance, value string, labels ...string) promSample {
	s := promSample{labels: map[string]string{"__name__": name, "job": job, "instance": instance, "namespace": standInNamespace, "project_id": standInProject, "cluster": stackCluster}, value: value}
	for i := 0; i+1 < len(labels); i += 2 {
		s.labels[labels[i]] = labels[i+1]
	}
	return s
}

// passingSeries are the series of a stack where every series check passes.
func passingSeries() []promSample {
	fanoutJob, rolesJob := turnon.FanoutJob(testRelease), turnon.RolesJob(testRelease)
	fanout := []string{"hub-a-fanout-0:8090", "hub-a-fanout-1:8090", "hub-a-fanout-2:8090"}
	var series []promSample
	for _, instance := range fanout {
		series = append(series, sample("up", fanoutJob, instance, "1"))
		for _, name := range turnon.ReplicaSeries() {
			series = append(series, sample(name, fanoutJob, instance, "0"))
		}
	}
	for p := range testPartitions {
		for _, name := range turnon.PartitionSeries() {
			series = append(series, sample(name, fanoutJob, fanout[p], "0", "partition", strconv.Itoa(p)))
		}
	}
	for _, instance := range []string{"hub-a-roles-0:9090", "hub-a-roles-1:9090"} {
		series = append(series, sample("up", rolesJob, instance, "1"), sample(turnon.RolesReadySeries, rolesJob, instance, "1"), sample(turnon.RolesLegacySeries, rolesJob, instance, "0"))
	}
	for _, job := range turnon.ListenerJobs(testRelease) {
		instance := job + "-0000000000-00000:9020"
		series = append(series, sample("up", job, instance, "1"), sample(turnon.ListenerPrivateSeries, job, instance, "1"))
	}
	return series
}

// setSeries replaces the series of name on instance by value, or removes it for "".
func (s *turnOnStack) setSeries(name, instance, value string) {
	s.seriesMu.Lock()
	defer s.seriesMu.Unlock()
	kept := s.series[:0]
	for _, sample := range s.series {
		if sample.labels["__name__"] == name && sample.labels["instance"] == instance {
			if value == "" {
				continue
			}
			sample.value = value
		}
		kept = append(kept, sample)
	}
	s.series = kept
}

// apis are the turn-on read's APIs on the stack's stand-ins.
func (s *turnOnStack) apis() turnOnAPIs {
	return turnOnAPIs{
		credential: func(context.Context) (oauth2.TokenSource, string, error) {
			return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: standInToken}), standInProject, nil
		},
		gkeEndpoint:        s.gke.URL + "/",
		monitoringEndpoint: s.monitoring.URL + "/",
		prometheusEndpoint: s.prometheus.URL + "/",
		storageEndpoint:    s.storage.URL + "/storage/v1/",
		inCluster: func() (inClusterConfig, error) {
			return inClusterConfig{
				endpoint:  s.inCluster.server.Listener.Addr().String(),
				ca:        s.inCluster.ca(),
				tokens:    oauth2.StaticTokenSource(&oauth2.Token{AccessToken: inClusterToken}),
				namespace: standInNamespace,
			}, nil
		},
		stores: func([]string, string) (turnon.StoreReader, func(), error) { return s.stores, func() {}, nil },
	}
}

// inputs writes the committed inputs' files under dir: the owner-serves file of owner with state,
// and the population file.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func ownerServesFile(owner turnon.Owner, state string) string {
	raw, err := json.Marshal(map[string]any{"controller": map[string]string{
		"state": state, "project": owner.Project, "location": owner.Location, "cluster": owner.Cluster, "namespace": owner.Namespace, "deployment": owner.Deployment,
	}})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// turnOnArgs are the arguments of a read at appliedCommit with every input at that commit; list
// leaves out a flag whose field is empty.
type turnOnArgs struct {
	applied, ownerServes, label, release, stack, population, hostUsers, markOwners, object, creds string
}

func (s *turnOnStack) args(t *testing.T) turnOnArgs {
	t.Helper()
	return turnOnArgs{
		applied:     appliedCommit,
		ownerServes: appliedCommit + ":" + writeFile(t, "owner-serves-staging.json", ownerServesFile(stackOwner, "on")),
		label:       appliedCommit + ":" + standInLabel,
		release:     appliedCommit + ":" + testRelease,
		stack:       appliedCommit + ":" + standInProject + "/" + stackCluster + "/" + standInNamespace,
		population:  appliedCommit + ":" + writeFile(t, "population.json", fmt.Sprintf(`{"live": %d, "starts_per_minute": %d}`, testPopulation.Live, testPopulation.StartsPerMinute)),
		hostUsers:   appliedCommit + ":",
		markOwners:  appliedCommit + ":" + testMarkOwner,
		object:      appliedCommit + ":" + testObject,
		creds:       writeFile(t, "turn-on.creds", "a credential file"),
	}
}

// committed are the fields of a's committed inputs.
func (a *turnOnArgs) committed() []*string {
	return []*string{&a.ownerServes, &a.label, &a.release, &a.stack, &a.population, &a.hostUsers, &a.markOwners, &a.object}
}

func (a turnOnArgs) list() []string {
	var args []string
	for _, flag := range []struct{ name, value string }{
		{"--nats-url", "nats://nats.envoy.svc:4222"},
		{"--nats-creds", a.creds},
		{"--applied-commit", a.applied},
		{"--owner-serves", a.ownerServes},
		{"--owner-serves-label", a.label},
		{"--hub-release", a.release},
		{"--stack", a.stack},
		{"--host-users", a.hostUsers},
		{"--mark-owners", a.markOwners},
		{"--marks-on-object", a.object},
		{"--population", a.population},
	} {
		if flag.value != "" {
			args = append(args, flag.name, flag.value)
		}
	}
	return args
}

func runTurnOnRead(t *testing.T, args []string, apis turnOnAPIs) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := turnOnRead(t.Context(), args, &stdout, &stderr, apis)
	t.Logf("stderr: %s", stderr.String())
	return code, stdout.String()
}

// decodeTurnOnReport is stdout as exactly one report.
func decodeTurnOnReport(t *testing.T, stdout string) turnon.Report {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(stdout))
	decoder.DisallowUnknownFields()
	var report turnon.Report
	if err := decoder.Decode(&report); err != nil {
		t.Fatalf("stdout %q is not one report: %v", stdout, err)
	}
	if decoder.More() {
		t.Fatalf("stdout %q holds more than one JSON value", stdout)
	}
	return report
}

func reportCheck(report turnon.Report, name string) (turnon.Check, bool) {
	i := slices.IndexFunc(report.Checks, func(c turnon.Check) bool { return c.Name == name })
	if i < 0 {
		return turnon.Check{}, false
	}
	return report.Checks[i], true
}

func failedOf(report turnon.Report) []string {
	var failed []string
	for _, c := range report.Checks {
		if c.Result != turnon.Pass {
			failed = append(failed, c.Name+": "+c.Detail)
		}
	}
	return failed
}
