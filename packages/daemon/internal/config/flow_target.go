package config

import (
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

var flowTargetDecimal = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

const flowTargetLength = 32

func readFlowTargetHours(value *yaml.Node, key string) (map[string]*big.Rat, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	if len(value.Content) == 0 {
		return nil, nil
	}
	targets := make(map[string]*big.Rat, len(value.Content)/2)
	for index := 0; index < len(value.Content); index += 2 {
		name, scalar := value.Content[index], value.Content[index+1]
		place := fmt.Sprintf("%s entry %d", key, index/2+1)
		if name.Kind != yaml.ScalarNode || name.Tag != "!!str" {
			return nil, fmt.Errorf(`%s must name a repository as "owner/name"`, place)
		}
		repo, err := parseRepository(place, name.Value)
		if err != nil {
			return nil, err
		}
		normal := strings.ToLower(repo.String())
		if _, found := targets[normal]; found {
			return nil, fmt.Errorf("%s names one repository twice (entry %d)", key, index/2+1)
		}
		if scalar.Kind != yaml.ScalarNode || (scalar.Tag != "!!int" && scalar.Tag != "!!float") || !flowTargetDecimal.MatchString(scalar.Value) {
			return nil, fmt.Errorf("%s must give hours as a positive decimal", place)
		}
		text := scalar.Value
		if !strings.ContainsRune(text, '.') {
			at := strings.IndexAny(text, "eE")
			if at < 0 {
				at = len(text)
			}
			text = text[:at] + ".0" + text[at:]
		}
		target, ok := new(big.Rat).SetString(text)
		if !ok || target.Sign() <= 0 {
			return nil, fmt.Errorf("%s must give hours as a positive decimal", place)
		}
		if digits, _ := target.FloatPrec(); len(scalar.Value) > flowTargetLength || len(target.FloatString(digits)) > flowTargetLength {
			return nil, fmt.Errorf("%s gives the hours of %s in more than %d characters, as written or as the exact decimal the state shows; a target takes at most %d characters both ways",
				place, repo.String(), flowTargetLength, flowTargetLength)
		}
		targets[normal] = target
	}
	return targets, nil
}

func checkFlowTargetRenames(cfg *Config) error {
	if cfg.RepositoryRenames.IsZero() {
		return nil
	}
	for _, pair := range cfg.RepositoryRenames.Pairs() {
		from, to := strings.ToLower(pair.From.String()), strings.ToLower(pair.To.String())
		for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
			project := cfg.Projects[key]
			if project.FlowTargetHours[from] != nil && project.FlowTargetHours[to] != nil {
				return fmt.Errorf("%s.flow_target_hours names one repository twice through repository_renames", projectField(key, project))
			}
		}
	}
	return nil
}
