package config

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const ordinaryGradeSetting = "BROKER_ORDINARY_GRADE_CONFIG_FILE"

// OrdinaryGrades names the deployment-owned sources for broker grade reads and admission. The
// broker reads every fact through its own GitHub App installation: GitHubAppSecret is the agent
// secret name (uppercase, or dotted) of that App, which the broker reads as its own credential.
// PublicationBucket is the protected publication's retained result bucket the writer reads.
// SharedLayoutRepository is the one repository, owner/name, whose retained results use the shared
// layout; every other repository's use the ordinary layout, and it is the one repository of shared
// launches. SharedLauncherActorID is the GitHub account ID that alone creates the progress branches
// of shared launches there; it is optional, and without it the broker admits no shared launch.
// Installers are the only sessions that may admit an installation.
type OrdinaryGrades struct {
	Writer                 OrdinaryGradeWriter      `json:"writer"`
	GitHubInstallationID   int64                    `json:"github_installation_id"`
	GitHubOwner            string                   `json:"github_owner"`
	GitHubAppSecret        string                   `json:"github_app_secret"`
	ProtectedWorkflow      string                   `json:"protected_workflow"`
	ProtectedWorkflowRef   string                   `json:"protected_workflow_ref"`
	PublicationBucket      string                   `json:"publication_bucket"`
	SharedLayoutRepository string                   `json:"shared_layout_repository"`
	SharedLauncherActorID  int64                    `json:"shared_launcher_actor_id,omitzero"`
	Installers             []OrdinaryGradeInstaller `json:"installers"`
}

// OrdinaryGradeWriter names the single workload identity allowed to read grade evidence.
type OrdinaryGradeWriter struct {
	Service string `json:"service"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

// OrdinaryGradeInstaller names one person who may admit an installation, by Operator: the
// person's email in lower case, as they sign in and as BROKER_POD_OPERATORS names them. It is
// the person a session acts for now (requests.SessionPrincipal.Person): the person's own session,
// and the person's pod while that pod acts for them. A session that acts for no person, as a
// service's pod or a machine's session (an experiment pod's) does, never matches an entry.
type OrdinaryGradeInstaller struct {
	Operator string `json:"operator"`
}

var (
	ordinaryGradeBucket   = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,61}[a-z0-9]$`)
	ordinaryGradeIPBucket = regexp.MustCompile(`^[0-9.]+$`)
)

func loadOrdinaryGrades(path string, services map[string]string) (*OrdinaryGrades, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	const maxBytes = 64 << 10
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ordinaryGradeSetting, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, fmt.Errorf("%s must name a regular JSON file of at most 64 KiB", ordinaryGradeSetting)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ordinaryGradeSetting, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	var cfg OrdinaryGrades
	if err != nil || len(data) > maxBytes || jsonv2.Unmarshal(data, &cfg, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, fmt.Errorf("%s must hold one ordinary-grade configuration object", ordinaryGradeSetting)
	}
	if err := cfg.validate(services); err != nil {
		return nil, fmt.Errorf("%s: %w", ordinaryGradeSetting, err)
	}
	return &cfg, nil
}

func (c OrdinaryGrades) validate(services map[string]string) error {
	if c.Writer.Service == "" || services[c.Writer.Subject] != c.Writer.Service || !ordinaryGradeIssuer(c.Writer.Issuer) {
		return errors.New("writer must name an issuer and an exact pod service and subject from BROKER_SERVICES")
	}
	if _, err := policy.NameToSlug(c.GitHubAppSecret); err != nil || !githubname.ValidLogin(c.GitHubOwner) ||
		c.GitHubOwner != strings.ToLower(c.GitHubOwner) || c.GitHubInstallationID <= 0 {
		return errors.New("github_owner, github_app_secret (an agent secret name, uppercase or dotted) and github_installation_id must name a broker-held GitHub App installation")
	}
	if !ordinarygrade.ValidInstallProtection(c.ProtectedWorkflow, c.ProtectedWorkflowRef) {
		return errors.New("set the protected workflow and its tag ref")
	}
	if !ordinaryGradeBucket.MatchString(c.PublicationBucket) || strings.Contains(c.PublicationBucket, "..") ||
		ordinaryGradeIPBucket.MatchString(c.PublicationBucket) {
		return errors.New("set publication_bucket to a Cloud Storage bucket name")
	}
	if owner, name, ok := strings.Cut(c.SharedLayoutRepository, "/"); !ok || !githubname.ValidLogin(owner) || !githubname.ValidRepositoryName(name) {
		return errors.New("set shared_layout_repository to the owner/name of the repository whose results use the shared layout")
	}
	if c.SharedLauncherActorID < 0 {
		return errors.New("set shared_launcher_actor_id to the positive GitHub account ID of the shared launcher, or leave it out")
	}
	return c.validateInstallers()
}

// validateInstallers requires at least one installer, each a person's email in lower case
// (record.CanonicalLogin, policy.ValidPersonOwner, as BROKER_POD_OPERATORS requires), named once.
func (c OrdinaryGrades) validateInstallers() error {
	if len(c.Installers) == 0 {
		return errors.New("installers must name at least one installer, each by its operator: a person's email in lower case, as they sign in")
	}
	seen := make(map[string]bool, len(c.Installers))
	for _, installer := range c.Installers {
		if record.CanonicalLogin(installer.Operator) != installer.Operator || !policy.ValidPersonOwner(installer.Operator) {
			return fmt.Errorf("installer operator %q is not a person's email in lower case, as they sign in, such as operator@example.com", installer.Operator)
		}
		if seen[installer.Operator] {
			return fmt.Errorf("installer operator %q is named twice", installer.Operator)
		}
		seen[installer.Operator] = true
	}
	return nil
}

func ordinaryGradeIssuer(value string) bool {
	issuer, err := url.Parse(value)
	return err == nil && issuer.Hostname() != "" && issuer.User == nil && !issuer.ForceQuery && issuer.RawQuery == "" &&
		!strings.Contains(value, "#") && (issuer.Scheme == "https" || (issuer.Scheme == "http" && issuer.Hostname() == "127.0.0.1"))
}
