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
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"golang.org/x/oauth2"
)

const policyGateForm = "policy gate github-apps [--controls] [--report <file> | --numbered] | policy gate github-apps --owners-only [--listing <file>] | policy gate github-apps --read-log <file>"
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
	numbered := flags.Bool("numbered", false, "print the full report as numbered lines that --read-log reads back from a log")
	readLog := flags.String("read-log", "", "print the full report that a run with --numbered left in this log, if the log holds all of it")
	ownersOnly := flags.Bool("owners-only", false, "check the owner table without connecting to the broker")
	listingFile := flags.String("listing", "", "check owners against agent-secrets secret list --json output")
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
		if (f.Name == "report" || f.Name == "listing" || f.Name == "read-log") && f.Value.String() == "" {
			emptyFlag = true
		}
	})
	if emptyFlag || (!*ownersOnly && *listingFile != "") || (*ownersOnly && (*controls || *reportFile != "" || *numbered)) ||
		(*numbered && *reportFile != "") || (*readLog != "" && flags.NFlag() != 1) {
		flags.Usage()
		return 2
	}
	if *readLog != "" {
		return readPolicyGateLog(stdout, stderr, *readLog)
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
	if err := writePolicyGateReport(stdout, *reportFile, *numbered, deps.termination, requireReceipt, report); err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		if errors.Is(err, errGateReportAliasesTermination) {
			return 2
		}
		return 3
	}
	return report.ExitCode()
}

// readPolicyGateLog prints the report that a run with --numbered left in a log. It exits 0 only for a
// whole report, whatever that report says: its verdict is its own exit_code, in the summary line.
func readPolicyGateLog(stdout, stderr io.Writer, name string) int {
	log, err := os.Open(name)
	if err != nil {
		fmt.Fprintln(stderr, "policy gate: cannot read the log file")
		return 3
	}
	defer log.Close()
	report, err := policygate.ReadReportLines(log)
	if err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		return 3
	}
	if _, err := stdout.Write(report); err != nil {
		fmt.Fprintf(stderr, "policy gate: write the full report: %v\n", err)
		return 3
	}
	return 0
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

var errGateReportAliasesTermination = errors.New("the full report and the termination log must be separate files")

func writePolicyGateReport(stdout io.Writer, reportFile string, numbered bool, termination string, requireReceipt bool, report policygate.Report) error {
	report = report.Printed()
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
		full, err := json.Marshal(report)
		if err != nil {
			return fmt.Errorf("encode the full report: %w", err)
		}
		full = append(full, '\n')
		if numbered {
			err = policygate.WriteReportLines(stdout, full)
		} else {
			_, err = stdout.Write(full)
		}
		if err != nil {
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
	changes, err := gateConfigurationChanges(evidence.head, profiles, cfg.Configuration)
	if err != nil {
		return policygate.Report{ConfigurationDifferences: changes}, err
	}
	report := policygate.Report{Revision: evidence.head.RevisionString(), ConfigurationDifferences: changes}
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
		Revision:           evidence.head.Revision, Groups: groupSource, Principals: evidence.principals,
		RosterGroups: loader.Rosters,
		HeldGrants:   evidence.held,
		SourcePrefix: cfg.Configuration.SourcePrefix, SecondSourcePrefix: cfg.Configuration.SecondSourcePrefix,
		SourcesCount: map[string]policygate.Count{"request decisions": evidence.decisions,
			"stored credentials": policygate.Count(stored), "moved credentials": policygate.Count(len(sources))},
		Convert:     deps.convert,
		Served:      func(credential string) bool { return served[credential] },
		NotCompared: apps.notCompared,
	}
	if evidence.heldUnread {
		in.Unknown = append(in.Unknown, "the names of each live grant")
	}
	if stored == 0 {
		in.Unknown = append(in.Unknown, "secret listing returned no credentials")
	}
	in.Persons, in.PersonGroup, err = gatePersons(ctx, cfg.Persons, directory, evidence.persons)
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
	var sampling policygate.Sampling
	in.Repositories = gateRepositoryReader(github, raw.Secrets, apps.values, &tokens, &sampling)
	report, err = policygate.Run(ctx, in, controls)
	slices.Sort(tokens.Failures)
	report.Tokens, report.Sampling = tokens, sampling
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

type gateEvidence struct {
	head       policyrev.Head
	decisions  policygate.Count
	principals []policy.Requester
	persons    []string
	held       []policygate.HeldGrant
	heldUnread bool // Whether the names of some live grant were not read.
}

// gateRequester is who the session of an enrollment acts as.
func gateRequester(cfg config.GateInputs, kind, holder, person, subject, launcherSubject, launcherService string) policy.Requester {
	r := policy.Requester{Holder: cmp.Or(holder, subject, launcherSubject, person), Operator: record.CanonicalLogin(person)}
	r.Person = kind == "session" && r.Operator != "" && launcherSubject == ""
	if subject != "" && launcherService != "" {
		switch kind {
		case "pod":
			r.Service, _ = enroll.PodService(cfg.ServicesByAccount, cfg.ServiceEnrollers, launcherService, subject)
		case "session":
			if cfg.ServiceBindings.MachineService(subject) == launcherService {
				r.Service = launcherService
			}
		}
	}
	return r
}

// readHeldGrants reads the names of each live grant, in the order a release reads them, and answers those
// that name a GitHub App and how many live grants it read. The type comes from the source that the
// request recorded, so that a name which is served no more is not missed.
func readHeldGrants(ctx context.Context, tx pgx.Tx, cfg config.GateInputs, live string) ([]policygate.HeldGrant, policygate.Count, error) {
	rows, err := tx.Query(ctx, `select g.id::text, e.kind, coalesce(e.owner,''), coalesce(e.operator,''), coalesce(e.subject,''), coalesce(c.subject,''), coalesce(c.service,''),
			e.projects, array(select w.name from withheld_secrets w where w.enrollment_id = e.id order by w.name),
			coalesce(s.name,''), coalesce(s.source,''), coalesce(s.decision,''), coalesce(s.airlock_digest,''), s.airlock_kind, coalesce(s.github_app_field,false), s.github_app_read_only,
			coalesce(s.target_account,''), s.target_repositories, coalesce(r.decided_by,''), r.lifetime_seconds
		from grants g join requests r on r.id = g.request_id join enrollments e on e.id = g.enrollment_id join launcher_credentials c on c.id = e.launcher_credential_id
		left join request_secrets s on s.request_id = g.request_id and s.decision <> 'deny'
		where `+live+` order by g.id, s.name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var held []policygate.HeldGrant
	var read policygate.Count
	last, started := "", ""
	for rows.Next() {
		var id, kind, holder, person, subject, launcherSubject, launcherService string
		var projects, withheld []string
		var name requests.HeldName
		if err := rows.Scan(&id, &kind, &holder, &person, &subject, &launcherSubject, &launcherService, &projects, &withheld,
			&name.Name, &name.Source, &name.Decision, &name.ProfileDigest, &name.Kind, &name.GitHubAppField, &name.GitHubAppReadOnly,
			&name.Target.Account, &name.Target.Repositories, &name.DecidedBy, &name.Lifetime); err != nil {
			return nil, 0, err
		}
		if id != last {
			last = id
			read++
		}
		source := policy.Secret{Source: name.Source}
		if !policy.ActsAsGitHubApp(source.Type()) {
			continue
		}
		if id != started {
			started = id
			r := gateRequester(cfg, kind, holder, person, subject, launcherSubject, launcherService)
			r.Named, r.Withheld = projects, withheld
			held = append(held, policygate.HeldGrant{Requester: r})
		}
		grant := &held[len(held)-1]
		grant.Names = append(grant.Names, name)
	}
	return held, read, rows.Err()
}

func readGateEvidence(ctx context.Context, st *store.Store, cfg config.GateInputs) (gateEvidence, error) {
	var found gateEvidence
	err := pgx.BeginTxFunc(ctx, st.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var hasHead bool
		if err := tx.QueryRow(ctx, `select to_regclass('policy_head') is not null`).Scan(&hasHead); err != nil {
			return err
		}
		if hasHead {
			var err error
			found.head, err = store.ReadPolicyHead(ctx, tx)
			if err != nil {
				return err
			}
		}
		const live = `g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
			and exists (select 1 from enrollments e where e.id = g.enrollment_id and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at))`
		var grants policygate.Count
		if err := tx.QueryRow(ctx, `select (select count(*) from request_secrets), (select count(*) from grants g where `+live+`)`).Scan(&found.decisions, &grants); err != nil {
			return err
		}
		held, read, err := readHeldGrants(ctx, tx, cfg, live)
		if err != nil {
			return err
		}
		found.held, found.heldUnread = held, read != grants
		rows, err := tx.Query(ctx, `with recorded as (
			select r.id as request_id, r.enrollment_id from requests r where exists (select 1 from request_secrets s where s.request_id = r.id)
			union select g.request_id, g.enrollment_id from grants g where `+live+`
		) select distinct e.kind, coalesce(e.owner,''), coalesce(e.operator,''), coalesce(e.subject,''), coalesce(c.subject,''), coalesce(c.service,''),
			e.projects, array(select w.name from withheld_secrets w where w.enrollment_id = e.id order by w.name),
			coalesce(a.detail->>'person',''), coalesce(a.detail->>'service','')
		  from recorded r join enrollments e on e.id = r.enrollment_id join launcher_credentials c on c.id = e.launcher_credential_id
		  left join audit a on a.request_id = r.request_id and a.kind = 'request.created'
		  order by 1, 2, 3, 4, 5, 6, 7, 8, 9, 10`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind, holder, person, subject, launcherSubject, launcherService, decisionPerson, decisionService string
			var r policy.Requester
			if err := rows.Scan(&kind, &holder, &person, &subject, &launcherSubject, &launcherService, &r.Named, &r.Withheld, &decisionPerson, &decisionService); err != nil {
				return err
			}
			named, withheld := r.Named, r.Withheld
			r = gateRequester(cfg, kind, holder, person, subject, launcherSubject, launcherService)
			r.Named, r.Withheld = named, withheld
			if r.Operator != "" {
				found.persons = append(found.persons, r.Operator)
			}
			found.principals = append(found.principals, r)
			if decisionPerson != "" || decisionService != "" {
				r.Operator, r.Service = record.CanonicalLogin(decisionPerson), decisionService
				r.Person = r.Person && r.Operator != ""
				if r.Operator != "" {
					found.persons = append(found.persons, r.Operator)
				}
				found.principals = append(found.principals, r)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		people, err := tx.Query(ctx, `select allowed_approver from requests where allowed_approver is not null
			union select decided_by from requests where decided_by is not null
			union select g.approver from grants g where g.approver is not null and `+live)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(people, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, name := range names {
			if name = record.CanonicalLogin(name); policy.ValidPersonOwner(name) {
				found.persons = append(found.persons, name)
			}
		}
		slices.Sort(found.persons)
		found.persons = slices.Compact(found.persons)
		return nil
	})
	return found, err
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

// gateProjectError is why a project fact could not be read, in fixed words: the gate prints it, and what the
// project directory answers can quote a person's login.
func gateProjectError(what string, err error) error {
	reason := "the answer cannot be read"
	switch {
	case errors.Is(err, projectaccess.ErrUnknownMemberKind), errors.Is(err, projectaccess.ErrUnknownVisibility):
		reason = "the answer is one this broker does not know"
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		reason = "the broker's own account was refused"
	case projectaccess.Unanswered(err), errors.Is(err, context.Canceled):
		reason = "there was no answer"
	}
	return fmt.Errorf("%s: %s", what, reason)
}

func gateProjectReader(access *projectaccess.Client) func(context.Context, policy.Requester, []string) (policy.Requester, error) {
	return func(ctx context.Context, r policy.Requester, projects []string) (policy.Requester, error) {
		if r.Operator != "" && !r.Restricted {
			restricted, err := projectaccess.Restricted(ctx, access, r.Operator)
			if err != nil {
				return r, gateProjectError("whether a person is a restricted member", err)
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
			return r, gateProjectError("the state of the projects", err)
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
					return r, gateProjectError("whether a person sees a private project", err)
				}
			default:
				return r, gateProjectError("the state of the projects", projectaccess.ErrUnknownVisibility)
			}
		}
		return r, nil
	}
}

func gateRepositoryReader(github secrets.GitHubApp, sources map[string]policy.Secret, values map[string]string, tokens *policygate.Tokens, sampling *policygate.Sampling) func(context.Context, string, string) (policygate.RepositorySample, error) {
	type lookup struct{ credential, owner string }
	type sample struct {
		value policygate.RepositorySample
		err   error
	}
	held := make(map[lookup]sample)
	return func(ctx context.Context, credential, owner string) (policygate.RepositorySample, error) {
		key := lookup{credential, owner}
		if s, ok := held[key]; ok {
			return s.value, s.err
		}
		sampling.Asked++
		source, ok := sources[credential]
		if !ok {
			err := fmt.Errorf("no GitHub App credential named %s", credential)
			held[key] = sample{err: err}
			return policygate.RepositorySample{}, err
		}
		app := github
		app.ObserveInstallationRequest = func(_ int64, outcome secrets.InstallationRequest) {
			tokens.Attempted++
			switch outcome {
			case secrets.InstallationIssued:
				tokens.Minted++
			case secrets.InstallationUncertain:
				tokens.Uncertain++
			}
		}
		app.ObserveInstallationCleanup = func(id int64, err error) {
			if err != nil {
				tokens.Failures = append(tokens.Failures, fmt.Sprintf("%s: installation %d (%s): %v", credential, id, owner, err))
				return
			}
			tokens.Revoked++
		}
		listing, err := sampleGateRepositories(ctx, app, source, values[credential], owner)
		held[key] = sample{listing, err}
		if err == nil {
			sampling.Read++
			sampling.Repositories += len(listing.Names)
			sampling.Held += listing.Total
		}
		return listing, err
	}
}

func sampleGateRepositories(ctx context.Context, github secrets.GitHubApp, source policy.Secret, value, owner string) (policygate.RepositorySample, error) {
	kind := source.Type()
	req := secrets.MintRequest{Name: source.Name, Source: source.Name, Type: kind, Value: value,
		GitHub: &secrets.GitHubScope{Accounts: []string{owner}, Permissions: map[string]string{githubname.MetadataPermission: "read"}, Value: githubname.ValueToken}}
	mint := github.Mint
	if kind == policy.TypeGitHubAppKMS {
		mint = github.MintKMS
	}
	got, err := mint(ctx, req)
	if err != nil {
		return policygate.RepositorySample{}, err
	}
	var installationID int64
	for _, scope := range got.Scopes {
		installationID = scope.InstallationID
		break
	}
	defer github.RevokeInstallationToken(ctx, kind, installationID, got.Value)
	base := cmp.Or(strings.TrimRight(github.Base, "/"), "https://"+githubname.APIHost)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 15 * time.Second}
	if github.HTTP != nil {
		client.Transport = github.HTTP.Transport
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/installation/repositories?per_page=2", nil)
	if err != nil {
		return policygate.RepositorySample{}, errors.New("build the GitHub repository listing request")
	}
	r.Header.Set("Authorization", "Bearer "+got.Value)
	r.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(r)
	if err != nil {
		return policygate.RepositorySample{}, fmt.Errorf("GitHub repository listing: %s", secrets.TransportFailure(ctx, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return policygate.RepositorySample{}, fmt.Errorf("GitHub repository listing answered %d", resp.StatusCode)
	}
	var body struct {
		Total        *int `json:"total_count"`
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil || body.Total == nil || *body.Total < 0 || body.Repositories == nil {
		return policygate.RepositorySample{}, errors.New("GitHub returned no readable repository listing with a total count")
	}
	names := make([]string, 0, len(body.Repositories))
	for _, repo := range body.Repositories {
		account, name, ok := githubname.SplitEntry(repo.FullName)
		if !ok || !strings.EqualFold(account, owner) || !githubname.ValidRepositoryName(name) {
			return policygate.RepositorySample{}, errors.New("GitHub returned a repository outside the installation account")
		}
		names = append(names, strings.ToLower(repo.FullName))
	}
	return policygate.RepositorySample{Names: names, Total: *body.Total}, nil
}
