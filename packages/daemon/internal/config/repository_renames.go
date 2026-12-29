package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

const repositoryRenamesKey = "repository_renames"

var repositoryShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

func repositoryNamed(repository string) bool {
	return repositoryShape.MatchString(repository) && !tokenShaped(repository)
}

func parseRepository(what, repository string) (ghrepo.Repository, error) {
	parsed, err := ghrepo.Parse(what, repository)
	if err != nil && !keyShape(repository) && !repositoryNamed(repository) {
		return ghrepo.Repository{}, fmt.Errorf(`%s must be "owner/name": an owner of at most 39 ASCII letters, digits, "-" and "_", beginning with a letter or digit, and a name of at most 100 ASCII letters, digits, "-", "_" and ".", other than "." and "..", not ending in ".git"`, what)
	}
	return parsed, err
}

func readRepositoryRenames(value *yaml.Node, key string) ([]ghrepo.Rename, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array", key)
	}
	var renames []ghrepo.Rename
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping", field)
		}
		fields, err := describedMembers(entry, field, repositoryRenamesKey+"[]")
		if err != nil {
			return nil, err
		}
		from, err := requiredString(fields["from"], field+".from", ": the repository as it was")
		if err != nil {
			return nil, err
		}
		to, err := requiredString(fields["to"], field+".to", ": the repository it moved to")
		if err != nil {
			return nil, err
		}
		var rename ghrepo.Rename
		if rename.From, err = parseRepository(field+".from", from); err != nil {
			return nil, err
		}
		if rename.To, err = parseRepository(field+".to", to); err != nil {
			return nil, err
		}
		renames = append(renames, rename)
	}
	return renames, nil
}

func checkRepositoryRenames(file fileConfig, cfg *Config) error {
	pairs := file.RepositoryRenames
	renames, err := ghrepo.NewRenamesNamed(pairs, func(index int, from bool) (string, string) {
		side, field := pairs[index].To, fmt.Sprintf("%s[%d].to", repositoryRenamesKey, index)
		if from {
			side, field = pairs[index].From, fmt.Sprintf("%s[%d].from", repositoryRenamesKey, index)
		}
		repository, owner := side.String(), side.Owner()
		if !repositoryNamed(repository) {
			repository = field
		}
		if tokenShaped(owner) {
			owner = "the owner of " + field
		}
		return repository, owner
	})
	if err != nil {
		return fmt.Errorf("%s: %w", repositoryRenamesKey, err)
	}
	cfg.RepositoryRenames = renames
	return nil
}

func checkCommitIssueTrailerRenames(cfg *Config) error {
	if cfg.RepositoryRenames.IsZero() {
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		project := projectField(key, cfg.Projects[key])
		repos := cfg.Projects[key].CommitIssueTrailerRepos
		for index, repo := range repos {
			for earlier, named := range repos[:index] {
				if !cfg.RepositoryRenames.Same(named.String(), repo.String()) {
					continue
				}
				earlierAt, earlierName := trailerEntry(project, earlier, named)
				laterAt, laterName := trailerEntry(project, index, repo)
				return fmt.Errorf("%s and %s name one repository: %s makes %s and %s one repository, so the list names it twice; name it once",
					earlierAt, laterAt, repositoryRenamesKey, earlierName, laterName)
			}
		}
	}
	return nil
}

func trailerEntry(project string, index int, repo ghrepo.Repository) (place, name string) {
	field, repository := fmt.Sprintf("%s.commit_issue_trailer_repos[%d]", project, index), repo.String()
	if !repositoryNamed(repository) {
		return field, field
	}
	return field + " (" + repository + ")", repository
}
