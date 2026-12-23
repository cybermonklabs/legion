//go:build !legion_worker

package main

import (
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/shlex"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
)

var ghAliasPlaceholder = regexp.MustCompile(`\$\d`)

// expandGhPrivateNamesAlias returns a candidate for routing. The caller may use
// changed argv only if the routed command is a protected private-name write.
// Other aliases stay refused; no alias is executed to discover what it does.
func expandGhPrivateNamesAlias(args []string, configDir string, help func([]string) (string, error)) ([]string, error) {
	if len(args) == 0 || configDir == "" {
		return args, nil
	}
	path := filepath.Join(configDir, ghconfig.ConfigFile)
	data, err := ghconfig.ReadRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return args, nil
	}
	if err != nil {
		return nil, errors.New("cannot read gh aliases from config.yml; it sends nothing")
	}
	var config struct {
		Aliases map[string]string `yaml:"aliases"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, errors.New("cannot read gh aliases from config.yml; it sends nothing")
	}
	if len(config.Aliases) == 0 {
		return args, nil
	}
	aliases := make(map[string]string, len(config.Aliases))
	for name, value := range config.Aliases {
		words, err := shlex.Split(name)
		if err == nil && len(words) != 0 {
			key := strings.Join(words, " ")
			if _, exists := aliases[key]; exists {
				// Different keys can name the same command. Do not guess which
				// expansion gh registered.
				value = ""
			}
			aliases[key] = value
		}
	}
	seen := make(map[string]bool)
	for {
		name, value, tail, err := ghroute.ConfiguredAlias(args, aliases, help)
		if err != nil {
			return nil, err
		}
		if name == "" {
			return args, nil
		}
		if strings.HasPrefix(value, "!") {
			return nil, errors.New("a gh shell alias can run another program, so it sends no token; run the gh command it stands for directly")
		}
		if value == "" || seen[name] {
			return nil, errors.New("cannot expand the gh alias unambiguously, so it sends no token; run the gh command it stands for directly")
		}
		seen[name] = true
		args, err = expandGhAliasValue(value, tail)
		if err != nil {
			return nil, err
		}
	}
}

// gh replaces positional arguments in order. Once no dollar sign remains,
// it appends the remaining arguments without splitting them.
func expandGhAliasValue(value string, args []string) ([]string, error) {
	var tail []string
	for i, arg := range args {
		if !strings.Contains(value, "$") {
			tail = args[i:]
			break
		}
		value = strings.ReplaceAll(value, "$"+strconv.Itoa(i+1), arg)
	}
	if ghAliasPlaceholder.MatchString(value) {
		return nil, errors.New("not enough arguments for the gh alias, so it sends no token; run the gh command it stands for directly")
	}
	// Use gh's own shlex splitter so the guard checks the same arguments gh would send.
	expanded, err := shlex.Split(value)
	if err != nil || len(expanded) == 0 {
		return nil, errors.New("cannot parse the gh alias expansion, so it sends no token; run the gh command it stands for directly")
	}
	return append(expanded, tail...), nil
}
