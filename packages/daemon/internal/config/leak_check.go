package config

import (
	"fmt"
	"regexp"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

const leakCheckKey = "leak_check"

const (
	leakCheckRepositoryKey = leakCheckKey + ".repository"
	leakCheckManifestKey   = leakCheckKey + ".manifest_sha256"
)

var manifestSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

type fileLeakCheck struct {
	Repository     *string
	ManifestSHA256 *string
}

func readLeakCheck(value *yaml.Node, key string) (*fileLeakCheck, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, leakCheckKey)
	if err != nil {
		return nil, err
	}
	block := &fileLeakCheck{}
	if block.Repository, err = readNonEmptyString(fields["repository"], key+".repository"); err != nil {
		return nil, err
	}
	if block.ManifestSHA256, err = readNonEmptyString(fields["manifest_sha256"], key+".manifest_sha256"); err != nil {
		return nil, err
	}
	return block, nil
}

func resolveLeakCheck(file fileConfig, env func(string) string, cfg *Config) error {
	repository, repositoryFrom := env(leakguard.RepositoryVar), leakguard.RepositoryVar
	sha, shaFrom := env(leakguard.ManifestVar), leakguard.ManifestVar
	if block := file.LeakCheck; block != nil {
		if block.Repository != nil {
			repository, repositoryFrom = *block.Repository, leakCheckRepositoryKey
		}
		if block.ManifestSHA256 != nil {
			sha, shaFrom = *block.ManifestSHA256, leakCheckManifestKey
		}
	}
	const together = "the repository and the manifest sha256 of the deployment's leak check are set together or not at all"
	switch {
	case repository == "" && sha == "":
		return nil
	case sha == "":
		return fmt.Errorf("%s is set and the manifest sha256 is not: set %s, or %s in legion.yaml; %s",
			repositoryFrom, leakguard.ManifestVar, leakCheckManifestKey, together)
	case repository == "":
		return fmt.Errorf("%s is set and the repository is not: set %s, or %s in legion.yaml; %s",
			shaFrom, leakguard.RepositoryVar, leakCheckRepositoryKey, together)
	}
	parsed, err := parseRepository(repositoryFrom, repository)
	if err != nil {
		return err
	}
	if !manifestSHA256.MatchString(sha) {
		return fmt.Errorf("%s must be the check's manifest digest, 64 lowercase hex digits", shaFrom)
	}
	cfg.LeakCheck = leakguard.Setting{Repository: parsed, ManifestSHA256: sha}
	return nil
}
