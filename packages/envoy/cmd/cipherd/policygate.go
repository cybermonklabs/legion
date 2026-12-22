package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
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
)

// BROKER_POLICY_GATE_PERSONS: where the GitHub App equivalence gate reads people.
// Use directory (the default), group:<email>, or records without a directory account.
// The gate's --persons flag overrides this setting.
const policyGateForm = "policy gate github-apps [--controls] [--persons directory|group:<email>|records] [--report <file>]"
const policyGateTermination = "/dev/termination-log"

type gateDependencies struct {
	termination string
	newGroups   func(config.GateInputs) *groups.Reader
	convert     func(cedarconvert.Inputs) (policyrev.PolicyChange, error)
}

func runPolicyGate(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string, deps gateDependencies) int {
	flags := flag.NewFlagSet("envoy-broker policy gate github-apps", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, "broker: usage: envoy-broker "+policyGateForm) }
	controls := flags.Bool("controls", false, "run the fault controls")
	persons := flags.String("persons", "", "select the source of persons")
	reportFile := flags.String("report", "", "write the full report to this file")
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
		if (f.Name == "persons" || f.Name == "report") && f.Value.String() == "" {
			emptyFlag = true
		}
	})
	if emptyFlag {
		flags.Usage()
		return 2
	}
	cfg, err := config.LoadGateInputs(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		return 2
	}
	cfg.Persons = cmp.Or(*persons, cfg.Persons)
	if err := config.ValidateGatePersons(cfg.Persons, cfg.DirectoryAccount); err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		return 2
	}
	started := time.Now()
	report, err := collectPolicyGate(ctx, cfg, *controls, getenv, deps)
	if err != nil {
		report.Unknown = append(report.Unknown, err.Error())
		report.AllowUnknown = false
	}
	report.Duration = time.Since(started)
	if err := writePolicyGateReport(stdout, *reportFile, deps.termination, report); err != nil {
		fmt.Fprintf(stderr, "policy gate: %v\n", err)
		return 3
	}
	return report.ExitCode()
}

func writePolicyGateReport(stdout io.Writer, reportFile, termination string, report policygate.Report) error {
	line, err := report.Summary()
	if err != nil {
		return fmt.Errorf("encode the summary: %w", err)
	}
	line = append(bytes.TrimRight(line, "\n"), '\n')
	if _, err := stdout.Write(line); err != nil {
		return fmt.Errorf("write the summary: %w", err)
	}
	if termination == "" {
		termination = policyGateTermination
		// A local invocation may inherit a /dev controlled by a different user or container.
		file, err := os.OpenFile(termination, os.O_WRONLY|os.O_TRUNC, 0)
		if err == nil {
			if err := writeGateTermination(file, line); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("open the termination log: %w", err)
		}
	} else if err := os.WriteFile(termination, line, 0o600); err != nil {
		return fmt.Errorf("write the termination log: %w", err)
	}
	if reportFile == "" {
		return json.NewEncoder(stdout).Encode(report)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the full report: %w", err)
	}
	if err := os.WriteFile(reportFile, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write the full report: %w", err)
	}
	return nil
}

func writeGateTermination(file *os.File, line []byte) error {
	_, writeErr := file.Write(line)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write the termination log: %w", err)
	}
	return nil
}

func collectPolicyGate(ctx context.Context, cfg config.GateInputs, controls bool, getenv func(string) string, deps gateDependencies) (policygate.Report, error) {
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
	report := policygate.Report{ConfigurationDifferences: changes}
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
			newReader = newGateGroups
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
	github := newGitHubApp(config.Config{KMSAppSecrets: cfg.KMSAppSecrets}, nil, newKMS())
	values, served, err := preReadGateApps(ctx, raw, opened.Store, github)
	if err != nil {
		return report, err
	}
	applied := loader.ApplyProfiles(raw)
	eligible := make(map[string]bool, len(served))
	for _, entry := range applied.Secrets {
		if entry.Profile != nil && policy.ActsAsGitHubApp(entry.Type()) && served[entry.Profile.Source] {
			eligible[entry.Profile.Source] = true
		}
	}
	in := policygate.Inputs{
		Inputs: cedarconvert.Inputs{Set: applied, Profiles: profiles, Sources: raw.Secrets, Values: values,
			Legacy: cfg.Legacy, APIAccounts: cfg.APIAccounts},
		GitHubAppFieldOff: cfg.Configuration.GitHubAppFieldOff,
		Revision:          evidence.head.Revision, Groups: groupSource, Principals: evidence.principals,
		RosterGroups: loader.Rosters,
		SourcesCount: map[string]policygate.Count{"request decisions": evidence.decisions, "live grants": evidence.grants,
			"stored credentials": policygate.Count(len(raw.Secrets)), "moved credentials": policygate.Count(len(values))},
		AllowUnknown: evidence.decisions == 0 && evidence.grants == 0,
		Convert:      deps.convert,
		Served:       func(credential string) bool { return eligible[credential] },
	}
	if len(raw.Secrets) == 0 {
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
	in.Repositories = gateRepositoryReader(github, raw.Secrets, values)
	report, err = policygate.Run(ctx, in, controls)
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

func newGateGroups(cfg config.GateInputs) *groups.Reader {
	reader := newGroupReader(config.Config{DirectoryURL: cfg.DirectoryURL, DirectoryAccount: cfg.DirectoryAccount}, "", &secrets.OwnGoogleCredential{})
	reader.Domain = cfg.SignInDomain
	reader.PersonsSource = groups.NewTokenSource(groups.TokenOptions{Account: cfg.DirectoryAccount, Scopes: []string{groups.PersonsScope}, Default: &secrets.OwnGoogleCredential{}})
	return reader
}

func gatePersons(ctx context.Context, mode string, reader *groups.Reader, recorded []string) ([]string, string, error) {
	if mode == "records" {
		return recorded, "", nil
	}
	if mode == "directory" {
		if reader == nil {
			return nil, "", errors.New("directory persons: no directory account")
		}
		people, err := reader.Persons(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("directory persons: %w", err)
		}
		if len(people) == 0 {
			return nil, "", errors.New("directory persons: no users returned")
		}
		return people, "", nil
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
	head              policyrev.Head
	decisions, grants policygate.Count
	principals        []policy.Requester
	persons           []string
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
		if err := tx.QueryRow(ctx, `select (select count(*) from request_secrets), (select count(*) from grants g where `+live+`)`).Scan(&found.decisions, &found.grants); err != nil {
			return err
		}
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
			r.Holder = cmp.Or(holder, subject, launcherSubject, person)
			r.Operator = record.CanonicalLogin(person)
			r.Person = kind == "session" && r.Operator != "" && launcherSubject == ""
			if kind == "pod" && subject != "" {
				r.Service, _ = enroll.PodService(cfg.ServicesByAccount, cfg.ServiceEnrollers, launcherService, subject)
			}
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

func preReadGateApps(ctx context.Context, raw *policy.Set, reader secretstore.Reader, github secrets.GitHubApp) (map[string]string, map[string]bool, error) {
	values := make(map[string]string)
	served := make(map[string]bool)
	for name, entry := range raw.Secrets {
		kind, source, _, _ := policy.ParseTypeSource(entry.Source)
		if !policy.ActsAsGitHubApp(kind) {
			continue
		}
		value, err := reader.Read(ctx, source, secretstore.ReadOptions{})
		if err != nil {
			return nil, nil, fmt.Errorf("read the value of %s: %w", name, err)
		}
		value, _ = policy.TrimLineEnding(value)
		if _, err := secrets.ParseValue(kind, value); err != nil {
			return nil, nil, fmt.Errorf("decode the value of %s: %w", name, err)
		}
		values[name] = value
		err = github.CheckValue(ctx, name, kind, value)
		switch {
		case err == nil:
			served[name] = true
		case errors.Is(err, secrets.ErrMintNotBound), errors.Is(err, secrets.ErrMintStoredValue):
		default:
			return nil, nil, fmt.Errorf("check the value of %s: %w", name, err)
		}
	}
	return values, served, nil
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

func gateRepositoryReader(github secrets.GitHubApp, sources map[string]policy.Secret, values map[string]string) func(context.Context, string, string) ([]string, error) {
	type lookup struct{ credential, owner string }
	type sample struct {
		names []string
		err   error
	}
	held := make(map[lookup]sample)
	return func(ctx context.Context, credential, owner string) ([]string, error) {
		key := lookup{credential, owner}
		if s, ok := held[key]; ok {
			return s.names, s.err
		}
		source, ok := sources[credential]
		if !ok {
			return nil, fmt.Errorf("no GitHub App credential named %s", credential)
		}
		names, err := sampleGateRepositories(ctx, github, source, values[credential], owner)
		held[key] = sample{names, err}
		return names, err
	}
}

func sampleGateRepositories(ctx context.Context, github secrets.GitHubApp, source policy.Secret, value, owner string) ([]string, error) {
	kind := source.Type()
	req := secrets.MintRequest{Name: source.Name, Source: source.Name, Type: kind, Value: value,
		GitHub: &secrets.GitHubScope{Accounts: []string{owner}, Permissions: map[string]string{githubname.MetadataPermission: "read"}, Value: githubname.ValueToken}}
	mint, giveBack := github.Mint, github.GiveBack
	if kind == policy.TypeGitHubAppKMS {
		mint, giveBack = github.MintKMS, github.GiveBackKMS
	}
	got, err := mint(ctx, req)
	if err != nil {
		return nil, err
	}
	defer giveBack(context.WithoutCancel(ctx), source.Name, got.Value, githubname.ValueToken)
	base := cmp.Or(strings.TrimRight(github.Base, "/"), "https://"+githubname.APIHost)
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 15 * time.Second}
	if github.HTTP != nil {
		client.Transport = github.HTTP.Transport
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/installation/repositories?per_page=2", nil)
	if err != nil {
		return nil, errors.New("build the GitHub repository listing request")
	}
	r.Header.Set("Authorization", "Bearer "+got.Value)
	r.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(r)
	if err != nil {
		return nil, fmt.Errorf("GitHub repository listing: %s", secrets.TransportFailure(ctx, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub repository listing answered %d", resp.StatusCode)
	}
	var body struct {
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil || body.Repositories == nil {
		return nil, errors.New("GitHub returned no readable repository listing")
	}
	var names []string
	for _, repo := range body.Repositories {
		account, name, ok := githubname.SplitEntry(repo.FullName)
		if !ok || !strings.EqualFold(account, owner) || !githubname.ValidRepositoryName(name) {
			return nil, errors.New("GitHub returned a repository outside the installation account")
		}
		names = append(names, strings.ToLower(repo.FullName))
	}
	return names, nil
}
