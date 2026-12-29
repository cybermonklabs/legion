package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

const codegraphSetting = "DISPATCH_CODEGRAPH_"

var _ = declareSettingGroup(settingGroup{
	Order: 31,
	Settings: []setting{
		{Name: codegraphSetting + "OWNER_PROJECT", Description: "Project whose scoped admin credentials can operate the CodeGraph commands. Unset disables the operator API."},
		{Name: codegraphSetting + "MANAGER_PROJECT", Required: "with codegraph-bases and no manager kubeconfig", Description: "Google Cloud project of the build manager."},
		{Name: codegraphSetting + "MANAGER_LOCATION", Required: "with codegraph-bases and no manager kubeconfig", Description: "Google Cloud location of the build manager."},
		{Name: codegraphSetting + "MANAGER_CLUSTER", Required: "with codegraph-bases and no manager kubeconfig", Description: "Google Kubernetes Engine cluster of the build manager."},
		{Name: codegraphSetting + "MANAGER_KUBECONFIG_FILE", Description: "Explicit kubeconfig path for the build manager. With no path the role discovers the cluster using Google Application Default Credentials."},
		{Name: codegraphSetting + "MANAGER_CONTEXT", Required: "with a manager kubeconfig", Description: "Context in the named manager kubeconfig."},
		{Name: codegraphSetting + "NAMESPACE", Required: "when scheduling builder Jobs", Description: "Build namespace in which the scheduler creates Jobs."},
		{Name: codegraphSetting + "BUILDER_IMAGE", Required: "when scheduling builder Jobs", Description: "Image containing the CodeGraph base builder."},
		{Name: codegraphSetting + "BUILDER_SERVICE_ACCOUNT", Required: "when scheduling builder Jobs", Description: "Kubernetes ServiceAccount that executes builder Jobs."},
		{Name: codegraphSetting + "BUILDER_GOOGLE_ACCOUNT", Required: "when scheduling builder Jobs", Description: "Google service account whose identity builder Jobs record in their results."},
		{Name: codegraphSetting + "QUEUE", Required: "when scheduling builder Jobs", Description: "Kueue LocalQueue admitting the builder Jobs."},
		{Name: codegraphSetting + "SPOT_CLASS", Required: "when scheduling builder Jobs", Description: "Compute class for incremental builds and short Jobs."},
		{Name: codegraphSetting + "ON_DEMAND_CLASS", Required: "when scheduling builder Jobs", Description: "Compute class for full builds."},
		{Name: codegraphSetting + "BUCKETS", Required: "when scheduling builder Jobs", Description: "Production buckets, as us-west1=name,us-central1=name."},
		{Name: codegraphSetting + "TEST_BUCKETS", Required: "when scheduling builder Jobs", Description: "Separate test buckets, as us-west1=name,us-central1=name."},
		{Name: codegraphSetting + "TEST_ONLY", Description: "Set to 1 to limit the role to test chains and the test bucket pair."},
		{Name: codegraphSetting + "DISCOVERY_ONLY", Description: "Set to 1 to read the named build manager's cluster metadata under the scheduler lease. Requires a manager project, location and cluster. Refuses kubeconfig and builder settings and leaves readiness unavailable."},
		{Name: codegraphSetting + "BROKER_URL", Description: "URL from which the builder obtains a repository-scoped token."},
		{Name: codegraphSetting + "BROKER_PROFILE", Description: "Broker profile for private-source builds and probes."},
		{Name: codegraphSetting + "BROKER_EGRESS_LABEL", Description: "Pod label key that grants builder Jobs access to the private-source broker."},
		{Name: codegraphSetting + "PROBE_WORKERS", Description: "JSON array of worker names, cluster names and pinned compute classes used for source fetch probes."},
		{Name: codegraphSetting + "SOURCE_BUNDLE_BUCKET", Description: "Exact name of the dedicated source bucket. Never use a build output bucket."},
		{Name: codegraphSetting + "SOURCE_BUNDLE_FALLBACK", Description: "Comma-separated private sources to fetch through staged bundles. Unset uses the broker. Enable for a repository only after the live source-bucket deny proof and a failed broker fetch on a real worker."},
		{Name: codegraphSetting + "PRIVATE_SOURCES", Description: "Comma-separated normalized repositories whose reviewed grants permit the builder to use the broker."},
	},
})

type codegraphConfig struct {
	managerProject, managerLocation, managerCluster           string
	kubeconfig, managerContext                                string
	namespace, image, serviceAccount, googleAccount           string
	queue, spotClass, onDemandClass, brokerURL, brokerProfile string
	brokerEgressLabel                                         string
	production, test                                          codegraphbases.BucketPair
	probeWorkers                                              map[string]codegraphProbeWorker
	privateSources                                            []string
	sourceBundleBucket                                        string
	sourceBundleFallback                                      []string
	testOnly, discoveryOnly                                   bool
}

type codegraphProbeWorker struct {
	Worker       string `json:"worker"`
	Cluster      string `json:"cluster"`
	ComputeClass string `json:"computeClass"`
}

func configureCodegraph(env settingValues, set roles.Set, problems *settingProblems) codegraphConfig {
	if !set.Has(roles.CodegraphBases) {
		return codegraphConfig{}
	}
	get := func(name string) string { return strings.TrimSpace(env.get(codegraphSetting + name)) }
	require := func(name string) string {
		value := get(name)
		if value == "" {
			name = codegraphSetting + name
			problems.add(name, "required", fmt.Errorf("%s is required for codegraph-bases", name))
		}
		return value
	}
	switch get("DISCOVERY_ONLY") {
	case "":
	case "1":
		for _, name := range []string{
			"MANAGER_KUBECONFIG_FILE", "MANAGER_CONTEXT", "NAMESPACE", "BUILDER_IMAGE", "BUILDER_SERVICE_ACCOUNT",
			"BUILDER_GOOGLE_ACCOUNT", "QUEUE", "SPOT_CLASS", "ON_DEMAND_CLASS", "BUCKETS", "TEST_BUCKETS", "TEST_ONLY",
			"BROKER_URL", "BROKER_PROFILE", "BROKER_EGRESS_LABEL", "PROBE_WORKERS", "PRIVATE_SOURCES", "SOURCE_BUNDLE_BUCKET", "SOURCE_BUNDLE_FALLBACK",
		} {
			if get(name) != "" {
				problems.invalid(codegraphSetting+name, fmt.Errorf("%s%s cannot be set in discovery-only mode", codegraphSetting, name))
			}
		}
		return codegraphConfig{
			discoveryOnly:  true,
			managerProject: require("MANAGER_PROJECT"), managerLocation: require("MANAGER_LOCATION"), managerCluster: require("MANAGER_CLUSTER"),
		}
	default:
		problems.invalid(codegraphSetting+"DISCOVERY_ONLY", fmt.Errorf("%sDISCOVERY_ONLY must be 1 or unset", codegraphSetting))
		return codegraphConfig{}
	}
	config := codegraphConfig{
		namespace: require("NAMESPACE"), image: require("BUILDER_IMAGE"), serviceAccount: require("BUILDER_SERVICE_ACCOUNT"),
		googleAccount: require("BUILDER_GOOGLE_ACCOUNT"), queue: require("QUEUE"), spotClass: require("SPOT_CLASS"),
		onDemandClass: require("ON_DEMAND_CLASS"), brokerURL: get("BROKER_URL"), kubeconfig: get("MANAGER_KUBECONFIG_FILE"),
		brokerProfile:     get("BROKER_PROFILE"),
		brokerEgressLabel: get("BROKER_EGRESS_LABEL"),
	}
	if config.kubeconfig == "" {
		config.managerProject = require("MANAGER_PROJECT")
		config.managerLocation = require("MANAGER_LOCATION")
		config.managerCluster = require("MANAGER_CLUSTER")
	} else {
		config.managerContext = require("MANAGER_CONTEXT")
	}
	parsePair := func(name string) codegraphbases.BucketPair {
		raw := require(name)
		if raw == "" {
			return nil
		}
		pair, err := codegraphbases.ParseBucketPair(raw)
		if err == nil && (pair["us-west1"] == "" || pair["us-central1"] == "") {
			err = fmt.Errorf("expected us-west1 and us-central1")
		}
		if err != nil {
			problems.invalid(codegraphSetting+name, fmt.Errorf("%s%s: %w", codegraphSetting, name, err))
			return nil
		}
		return pair
	}
	config.production, config.test = parsePair("BUCKETS"), parsePair("TEST_BUCKETS")
	if config.production != nil && config.test != nil {
		if err := testguard.ValidateTargets(config.test, config.test, config.production); err != nil {
			problems.invalid(codegraphSetting+"TEST_BUCKETS", fmt.Errorf("%sTEST_BUCKETS: %w", codegraphSetting, err))
		}
	}
	switch get("TEST_ONLY") {
	case "":
	case "1":
		config.testOnly = true
	default:
		problems.invalid(codegraphSetting+"TEST_ONLY", fmt.Errorf("%sTEST_ONLY must be 1 or unset", codegraphSetting))
	}
	if config.brokerURL != "" {
		_, err := httpURLSetting(codegraphSetting+"BROKER_URL", "builder broker", config.brokerURL)
		problems.invalid(codegraphSetting+"BROKER_URL", err)
	}
	if (config.brokerURL == "") != (config.brokerProfile == "") {
		problems.invalid(codegraphSetting+"BROKER_PROFILE", fmt.Errorf("%sBROKER_URL and %sBROKER_PROFILE must be set together", codegraphSetting, codegraphSetting))
	}
	if value := get("PROBE_WORKERS"); value != "" {
		var err error
		config.probeWorkers, err = parseCodegraphProbeWorkers(value)
		problems.invalid(codegraphSetting+"PROBE_WORKERS", err)
	}
	config.privateSources = splitCodegraphSetting(get("PRIVATE_SOURCES"))
	if len(config.privateSources) != 0 && config.brokerURL == "" {
		problems.invalid(codegraphSetting+"BROKER_URL", fmt.Errorf("%sBROKER_URL is required for private sources", codegraphSetting))
	}
	config.sourceBundleBucket = get("SOURCE_BUNDLE_BUCKET")
	config.sourceBundleFallback = splitCodegraphSetting(get("SOURCE_BUNDLE_FALLBACK"))
	if config.sourceBundleBucket != "" || len(config.sourceBundleFallback) > 0 {
		problems.invalid(codegraphSetting+"SOURCE_BUNDLE_BUCKET", config.validateSourceBundleBucket())
	}
	for _, repo := range config.sourceBundleFallback {
		if !validCodegraphBundleRepo(repo) || !slices.Contains(config.privateSources, repo) {
			problems.invalid(codegraphSetting+"SOURCE_BUNDLE_FALLBACK", fmt.Errorf("%sSOURCE_BUNDLE_FALLBACK must name only normalized repositories in %sPRIVATE_SOURCES", codegraphSetting, codegraphSetting))
			break
		}
	}
	return config
}

func parseCodegraphProbeWorkers(value string) (map[string]codegraphProbeWorker, error) {
	var workers []codegraphProbeWorker
	if err := json.Unmarshal([]byte(value), &workers); err != nil {
		return nil, fmt.Errorf("read CodeGraph probe worker inventory: %w", err)
	}
	inventory := make(map[string]codegraphProbeWorker, len(workers))
	for _, worker := range workers {
		if worker.Worker == "" || worker.Cluster == "" || worker.ComputeClass == "" {
			return nil, fmt.Errorf("each CodeGraph probe worker requires a worker, cluster and compute class")
		}
		if _, exists := inventory[worker.Worker]; exists {
			return nil, fmt.Errorf("duplicate CodeGraph probe worker %q", worker.Worker)
		}
		inventory[worker.Worker] = worker
	}
	return inventory, nil
}

func splitCodegraphSetting(value string) []string {
	var values []string
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			values = append(values, item)
		}
	}
	return values
}

var codegraphProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func codegraphOwnerProject(env settingValues, problems *settingProblems) string {
	const name = codegraphSetting + "OWNER_PROJECT"
	project := strings.TrimSpace(env.get(name))
	if project != "" && !codegraphProjectKey.MatchString(project) {
		problems.invalid(name, fmt.Errorf("%s must be a Dispatch project key", name))
	}
	return project
}
