// Package cedarboot holds the two readers the conversion's gate takes its most consequential
// inputs from: what the database records of the decisions the conversion must not change, and the
// repositories an installation of a credential holds on one account.
//
// They live here rather than in cmd/cipherd because package main is importable by nothing, and a
// check that cannot call them has to write its own. Two answers to "what evidence does the gate
// read" is the drift that lets a gate pass for the wrong reason, so the broker's boot
// (cmd/cipherd's policySource), the gate command (envoy-broker policy gate github-apps) and the
// end-to-end checks all read these.
package cedarboot

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// Evidence is what one database records of the decisions a conversion must not change: the policy
// head, the counts of recorded request decisions and live grants, every principal they name, every
// person they name, and whether this deployment's conversion has already committed.
type Evidence struct {
	Head              policyrev.Head
	Decisions, Grants policygate.Count
	Principals        []policy.Requester
	Persons           []string
	// Apps is every secret a waiting request or a live grant is of, by the source its record froze.
	Apps []cedarsource.AppReference
	// Converted is whether the policy store records this deployment's github-apps conversion,
	// and Conversion the revision it committed at. A database still at the last migration before
	// the Cedar one holds no table at all, which is a deployment that has not converted.
	Converted  bool
	Conversion int64
}

// Gate is what the conversion hands cedarsource.Source.Evidence: the members the comparison and the
// population check read, taken from the whole evidence this reads.
func (e Evidence) Gate() cedarsource.Evidence {
	return cedarsource.Evidence{Principals: e.Principals, Persons: e.Persons,
		Decisions: int(e.Decisions), Grants: int(e.Grants), Apps: e.Apps}
}

// ReadEvidence reads st's recorded decisions and live grants in one repeatable-read snapshot, so
// every count and every principal of one answer is of one moment. cfg's three service settings are
// all it reads of the deployment: a recorded principal's service is resolved through them, and the
// broker's are the gate command's, so one deployment gives one answer for each principal.
func ReadEvidence(ctx context.Context, st *store.Store, cfg config.GateInputs) (Evidence, error) {
	var found Evidence
	err := pgx.BeginTxFunc(ctx, st.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var hasHead bool
		if err := tx.QueryRow(ctx, `select to_regclass('policy_head') is not null`).Scan(&hasHead); err != nil {
			return err
		}
		if hasHead {
			var err error
			found.Head, err = store.ReadPolicyHead(ctx, tx)
			if err != nil {
				return err
			}
		}
		var conversions *string
		if err := tx.QueryRow(ctx, `select to_regclass('policy_conversions')::text`).Scan(&conversions); err != nil {
			return err
		}
		if conversions != nil {
			var revision *int64
			if err := tx.QueryRow(ctx, `select max(revision) from policy_conversions where name=$1`, cedarsource.ConversionName).Scan(&revision); err != nil {
				return err
			}
			if revision != nil {
				found.Converted, found.Conversion = true, *revision
			}
		}
		const live = `g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
			and exists (select 1 from enrollments e where e.id = g.enrollment_id and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at))`
		if err := tx.QueryRow(ctx, `select (select count(*) from request_secrets), (select count(*) from grants g where `+live+`)`).Scan(&found.Decisions, &found.Grants); err != nil {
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
			if subject != "" && launcherService != "" {
				switch kind {
				case "pod":
					r.Service, _ = enroll.PodService(cfg.ServicesByAccount, cfg.ServiceEnrollers[launcherService], launcherService, subject)
				case "session":
					if cfg.ServiceBindings.MachineService(subject) == launcherService {
						r.Service = launcherService
					}
				}
			}
			if r.Operator != "" {
				found.Persons = append(found.Persons, r.Operator)
			}
			found.Principals = append(found.Principals, r)
			if decisionPerson != "" || decisionService != "" {
				r.Operator, r.Service = record.CanonicalLogin(decisionPerson), decisionService
				r.Person = r.Person && r.Operator != ""
				if r.Operator != "" {
					found.Persons = append(found.Persons, r.Operator)
				}
				found.Principals = append(found.Principals, r)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// What a waiting request or a live grant is of comes from its own record, which froze the
		// source when it was made: today's profiles file may name it no longer.
		open, err := tx.Query(ctx, `select s.source, 'a waiting request for ' || s.name from request_secrets s
			join requests r on r.id = s.request_id where r.state = 'pending'
			union select s.source, 'a live grant of ' || s.name from grants g
			join request_secrets s on s.request_id = g.request_id where `+live+` order by 1, 2`)
		if err != nil {
			return err
		}
		if found.Apps, err = pgx.CollectRows(open, pgx.RowToStructByPos[cedarsource.AppReference]); err != nil {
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
				found.Persons = append(found.Persons, name)
			}
		}
		slices.Sort(found.Persons)
		found.Persons = slices.Compact(found.Persons)
		return nil
	})
	return found, err
}

// RepositoryReader samples the repositories an installation of a credential holds on one account,
// which the gate asks for each profile whose GitHub scope names no repository of its own: it mints
// one metadata-only installation token for the credential and account, lists two repositories with
// their total, revokes the token, and holds the answer, so one credential and account cost one
// token however many profiles ask about them. sources and values are the credentials this reader
// may be asked about and their stored values; tokens counts what it minted and revoked, and names
// each installation whose revoke failed.
func RepositoryReader(github secrets.GitHubApp, sources map[string]policy.Secret, values map[string]string, tokens *policygate.Tokens) func(context.Context, string, string) (policygate.RepositorySample, error) {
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
		source, ok := sources[credential]
		if !ok {
			return policygate.RepositorySample{}, fmt.Errorf("no GitHub App credential named %s", credential)
		}
		app := github
		app.ObserveInstallationCleanup = func(id int64, err error) {
			tokens.Minted++
			if err != nil {
				tokens.Failures = append(tokens.Failures, fmt.Sprintf("%s: installation %d (%s): %v", credential, id, owner, err))
				return
			}
			tokens.Revoked++
		}
		listing, err := sampleRepositories(ctx, app, source, values[credential], owner)
		held[key] = sample{listing, err}
		return listing, err
	}
}

// Repositories is RepositoryReader for a load, which has taken no pass over the stored Apps before
// it: each credential this is asked about is described and read once, here, into the maps the
// reader reads. A credential the store cannot answer for is an error, which the gate reports as a
// population it could not read rather than as an empty one.
//
// loader is the loader this reader belongs to, for the one read it makes of a credential; it reads
// no policy source of its own, and LoadOne reads none.
func Repositories(loader policy.Loader, reader secretstore.Reader, githubApp secrets.GitHubApp) func(context.Context, string, string) (policygate.RepositorySample, error) {
	sources := map[string]policy.Secret{}
	values := map[string]string{}
	var tokens policygate.Tokens
	sample := RepositoryReader(githubApp, sources, values, &tokens)
	return func(ctx context.Context, credential, owner string) (policygate.RepositorySample, error) {
		if _, read := sources[credential]; !read {
			lookup, err := loader.LoadOne(ctx, credential)
			if err != nil {
				return policygate.RepositorySample{}, err
			}
			if !lookup.Served {
				return policygate.RepositorySample{}, fmt.Errorf("the store serves no credential named %s: %s", credential, cmp.Or(lookup.Reason, "no reason given"))
			}
			_, storeSource, _, err := policy.ParseTypeSource(lookup.Secret.Source)
			if err != nil {
				return policygate.RepositorySample{}, err
			}
			value, err := reader.Read(ctx, storeSource, secretstore.ReadOptions{})
			if err != nil {
				return policygate.RepositorySample{}, fmt.Errorf("read the value of %s: %w", credential, err)
			}
			value, _ = policy.TrimLineEnding(value)
			sources[credential], values[credential] = lookup.Secret, value
		}
		return sample(ctx, credential, owner)
	}
}

// sampleRepositories mints one metadata-only installation token of source on owner, lists the
// first two repositories the installation holds with their total, and revokes the token. A listing
// that names a repository outside owner, or that carries no total, is an error: the gate needs the
// population it could not read to be an error and not an empty answer.
func sampleRepositories(ctx context.Context, github secrets.GitHubApp, source policy.Secret, value, owner string) (policygate.RepositorySample, error) {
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
