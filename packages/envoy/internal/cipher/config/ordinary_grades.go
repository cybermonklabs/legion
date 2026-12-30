package config

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
)

const ordinaryGradeSetting = "BROKER_ORDINARY_GRADE_CONFIG_FILE"

// OrdinaryGrades names the deployment-owned sources for broker grade reads and admission.
type OrdinaryGrades struct {
	Writer               OrdinaryGradeWriter `json:"writer"`
	GitHubInstallationID int64               `json:"github_installation_id"`
	GitHubOwner          string              `json:"github_owner"`
	GitHubAppSecret      string              `json:"github_app_secret"`
	ProtectedWorkflow    string              `json:"protected_workflow"`
	ProtectedWorkflowRef string              `json:"protected_workflow_ref"`
	MakerRepositoryID    int64               `json:"maker_repository_id"`
	MakerWorkflowID      int64               `json:"maker_workflow_id"`
	EvidenceBucket       string              `json:"evidence_bucket"`
	ClearanceBucket      string              `json:"clearance_bucket"`
	ClearanceIssuers     []string            `json:"clearance_issuers"`
	DownloadHosts        []string            `json:"download_hosts"`
}

// OrdinaryGradeWriter names the single workload identity allowed to read grade evidence.
type OrdinaryGradeWriter struct {
	Service string `json:"service"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

var ordinaryGradeBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
var ordinaryGradeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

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
	if !githubname.ValidLogin(c.GitHubOwner) || c.GitHubOwner != strings.ToLower(c.GitHubOwner) ||
		!ordinaryGradeName.MatchString(c.GitHubAppSecret) || c.GitHubInstallationID <= 0 {
		return errors.New("github_owner, github_app_secret and github_installation_id must name a broker-held GitHub App installation")
	}
	if !ordinarygrade.ValidInstallProtection(c.ProtectedWorkflow, c.ProtectedWorkflowRef) || c.MakerRepositoryID <= 0 || c.MakerWorkflowID <= 0 {
		return errors.New("set the protected workflow and tag ref and both positive maker IDs")
	}
	if !ordinaryGradeBucket.MatchString(c.EvidenceBucket) || !ordinaryGradeBucket.MatchString(c.ClearanceBucket) || c.EvidenceBucket == c.ClearanceBucket {
		return errors.New("set distinct evidence_bucket and clearance_bucket names")
	}
	if !ordinaryGradeDistinct(c.ClearanceIssuers, ordinaryGradeName.MatchString) || !ordinaryGradeDistinct(c.DownloadHosts, ordinarygrade.ValidDownloadHost) {
		return errors.New("name 1 to 32 distinct clearance_issuers and exact GitHub Actions download_hosts")
	}
	return nil
}

func ordinaryGradeDistinct(values []string, valid func(string) bool) bool {
	if len(values) == 0 || len(values) > 32 {
		return false
	}
	for i, value := range values {
		if !valid(value) || slices.Contains(values[:i], value) {
			return false
		}
	}
	return true
}

func ordinaryGradeIssuer(value string) bool {
	issuer, err := url.Parse(value)
	return err == nil && issuer.Hostname() != "" && issuer.User == nil && !issuer.ForceQuery && issuer.RawQuery == "" &&
		!strings.Contains(value, "#") && (issuer.Scheme == "https" || (issuer.Scheme == "http" && issuer.Hostname() == "127.0.0.1"))
}
