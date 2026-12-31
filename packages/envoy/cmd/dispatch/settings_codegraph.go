package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/readprofiles"
	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	strictjson "sigs.k8s.io/json"
)

const codegraphSetting = "DISPATCH_CODEGRAPH_"

var _ = declareSettingGroup(settingGroup{
	Order: 34,
	Settings: []setting{
		{Name: codegraphSetting + "OWNER_PROJECT", Required: "no", Description: "Project whose scoped admin credentials can operate the CodeGraph commands. Unset disables the operator API."},
		{Name: codegraphSetting + "MANAGER_PROJECT", Required: "when the scheduler discovers the manager", Description: "Google Cloud project of the build manager."},
		{Name: codegraphSetting + "MANAGER_LOCATION", Required: "when the scheduler discovers the manager", Description: "Google Cloud location of the build manager."},
		{Name: codegraphSetting + "MANAGER_CLUSTER", Required: "when the scheduler discovers the manager", Description: "Google Kubernetes Engine cluster of the build manager."},
		{Name: codegraphSetting + "MANAGER_KUBECONFIG_FILE", Required: "no", Description: "Explicit kubeconfig path for the build manager. With no path the role discovers the cluster using Google Application Default Credentials."},
		{Name: codegraphSetting + "MANAGER_CONTEXT", Required: "when a manager kubeconfig is configured", Description: "Context in the named manager kubeconfig."},
		{Name: codegraphSetting + "NAMESPACE", Required: "when scheduling builder Jobs", Description: "Build namespace in which the scheduler creates Jobs."},
		{Name: codegraphSetting + "BUILDER_IMAGE", Required: "when scheduling builder Jobs", Description: "Image containing the CodeGraph base builder."},
		{Name: codegraphSetting + "BUILDER_SERVICE_ACCOUNT", Required: "when scheduling builder Jobs", Description: "Kubernetes ServiceAccount that executes builder Jobs."},
		{Name: codegraphSetting + "BUILDER_GOOGLE_ACCOUNT", Required: "when scheduling builder Jobs", Description: "Google service account whose identity builder Jobs record in their results."},
		{Name: codegraphSetting + "QUEUE", Required: "when scheduling builder Jobs", Description: "Kueue LocalQueue admitting the builder Jobs."},
		{Name: codegraphSetting + "SPOT_CLASS", Required: "when scheduling builder Jobs", Description: "Compute class for incremental builds and short Jobs."},
		{Name: codegraphSetting + "ON_DEMAND_CLASS", Required: "when scheduling builder Jobs", Description: "Compute class for full builds."},
		{Name: codegraphSetting + "BUCKETS", Required: "when scheduling builder Jobs", Description: "Production buckets, as us-west1=name,us-central1=name."},
		{Name: codegraphSetting + "TEST_BUCKETS", Required: "when scheduling builder Jobs", Description: "Separate test buckets, as us-west1=name,us-central1=name."},
		{Name: codegraphSetting + "DISK_PROFILES", Required: "when scheduling builder Jobs", Description: "Measured ephemeral disk profiles as a JSON array. Enroll only repository and engine pairs whose full and update profiles name their actual compute classes."},
		{Name: codegraphSetting + "REGISTRATION_AUDIENCE", Required: "when the registration subject is configured", Description: "Exact Google identity token audience for the CodeGraph release gate."},
		{Name: codegraphSetting + "REGISTRATION_SUBJECT", Required: "when the registration audience is configured", Description: "Numeric Google service account subject for the CodeGraph release gate."},
		{Name: codegraphSetting + "AUTHORIZATION_ONLY_SOURCES", Required: "no", Description: "JSON object mapping normalized GitHub repository names to numeric repository IDs for authorization-only test enrollment."},
		{Name: codegraphSetting + "TEST_ONLY", Required: "no", Description: "Set to 1 to limit the role to test chains and the test bucket pair."},
		{Name: codegraphSetting + "DISCOVERY_ONLY", Required: "no", Description: "Set to 1 to read the named build manager's cluster metadata under the scheduler lease. Requires a manager project, location and cluster. Refuses kubeconfig and builder settings and leaves readiness unavailable."},
		{Name: codegraphSetting + "BROKER_URL", Required: "when scheduling builder Jobs", Description: "URL from which the builder obtains a repository-scoped token."},
		{Name: codegraphSetting + "BROKER_PROFILE", Required: "when scheduling builder Jobs", Description: "Broker profile for private-source builds and probes."},
		{Name: readprofiles.Setting, Required: "when the scheduler reads GitHub through the broker", Description: "Comma-separated owner=PROFILE entries: for each GitHub owner, the broker profile, held behind the airlock proxy, with which the scheduler reads that owner's repositories. Each owner is a GitHub login in lower case, named once. The scheduler asks for each grant with no target, and the broker refuses that for a token profile that names more than one account, so give each owner a profile of that owner's account alone: one profile named for two owners is refused. Every repository, branch, activity and compare read and every source bundle fetch of a repository goes through DISPATCH_BROKER_PROXY_URL under its owner's profile, with the grant's placeholder, which the proxy swaps for the token it holds. A refused grant fails the read, and a repository whose owner no entry names is source-unreadable: the scheduler never reads GitHub with no credential. Each repository in DISPATCH_CODEGRAPH_PRIVATE_SOURCES needs its owner's entry. Requires DISPATCH_CODEGRAPH_GITHUB_READ_BROKER_SERVICE, DISPATCH_AGENT_SECRETS_URL, DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE, DISPATCH_BROKER_URL, DISPATCH_BROKER_PROXY_URL and DISPATCH_BROKER_CA_FILE, and no GitHub App key; a scheduler that reads GitHub needs this setting or the GitHub App key. Refused in discovery-only mode, for a reserved broker name, for a profile named for two owners, and for DISPATCH_CODEGRAPH_BROKER_PROFILE."},
		{Name: codegraphSetting + "GITHUB_READ_BROKER_SERVICE", Required: "when the read profiles are set", Description: "Broker service the scheduler logs in as with its own projected Kubernetes ServiceAccount token (DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE) to ask for the read profiles' grants. Bind it to the scheduler pod's ServiceAccount alone. `person` and `shared` are refused."},
		{Name: codegraphSetting + "BROKER_EGRESS_LABEL", Required: "no", Description: "Pod label key that grants builder Jobs access to the private-source broker."},
		{Name: codegraphSetting + "PROBE_WORKERS", Required: "when scheduling builder Jobs", Description: "Nonempty JSON array of worker names, cluster names and pinned spot compute classes used for source fetch probes."},
		{Name: codegraphSetting + "SOURCE_BUNDLE_BUCKET", Required: "when staging source bundles", Description: "Exact name of the dedicated source bucket. Never use a build output bucket."},
		{Name: codegraphSetting + "SOURCE_BUNDLE_FALLBACK", Required: "no", Description: "Comma-separated private sources to fetch through staged bundles. Unset uses the broker. Enable for a repository only after the live source-bucket deny proof and a failed broker fetch on a real worker."},
		{Name: codegraphSetting + "PRIVATE_SOURCES", Required: "no", Description: "Comma-separated normalized repositories whose reviewed grants permit the builder to use the broker."},
	},
})

type codegraphConfig struct {
	managerProject, managerLocation, managerCluster           string
	kubeconfig, managerContext                                string
	namespace, image, serviceAccount, googleAccount           string
	queue, spotClass, onDemandClass, brokerURL, brokerProfile string
	brokerEgressLabel                                         string
	gitHubReadService                                         string
	gitHubReadProfiles                                        map[string]string
	production, test                                          codegraphbases.BucketPair
	diskProfiles                                              codegraphsched.DiskProfiles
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
			"DISK_PROFILES",
			"BUILDER_GOOGLE_ACCOUNT", "QUEUE", "SPOT_CLASS", "ON_DEMAND_CLASS", "BUCKETS", "TEST_BUCKETS", "TEST_ONLY",
			"BROKER_URL", "BROKER_PROFILE", "BROKER_EGRESS_LABEL", "PROBE_WORKERS", "PRIVATE_SOURCES", "SOURCE_BUNDLE_BUCKET", "SOURCE_BUNDLE_FALLBACK",
			"GITHUB_READ_BROKER_PROFILES", "GITHUB_READ_BROKER_SERVICE",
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
		onDemandClass: require("ON_DEMAND_CLASS"), brokerURL: require("BROKER_URL"), kubeconfig: get("MANAGER_KUBECONFIG_FILE"),
		brokerProfile:     require("BROKER_PROFILE"),
		brokerEgressLabel: get("BROKER_EGRESS_LABEL"),
	}
	if config.kubeconfig == "" {
		config.managerProject = require("MANAGER_PROJECT")
		config.managerLocation = require("MANAGER_LOCATION")
		config.managerCluster = require("MANAGER_CLUSTER")
	} else {
		config.managerContext = require("MANAGER_CONTEXT")
	}
	config.production = codegraphBucketPair("BUCKETS", require("BUCKETS"), problems)
	config.test = codegraphBucketPair("TEST_BUCKETS", require("TEST_BUCKETS"), problems)
	validateCodegraphBucketPairs(config.production, config.test, problems)
	config.diskProfiles = codegraphDiskProfiles(require("DISK_PROFILES"), problems)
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
	if value := require("PROBE_WORKERS"); value != "" {
		var err error
		config.probeWorkers, err = parseCodegraphProbeWorkers(value)
		if err == nil {
			for _, worker := range config.probeWorkers {
				if worker.ComputeClass != config.spotClass {
					err = fmt.Errorf("probe worker %q must use the configured spot compute class %q", worker.Worker, config.spotClass)
					break
				}
			}
		}
		problems.invalid(codegraphSetting+"PROBE_WORKERS", err)
	}
	config.privateSources = splitCodegraphSetting(get("PRIVATE_SOURCES"))
	config.gitHubReadService = get("GITHUB_READ_BROKER_SERVICE")
	if raw := get("GITHUB_READ_BROKER_PROFILES"); raw != "" || config.gitHubReadService != "" {
		config.gitHubReadProfiles = refuseCodegraphGitHubRead(env, raw, config, problems)
	}
	config.sourceBundleBucket = get("SOURCE_BUNDLE_BUCKET")
	config.sourceBundleFallback = splitCodegraphSetting(get("SOURCE_BUNDLE_FALLBACK"))
	if config.sourceBundleBucket != "" || len(config.sourceBundleFallback) > 0 {
		problems.invalid(codegraphSetting+"SOURCE_BUNDLE_BUCKET", config.validateSourceBundleBucket())
	}
	for _, repo := range config.sourceBundleFallback {
		if !readprofiles.ValidSource(repo) || !slices.Contains(config.privateSources, repo) {
			problems.invalid(codegraphSetting+"SOURCE_BUNDLE_FALLBACK", fmt.Errorf("%sSOURCE_BUNDLE_FALLBACK must name only normalized repositories in %sPRIVATE_SOURCES", codegraphSetting, codegraphSetting))
			break
		}
	}
	return config
}

func refuseCodegraphGitHubRead(env settingValues, raw string, config codegraphConfig, problems *settingProblems) map[string]string {
	const profiles = readprofiles.Setting
	const service = codegraphSetting + "GITHUB_READ_BROKER_SERVICE"
	const sources = codegraphSetting + "PRIVATE_SOURCES"
	entries, err := readprofiles.Parse(raw)
	if raw == "" {
		problems.add(profiles, "required", fmt.Errorf("%s is required with %s: the service asks the broker for the profiles it names", profiles, service))
		return nil
	}
	if err != nil {
		problems.invalid(profiles, fmt.Errorf("%s: %w", profiles, err))
	}
	refused := err != nil
	parsed := map[string]string{}
	for _, entry := range entries {
		parsed[entry.Owner] = entry.Profile
		if err := codegraphGitHubReadProfileRefusal(entry.Profile); err != nil {
			problems.invalid(profiles, fmt.Errorf("%s: the profile of entry %d %w", profiles, entry.Position, err))
			refused = true
		} else if entry.Profile == config.brokerProfile {
			problems.invalid(profiles, fmt.Errorf("%s: the profile of entry %d must be distinct from the builder's %sBROKER_PROFILE", profiles, entry.Position, codegraphSetting))
			refused = true
		}
	}
	switch {
	case config.gitHubReadService == "":
		problems.add(service, "required", fmt.Errorf("%s is required with %s", service, profiles))
	case !cipherclient.ValidService(config.gitHubReadService) || config.gitHubReadService == "person" || config.gitHubReadService == "shared":
		problems.invalid(service, fmt.Errorf("%s must name the scheduler's own broker service", service))
	}
	for _, repo := range config.privateSources {
		if !readprofiles.ValidSource(repo) {
			problems.invalid(sources, fmt.Errorf("%s must name normalized GitHub repositories (github.com/owner/name) with %s", sources, profiles))
			break
		}
		if _, covered := parsed[readprofiles.Owner(repo)]; err == nil && !covered {
			problems.invalid(sources, fmt.Errorf("%s lists %s, whose owner no entry of %s names: the scheduler could not read it", sources, repo, profiles))
			break
		}
	}
	for _, name := range []string{"DISPATCH_AGENT_SECRETS_URL", cipher.TokenFileSetting, "DISPATCH_BROKER_URL", "DISPATCH_BROKER_PROXY_URL", "DISPATCH_BROKER_CA_FILE"} {
		if strings.TrimSpace(env.get(name)) == "" {
			problems.add(name, "required", fmt.Errorf("%s is required with %s: the scheduler logs in with its own pod identity and reads through the airlock proxy", name, profiles))
		}
	}
	if base := strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE")); base != "" && !cipherclient.TrustedBrokerURL(base) {
		problems.invalid("DISPATCH_GITHUB_API_BASE", fmt.Errorf("DISPATCH_GITHUB_API_BASE must name an https URL, or http on a loopback host, with %s", profiles))
	}
	if refused {
		return nil
	}
	return parsed
}

// codegraphGitHubReadProfileRefusal holds the read profile to the rule the deployment component
// holds Dispatch's GitHub read profiles to (refuseDispatchGitHubProfile in infra/gcp): a broker
// name, and neither a GitHub access word nor the results token's reserved name.
func codegraphGitHubReadProfileRefusal(name string) error {
	if _, err := policy.NameToSlug(name); err != nil {
		return fmt.Errorf("must be a broker profile name: %w", err)
	}
	if _, _, word := policy.WordName(name); word || name == oauthwire.AirlockResultsName {
		return errors.New("must name an unreserved broker profile")
	}
	return nil
}

type codegraphAPIConfig struct {
	production, test         codegraphbases.BucketPair
	audience, subject        string
	authorizationOnlySources map[string]int64
	diskProfiles             codegraphsched.DiskProfiles
	spotClass, onDemandClass string
}

var codegraphGoogleSubject = regexp.MustCompile(`^[1-9][0-9]*$`)

func configureCodegraphAPI(env settingValues, set roles.Set, problems *settingProblems) codegraphAPIConfig {
	if !set.Has(roles.API) {
		return codegraphAPIConfig{}
	}
	get := func(name string) string { return strings.TrimSpace(env.get(codegraphSetting + name)) }
	config := codegraphAPIConfig{
		production: codegraphBucketPair("BUCKETS", get("BUCKETS"), problems),
		test:       codegraphBucketPair("TEST_BUCKETS", get("TEST_BUCKETS"), problems),
		audience:   get("REGISTRATION_AUDIENCE"), subject: get("REGISTRATION_SUBJECT"),
		spotClass: get("SPOT_CLASS"), onDemandClass: get("ON_DEMAND_CLASS"),
		diskProfiles: codegraphDiskProfiles(get("DISK_PROFILES"), problems),
	}
	validateCodegraphBucketPairs(config.production, config.test, problems)
	if (config.audience != "" || config.subject != "") && (config.audience == "" || !codegraphGoogleSubject.MatchString(config.subject)) {
		const name = codegraphSetting + "REGISTRATION_SUBJECT"
		problems.invalid(name, fmt.Errorf("%s requires a numeric Google subject and a configured registration audience", name))
	}
	if get("DISK_PROFILES") != "" && (config.spotClass == "" || config.onDemandClass == "") {
		const name = codegraphSetting + "DISK_PROFILES"
		problems.invalid(name, fmt.Errorf("%s requires both configured compute classes", name))
	}
	if raw := get("AUTHORIZATION_ONLY_SOURCES"); raw != "" {
		const name = codegraphSetting + "AUTHORIZATION_ONLY_SOURCES"
		strictErrs, err := strictjson.UnmarshalStrict([]byte(raw), &config.authorizationOnlySources)
		if err != nil || len(strictErrs) != 0 || config.authorizationOnlySources == nil {
			problems.invalid(name, fmt.Errorf("%s must be a JSON object mapping repositories to their numeric IDs", name))
			return config
		}
		for repo, id := range config.authorizationOnlySources {
			if !readprofiles.ValidSource(repo) || id <= 0 || id > 1<<53-1 {
				problems.invalid(name, fmt.Errorf("%s requires normalized GitHub repositories and positive numeric IDs", name))
				break
			}
		}
	}
	return config
}

func codegraphBucketPair(name, raw string, problems *settingProblems) codegraphbases.BucketPair {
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

func validateCodegraphBucketPairs(production, test codegraphbases.BucketPair, problems *settingProblems) {
	if production == nil && test == nil {
		return
	}
	if err := testguard.ValidateTargets(test, test, production); err != nil {
		problems.invalid(codegraphSetting+"TEST_BUCKETS", fmt.Errorf("%sTEST_BUCKETS: %w", codegraphSetting, err))
	}
}

func codegraphDiskProfiles(raw string, problems *settingProblems) codegraphsched.DiskProfiles {
	if raw == "" {
		return codegraphsched.DiskProfiles{}
	}
	profiles, err := codegraphsched.ParseDiskProfiles(raw)
	if err != nil {
		const name = codegraphSetting + "DISK_PROFILES"
		problems.invalid(name, fmt.Errorf("%s: %w", name, err))
	}
	return profiles
}

func parseCodegraphProbeWorkers(value string) (map[string]codegraphProbeWorker, error) {
	var workers []codegraphProbeWorker
	if err := json.Unmarshal([]byte(value), &workers); err != nil {
		return nil, fmt.Errorf("read CodeGraph probe worker inventory: %w", err)
	}
	if len(workers) == 0 {
		return nil, fmt.Errorf("the CodeGraph probe worker inventory is empty")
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
