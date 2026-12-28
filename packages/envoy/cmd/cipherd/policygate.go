package main

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarboot"
	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"golang.org/x/oauth2"
)

const policyGateForm = "policy gate github-apps [--controls] [--report <file>] | policy gate github-apps --owners-only [--listing <file>] | policy gate github-apps --owners-only --listing <file> --apps"
const policyGateTermination = "/dev/termination-log"

type gateDependencies struct {
	termination string
	newGroups   func(config.GateInputs) *groups.Reader
	newKMS      func() *secrets.KMS
	convert     func(cedarconvert.Inputs) (policyrev.PolicyChange, error)
}

func runPolicyGate(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string, deps gateDependencies) int {
	flags := flag.NewFlagSet("envoy-broker policy gate github-apps", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, "broker: usage: envoy-broker "+policyGateForm) }
	controls := flags.Bool("controls", false, "run the fault controls")
	reportFile := flags.String("report", "", "write the full report to this file")
	ownersOnly := flags.Bool("owners-only", false, "check the owner table without connecting to the broker")
	listingFile := flags.String("listing", "", "check owners against agent-secrets secret list --json output")
	apps := flags.Bool("apps", false, "print the policy_store field that names every GitHub App credential of the listing")
	if len(args) < 2 || args[0] != "gate" || args[1] != "github-apps" {
		flags.Usage()
		return 2
	}
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	emptyFlag := false
	flags.Visit(func(f *flag.Flag) {
		if (f.Name == "report" || f.Name == "listing") && f.Value.String() == "" {
			emptyFlag = true
		}
	})
	if emptyFlag || (!*ownersOnly && *listingFile != "") || (*ownersOnly && (*controls || *reportFile != "")) || (*apps && *listingFile == "") {
		flags.Usage()
		return 2
	}
	if *apps {
		return runGateListedApps(stdout, stderr, *listingFile)
	}
	if *ownersOnly {
		return runGateOwnersOnly(stdout, stderr, getenv, *listingFile)
	}
	started := time.Now()
	requireReceipt := getenv("KUBERNETES_SERVICE_HOST") != ""
	// BROKER_POLICY_GATE_PERSONS: the people considered by envoy-broker policy gate github-apps.
	// group:<email> reads that Google group's members through BROKER_DIRECTORY_ACCOUNT.
	// records uses settings, stored decisions and grants, and converted policies. It is only
	// available without a directory account. The gate exits 2 if this setting is unset or invalid.

	// BROKER_POLICY_GATE_OWNERS: the path to the approved owner table used to convert GitHub Apps.
	// The table is one JSON object mapping each App credential to a person email or a
	// group:<lowercase email>, with no repeated credential names. The full gate reports an
	// unknown input and exits 3 if the table is unset, unreadable, or malformed.
	cfg, err := config.LoadGateInputs(getenv)
	var report policygate.Report
	if errors.Is(err, config.ErrGateOwnerTableUnavailable) || errors.Is(err, config.ErrGateOwnerTableInvalid) {
		report.Unknown = []string{err.Error()}
	} else if err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		return 2
	} else {
		githubBase, err := gateTestGitHubBase(cfg.Secrets.Store(), getenv)
		if err != nil {
			fmt.Fprintf(stderr, "policy gate: %v\n", err)
			return 2
		}
		githubHost, err := gateTestGitHubHost(cfg.Secrets.Store(), getenv)
		if err != nil {
			fmt.Fprintf(stderr, "policy gate: %v\n", err)
			return 2
		}
		report, err = collectPolicyGate(ctx, cfg, *controls, githubBase, githubHost, getenv, deps)
		if err != nil {
			report.Unknown = append(report.Unknown, err.Error())
		}
	}
	report.Duration = time.Since(started)
	if err := writePolicyGateReport(stdout, *reportFile, deps.termination, requireReceipt, report); err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		if errors.Is(err, errGateReportAliasesTermination) {
			return 2
		}
		return 3
	}
	return report.ExitCode()
}

func runGateOwnersOnly(stdout, stderr io.Writer, getenv func(string) string, listingFile string) int {
	owners, err := config.LoadOwnerTable(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		if listingFile != "" && errors.Is(err, config.ErrGateOwnerTableUnavailable) {
			return 3
		}
		return 2
	}
	if listingFile == "" {
		if err := cedarconvert.CheckOwnerTableValues(owners); err != nil {
			fmt.Fprintf(stderr, "policy gate: %v\n", err)
			return 2
		}
		return 0
	}
	data, err := os.ReadFile(listingFile)
	if err != nil {
		fmt.Fprintln(stderr, "policy gate: cannot read the listing file")
		return 3
	}
	var rows []struct {
		Name    string     `json:"name"`
		Type    *string    `json:"type"`
		Owner   string     `json:"owner"`
		Deleted *time.Time `json:"deleted"`
	}
	if err := json.Unmarshal(data, &rows); err != nil || rows == nil {
		fmt.Fprintln(stderr, "policy gate: listing must be a JSON array from agent-secrets secret list --json")
		return 2
	}
	sources := make(map[string]policy.Secret, len(rows))
	var duplicates []string
	hasApp := false
	for _, row := range rows {
		if row.Name == "" || row.Type == nil {
			fmt.Fprintln(stderr, "policy gate: listing rows require name and type")
			return 2
		}
		if row.Deleted != nil {
			continue
		}
		if prior, found := sources[row.Name]; found {
			if policy.ActsAsGitHubApp(prior.Type()) || policy.ActsAsGitHubApp(*row.Type) {
				duplicates = append(duplicates, row.Name)
			}
			continue
		}
		hasApp = hasApp || policy.ActsAsGitHubApp(*row.Type)
		sources[row.Name] = policy.Secret{Name: row.Name, Source: policy.TypeSource(*row.Type, row.Name), Owner: row.Owner}
	}
	if len(duplicates) != 0 {
		slices.Sort(duplicates)
		for _, name := range slices.Compact(duplicates) {
			fmt.Fprintf(stderr, "policy gate: %s: more than one active listing row\n", name)
		}
		return 3
	}
	if !hasApp {
		fmt.Fprintln(stderr, "policy gate: UNKNOWN: the listing names no GitHub App credential")
		return 3
	}
	if err := cedarconvert.CheckOwners(cedarconvert.Inputs{Sources: sources, Owners: owners}); err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		return 3
	}
	resolved := make(map[string]policygate.Owner, len(owners))
	for name, owner := range owners {
		resolved[name] = policygate.CredentialOwner(owner, sources[name].Owner)
	}
	if err := json.NewEncoder(stdout).Encode(resolved); err != nil {
		fmt.Fprintf(stderr, "policy gate: write owners: %v\n", err)
		return 3
	}
	return 0
}

// runGateListedApps prints the policy_store field of a profiles file that opts into the policy
// store, naming every GitHub App credential of an `agent-secrets secret list --json` listing, so
// that an operator copies the list and does not type it. It counts as an App what the load does
// (policy.ActsAsGitHubApp), and it refuses, by name, a row whose type is missing or is no type this
// broker knows: such a row could be an App whose tags the lister could not read, and counting it
// as no App is the blindness the conversion's own check refuses. A listing with no row shows
// nothing and is refused. The list is only what the lister may see; the conversion's own check
// decides, and names each App it finds missing.
func runGateListedApps(stdout, stderr io.Writer, listingFile string) int {
	data, err := os.ReadFile(listingFile)
	if err != nil {
		fmt.Fprintln(stderr, "policy gate: cannot read the listing file")
		return 3
	}
	var rows []struct {
		Name    string     `json:"name"`
		Type    *string    `json:"type"`
		Deleted *time.Time `json:"deleted"`
	}
	if err := json.Unmarshal(data, &rows); err != nil || rows == nil {
		fmt.Fprintln(stderr, "policy gate: listing must be a JSON array from agent-secrets secret list --json")
		return 2
	}
	var apps, untold []string
	listed := 0
	for _, row := range rows {
		if row.Deleted != nil {
			continue
		}
		listed++
		switch {
		case row.Name == "":
			fmt.Fprintln(stderr, "policy gate: listing rows require name and type")
			return 2
		case row.Type == nil:
			untold = append(untold, row.Name+" (no type)")
		case *row.Type != "" && !policy.ValidType(*row.Type):
			untold = append(untold, fmt.Sprintf("%s (type %q, which this broker does not know)", row.Name, *row.Type))
		case policy.ActsAsGitHubApp(*row.Type):
			apps = append(apps, row.Name)
		}
	}
	if listed == 0 {
		fmt.Fprintln(stderr, "policy gate: UNKNOWN: the listing names no secret, so which GitHub Apps the store holds is unknown")
		return 3
	}
	if len(untold) != 0 {
		slices.Sort(untold)
		for _, row := range untold {
			fmt.Fprintf(stderr, "policy gate: UNKNOWN: %s: whether it is a GitHub App cannot be told\n", row)
		}
		return 3
	}
	slices.Sort(apps)
	if len(apps) != len(slices.Compact(slices.Clone(apps))) {
		fmt.Fprintln(stderr, "policy gate: UNKNOWN: the listing names a GitHub App more than once")
		return 3
	}
	field, err := json.Marshal(map[string][]string{"github_apps": append([]string{}, apps...)})
	if err != nil {
		fmt.Fprintf(stderr, "policy gate: write the field: %v\n", err)
		return 3
	}
	fmt.Fprintf(stdout, "\"policy_store\": %s\n", field)
	return 0
}

var errGateReportAliasesTermination = errors.New("the full report and the termination log must be separate files")

func writePolicyGateReport(stdout io.Writer, reportFile, termination string, requireReceipt bool, report policygate.Report) error {
	line, err := report.Summary()
	if err != nil {
		return fmt.Errorf("encode the summary: %w", err)
	}
	line = append(line, '\n')
	receipt, err := report.Receipt()
	if err != nil {
		return fmt.Errorf("encode the termination receipt: %w", err)
	}
	receipt = append(receipt, '\n')
	if reportFile != "" {
		receiptPath := cmp.Or(termination, policyGateTermination)
		if filepath.Clean(reportFile) == filepath.Clean(receiptPath) {
			return errGateReportAliasesTermination
		}
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return fmt.Errorf("encode the full report: %w", err)
		}
		if err := writeGateFullReport(reportFile, receiptPath, append(data, '\n')); err != nil {
			return fmt.Errorf("write the full report: %w", err)
		}
	}
	if _, err := stdout.Write(line); err != nil {
		return fmt.Errorf("write the summary: %w", err)
	}
	if reportFile == "" {
		if err := json.NewEncoder(stdout).Encode(report); err != nil {
			return fmt.Errorf("write the full report: %w", err)
		}
	}
	if termination == "" {
		termination = policyGateTermination
		file, err := os.OpenFile(termination, os.O_WRONLY|os.O_TRUNC, 0)
		if err == nil {
			if err := writeGateTermination(file, receipt); err != nil {
				return err
			}
		} else if err := gateTerminationOpenError(err, requireReceipt); err != nil {
			return err
		}
	} else if err := os.WriteFile(termination, receipt, 0o600); err != nil {
		return fmt.Errorf("write the termination log: %w", err)
	}
	return nil
}

func writeGateFullReport(path, termination string, data []byte) (err error) {
	// Check the open file before truncating it, so a link cannot overwrite the receipt.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if receipt, err := os.Stat(termination); err == nil && os.SameFile(info, receipt) {
		return errGateReportAliasesTermination
	}
	if info.Mode().IsRegular() {
		if err := file.Truncate(0); err != nil {
			return err
		}
	}
	_, err = file.Write(data)
	return err
}

func gateTerminationOpenError(err error, required bool) error {
	// A command outside the pod contract can inherit a read-only mount from its launcher.
	if !required && (errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission)) {
		return nil
	}
	return fmt.Errorf("open the termination log: %w", err)
}

func writeGateTermination(file *os.File, receipt []byte) error {
	_, writeErr := file.Write(receipt)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write the termination log: %w", err)
	}
	return nil
}

func gateTestGitHubBase(storeName string, getenv func(string) string) (string, error) {
	const setting = "BROKER_AIRLOCK_TEST_GITHUB_API_BASE"
	raw := strings.TrimSpace(getenv(setting))
	if raw == "" {
		return "", nil
	}
	backend, err := backends.Lookup(storeName)
	if err != nil {
		return "", err
	}
	if err := refuseAirlockTestSettingsInProduction(config.Config{AirlockTestGitHubAPIBase: raw}, backend); err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback()) {
		return "", fmt.Errorf("%s must name a loopback HTTP(S) URL", setting)
	}
	return raw, nil
}

// gateTestGitHubHost reads the host the gate builds its request cases for. The broker's own
// start refuses this setting in production through the same guard (main.go, its table names
// BROKER_AIRLOCK_TEST_GITHUB_API_HOST), but the gate subcommand does not take that path, so it
// applies the guard itself, for the host alone and whether or not a base is set.
func gateTestGitHubHost(storeName string, getenv func(string) string) (string, error) {
	const setting = "BROKER_AIRLOCK_TEST_GITHUB_API_HOST"
	raw := strings.TrimSpace(getenv(setting))
	if raw == "" {
		return "", nil
	}
	backend, err := backends.Lookup(storeName)
	if err != nil {
		return "", err
	}
	if err := refuseAirlockTestSettingsInProduction(config.Config{AirlockTestGitHubAPIHost: raw}, backend); err != nil {
		return "", err
	}
	host, err := config.ParseAirlockTestHost(setting, raw)
	if err != nil {
		return "", err
	}
	return host, nil
}

func collectPolicyGate(ctx context.Context, cfg config.GateInputs, controls bool, githubBase, githubHost string, getenv func(string) string, deps gateDependencies) (policygate.Report, error) {
	profiles, err := readProfiles(cfg.ProfilesFile, cfg.Configuration.RegisteredServices)
	if err != nil {
		return policygate.Report{}, fmt.Errorf("read the profiles: %w", err)
	}
	st, err := openStore(ctx, cfg.Database)
	if err != nil {
		return policygate.Report{}, fmt.Errorf("read BROKER_DATABASE_URL: %w", err)
	}
	defer st.Close()
	evidence, err := readGateEvidence(ctx, st, cfg)
	if err != nil {
		return policygate.Report{}, fmt.Errorf("read the policy head and decision records: %w", err)
	}
	if evidence.Converted {
		// The conversion is a migration that has run: the rows it wrote are the policy now, so there is
		// no legacy side left to compare and the run reads no group and no person. Exit 0 says the run
		// found nothing wrong; ComparedNothing says it compared nothing, so a reader before a cutover
		// can tell this migration no-op from a passed comparison.
		return policygate.Report{
			Revision:            strconv.FormatInt(evidence.Conversion, 10),
			ComparedNothing:     "the database converted at revision " + strconv.FormatInt(evidence.Conversion, 10) + "; this run compared no case",
			Sources:             map[string]policygate.Count{},
			Owners:              map[string]policygate.Owner{},
			Differences:         []policygate.Difference{},
			ExpectedDifferences: []policygate.Difference{},
			Unserved:            []policygate.Case{},
			NotCompared:         []policygate.ComparisonRefusal{},
			Controls:            []policygate.ControlResult{},
			Unknown:             []string{},
		}, nil
	}
	changes, err := gateConfigurationChanges(evidence.Head, profiles, cfg.Configuration)
	if err != nil {
		return policygate.Report{ConfigurationDifferences: changes}, err
	}
	report := policygate.Report{Revision: evidence.Head.RevisionString(), ConfigurationDifferences: changes}
	opened, err := openGateSecrets(ctx, cfg, getenv)
	if err != nil {
		return report, fmt.Errorf("open the secret store: %w", err)
	}
	if opened.Close != nil {
		defer opened.Close()
	}

	groupCtx, stopGroups := context.WithCancel(ctx)
	defer stopGroups()
	var directory *groups.Reader
	var groupSource record.Directory
	if cfg.DirectoryAccount != "" {
		newReader := deps.newGroups
		if newReader == nil {
			newReader = func(cfg config.GateInputs) *groups.Reader {
				return newGateGroups(cfg, "", &secrets.OwnGoogleCredential{})
			}
		}
		directory = newReader(cfg)
		directory.Start(groupCtx)
		groupSource = directory
	}
	loader := policy.Loader{Configuration: cfg.Configuration, Store: opened.Store, Profiles: profiles, Groups: groupSource,
		Rosters: podperson.RosterGroups(cfg.PersonRosterGroups)}
	raw, err := loader.Load(ctx)
	if err != nil {
		return report, fmt.Errorf("read the secret listing: %w", err)
	}
	applied := loader.ApplyProfiles(raw)
	sources, unserved := raw.GitHubAppConversionSources(cfg.Configuration.Prefix, applied)
	conversion := cedarconvert.Inputs{
		Set: applied, Profiles: profiles, Sources: sources, Owners: cfg.Owners, Unserved: unserved,
		Legacy: cfg.Legacy, APIAccounts: cfg.APIAccounts,
	}
	if err := cedarconvert.CheckOwners(conversion); err != nil {
		var owners *cedarconvert.InvalidOwnersError
		if errors.As(err, &owners) {
			report.RejectOwners(owners.Problems)
			return report, nil
		}
		return report, err
	}
	kms := deps.newKMS
	if kms == nil {
		kms = newKMS
	}
	github := newGitHubApp(config.Config{KMSAppSecrets: cfg.KMSAppSecrets, AirlockTestGitHubAPIBase: githubBase}, nil, kms())
	apps, err := preReadGateApps(ctx, sources, unserved, opened.Store, github)
	if err != nil {
		return report, err
	}
	conversion.AppIDs = apps.ids
	stored := len(raw.Secrets)
	for name := range unserved {
		if _, seen := raw.Secrets[name]; !seen {
			stored++
		}
	}
	served := apps.served
	in := policygate.Inputs{
		Inputs:             conversion,
		OtherSources:       raw.OtherSecretTypes(cfg.Configuration.Prefix),
		JudgeEnabled:       cfg.JudgeEnabled,
		RequestHost:        githubHost,
		RegisteredServices: cfg.Configuration.RegisteredServices,
		GitHubAppFieldOff:  cfg.Configuration.GitHubAppFieldOff,
		Revision:           evidence.Head.Revision, Groups: groupSource, Principals: evidence.Principals,
		RosterGroups: loader.Rosters,
		SourcesCount: map[string]policygate.Count{"request decisions": evidence.Decisions, "live grants": evidence.Grants,
			"stored credentials": policygate.Count(stored), "moved credentials": policygate.Count(len(sources))},
		Convert:     deps.convert,
		Served:      func(credential string) bool { return served[credential] },
		NotCompared: apps.notCompared,
	}
	if stored == 0 {
		in.Unknown = append(in.Unknown, "secret listing returned no credentials")
	}
	in.Persons, in.PersonGroup, err = gatePersons(ctx, cfg.Persons, directory, evidence.Persons)
	if err != nil {
		in.Unknown = append(in.Unknown, err.Error())
	}
	in.SourcesCount["persons"] = policygate.Count(len(in.Persons))
	if cfg.ProjectAccessURL != "" {
		tokenFile := strings.TrimSpace(getenv("BROKER_PROJECT_ACCESS_TOKEN_FILE"))
		if tokenFile == "" {
			return report, errors.New("project access needs BROKER_PROJECT_ACCESS_TOKEN_FILE")
		}
		in.Projects = gateProjectReader(projectAccessClient(cfg.ProjectAccessURL, tokenFile, 0))
	}
	var tokens policygate.Tokens
	in.Repositories = cedarboot.RepositoryReader(github, raw.Secrets, apps.values, &tokens)
	report, err = policygate.Run(ctx, in, controls)
	slices.Sort(tokens.Failures)
	report.Tokens = tokens
	report.ConfigurationDifferences = changes
	return report, err
}

func openGateSecrets(ctx context.Context, cfg config.GateInputs, getenv func(string) string) (secretstore.Opened, error) {
	settings, err := cfg.StoreOpenConfig(getenv)
	if err != nil {
		return secretstore.Opened{}, err
	}
	backend, err := backends.Lookup(settings.Store())
	if err != nil {
		return secretstore.Opened{}, err
	}
	// A backend that needs shared write accounting cannot make a read-only observation here.
	return backend.OpenStore(ctx, settings, secretstore.OpenEnv{Log: slog.Default(), Now: time.Now})
}

func newGateGroups(cfg config.GateInputs, iamURL string, own oauth2.TokenSource) *groups.Reader {
	return newGroupReader(config.Config{DirectoryURL: cfg.DirectoryURL, DirectoryAccount: cfg.DirectoryAccount}, iamURL, own)
}

func gatePersons(ctx context.Context, mode string, reader *groups.Reader, recorded []string) ([]string, string, error) {
	if mode == "records" {
		return recorded, "", nil
	}
	group := strings.TrimPrefix(mode, record.GroupPrefix)
	if reader == nil {
		return nil, group, fmt.Errorf("persons group %s: no directory account", group)
	}
	reader.Want([]string{group})
	reader.WaitReads(ctx)
	people, fresh := reader.Members(group)
	if !fresh || len(people) == 0 {
		return nil, group, fmt.Errorf("persons group %s: no members read", group)
	}
	return people, group, nil
}

func gateConfigurationChanges(head policyrev.Head, profiles policy.Profiles, cfg policy.Configuration) ([]string, error) {
	if head.Revision == 0 {
		return nil, nil
	}
	generation := profiles.Generation()
	if generation < head.ProfileGeneration {
		return nil, fmt.Errorf("profiles generation %d is lower than the policy head's generation %d", generation, head.ProfileGeneration)
	}
	_, digest, err := cfg.DescriptorOf(head.DescriptorVersion)
	if err != nil {
		return nil, err
	}
	var changes []string
	if digest != head.ConfigurationDigest {
		var snapshot struct {
			Descriptor struct {
				Version int                       `json:"descriptor_version"`
				Inputs  map[string]jsontext.Value `json:"inputs"`
			} `json:"descriptor"`
		}
		if err := json.Unmarshal(head.Snapshot, &snapshot); err != nil || snapshot.Descriptor.Version != head.DescriptorVersion || snapshot.Descriptor.Inputs == nil {
			return nil, errors.New("configuration_digest differs and the policy head has no readable descriptor")
		}
		for name, value := range snapshot.Descriptor.Inputs {
			if err := value.Canonicalize(); err != nil {
				return nil, fmt.Errorf("canonicalize the policy head's %s", name)
			}
			snapshot.Descriptor.Inputs[name] = value
		}
		inputs, err := cfg.Inputs(head.DescriptorVersion)
		if err != nil {
			return nil, err
		}
		changes = configurationChanges(configDescriptor{version: head.DescriptorVersion, inputs: snapshot.Descriptor.Inputs},
			configDescriptor{version: head.DescriptorVersion, inputs: inputs})
		if len(changes) == 0 {
			return nil, errors.New("configuration_digest differs but no descriptor inputs differ")
		}
	}
	if !head.Admits(generation, profiles.FileDigest(), digest) {
		if profiles.FileDigest() != head.ProfileFileDigest {
			changes = append(changes, "profile_file_digest")
		}
		return changes, errors.New("profiles or configuration do not match the committed policy head")
	}
	return changes, nil
}

// gateEvidence is what the database records of the decisions this gate must not change. The read
// is cedarboot's, which the broker's own boot runs at activation, so neither side of the
// comparison can read evidence the other does not.
type gateEvidence = cedarboot.Evidence

func readGateEvidence(ctx context.Context, st *store.Store, cfg config.GateInputs) (gateEvidence, error) {
	return cedarboot.ReadEvidence(ctx, st, cfg)
}

type gateAppValues struct {
	values      map[string]string
	ids         map[string]string
	served      map[string]bool
	notCompared map[string]string
}

func preReadGateApps(ctx context.Context, sources map[string]policy.Secret, unserved map[string]string, reader secretstore.Reader, github secrets.GitHubApp) (gateAppValues, error) {
	apps := gateAppValues{values: make(map[string]string), ids: make(map[string]string), served: make(map[string]bool)}
	for name, entry := range sources {
		if unserved[name] != "" {
			continue
		}
		kind, source, _, _ := policy.ParseTypeSource(entry.Source)
		value, err := reader.Read(ctx, source, secretstore.ReadOptions{})
		if errors.Is(err, secretstore.ErrValueNotText) {
			unserved[name] = policy.ReasonValueMalformed
			continue
		}
		if err != nil {
			return gateAppValues{}, fmt.Errorf("read the value of %s: %w", name, err)
		}
		value, _ = policy.TrimLineEnding(value)
		parsed, err := secrets.ParseValue(kind, value)
		appID := cmp.Or(parsed.GitHubApp.AppID, parsed.GitHubAppKMS.AppID)
		if err != nil || appID == "" {
			unserved[name] = policy.ReasonValueMalformed
			continue
		}
		// A binding refusal limits what the gate can compare, not what the conversion must preserve.
		apps.ids[name] = appID
		var refusal string
		err = github.CheckValue(ctx, name, kind, value)
		switch {
		case err == nil:
			apps.served[name] = true
			apps.values[name] = value
			continue
		case errors.Is(err, secrets.ErrMintNotBound):
			refusal = "value-not-bound"
		case errors.Is(err, secrets.ErrMintStoredValue):
			refusal = "stored-value"
		default:
			return gateAppValues{}, fmt.Errorf("check the value of %s: %w", name, err)
		}
		if apps.notCompared == nil {
			apps.notCompared = make(map[string]string)
		}
		apps.notCompared[name] = refusal
	}
	return apps, nil
}

func gateProjectReader(access *projectaccess.Client) func(context.Context, policy.Requester, []string) (policy.Requester, error) {
	return func(ctx context.Context, r policy.Requester, projects []string) (policy.Requester, error) {
		if r.Operator != "" && !r.Restricted {
			restricted, err := projectaccess.Restricted(ctx, access, r.Operator)
			if err != nil {
				return r, err
			}
			r.Restricted = restricted
		}
		keys := slices.Concat(projects, r.Named)
		slices.Sort(keys)
		keys = slices.Compact(keys)
		if len(keys) == 0 {
			return r, nil
		}
		answers, err := access.States(ctx, keys)
		if err != nil {
			return r, err
		}
		r.ProjectStates = make(map[string]policy.ProjectState, len(keys))
		r.Projects = nil
		for _, key := range keys {
			answer, found := answers[key]
			switch {
			case !found || answer.Missing:
				r.ProjectStates[key] = policy.ProjectMissing
			case answer.Public():
				r.ProjectStates[key] = policy.ProjectPublic
			case answer.Private():
				r.ProjectStates[key] = policy.ProjectPrivate
				if r.Operator == "" || !slices.Contains(r.Named, key) {
					continue
				}
				if err := projectaccess.Visible(ctx, access, r.Operator, []string{key}); err == nil {
					r.Projects = append(r.Projects, key)
				} else if !errors.Is(err, projectaccess.ErrNotVisible) {
					return r, err
				}
			default:
				return r, fmt.Errorf("%w: %s", projectaccess.ErrUnknownVisibility, key)
			}
		}
		return r, nil
	}
}
