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
)

const ordinaryGradeSetting = "BROKER_ORDINARY_GRADE_CONFIG_FILE"

// OrdinaryGrades names the deployment-owned sources for broker grade reads and admission. The
// broker reads every fact through its own GitHub App installation: GitHubAppSecret is the agent
// secret name (uppercase, or dotted) of that App, which the broker reads as its own credential.
// PublicationBucket is the protected publication's retained result bucket the writer reads.
// SharedLayoutRepository is the one repository, owner/name, whose retained results use the shared
// layout; every other repository's use the ordinary layout. Installers are the only sessions that
// may admit an installation.
type OrdinaryGrades struct {
	Writer                 OrdinaryGradeWriter      `json:"writer"`
	GitHubInstallationID   int64                    `json:"github_installation_id"`
	GitHubOwner            string                   `json:"github_owner"`
	GitHubAppSecret        string                   `json:"github_app_secret"`
	ProtectedWorkflow      string                   `json:"protected_workflow"`
	ProtectedWorkflowRef   string                   `json:"protected_workflow_ref"`
	PublicationBucket      string                   `json:"publication_bucket"`
	SharedLayoutRepository string                   `json:"shared_layout_repository"`
	Installers             []OrdinaryGradeInstaller `json:"installers"`
}

// OrdinaryGradeWriter names the single workload identity allowed to read grade evidence.
type OrdinaryGradeWriter struct {
	Service string `json:"service"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

// OrdinaryGradeInstaller names one workload that may admit an installation: a Kubernetes pod
// session, by the issuer and the service account subject of the pod token it enrolled with. A
// session that enrolled with a machine identity has no such subject, so no entry can name it.
type OrdinaryGradeInstaller struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

var (
	ordinaryGradeBucket   = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,61}[a-z0-9]$`)
	ordinaryGradeIPBucket = regexp.MustCompile(`^[0-9.]+$`)
	// ordinaryGradeServiceAccount is a Kubernetes service account subject: a namespace, which is
	// a DNS label, and an account name, which is a DNS subdomain.
	ordinaryGradeServiceAccount = regexp.MustCompile(`^system:serviceaccount:[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?:[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)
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
	return c.validateInstallers()
}

// validateInstallers requires at least one installer, each a Kubernetes service account of an
// issuer the broker can take, named once, and none of them the writer.
func (c OrdinaryGrades) validateInstallers() error {
	if len(c.Installers) == 0 {
		return errors.New("installers must name at least one installer, each an issuer and a Kubernetes service account subject")
	}
	seen := make(map[OrdinaryGradeInstaller]bool, len(c.Installers))
	for _, installer := range c.Installers {
		if !ordinaryGradeIssuer(installer.Issuer) || !ordinaryGradeServiceAccount.MatchString(installer.Subject) {
			return fmt.Errorf("installer %q of %q is not a Kubernetes service account subject of an issuer URL", installer.Subject, installer.Issuer)
		}
		if seen[installer] || (installer.Issuer == c.Writer.Issuer && installer.Subject == c.Writer.Subject) {
			return fmt.Errorf("installer %q of %q is named twice or is the writer", installer.Subject, installer.Issuer)
		}
		seen[installer] = true
	}
	return nil
}

func ordinaryGradeIssuer(value string) bool {
	issuer, err := url.Parse(value)
	return err == nil && issuer.Hostname() != "" && issuer.User == nil && !issuer.ForceQuery && issuer.RawQuery == "" &&
		!strings.Contains(value, "#") && (issuer.Scheme == "https" || (issuer.Scheme == "http" && issuer.Hostname() == "127.0.0.1"))
}
