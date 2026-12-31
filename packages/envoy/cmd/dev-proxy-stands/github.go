package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
)

type permissionFlags struct {
	held map[string]map[string]string
}

func (f permissionFlags) String() string { return "" }

func (f permissionFlags) Set(value string) error {
	owner, list, ok := strings.Cut(value, "=")
	if !ok || owner == "" {
		return errors.New("names no owner: want <owner>=<permission>:<level>[,<permission>:<level>...]")
	}
	if _, twice := f.held[owner]; twice {
		return fmt.Errorf("--installation-permissions names %s twice", owner)
	}
	held := map[string]string{}
	if list != "" {
		for _, entry := range strings.Split(list, ",") {
			permission, level, leveled := strings.Cut(entry, ":")
			switch {
			case !githubname.ValidPermissionName(permission):
				return fmt.Errorf("%q is no permission's name: a permission is lowercase letters and underscores", permission)
			case !leveled:
				return fmt.Errorf("%q names no level: want <permission>:<level>", permission)
			case githubname.LevelRank(level) == 0:
				return fmt.Errorf("the level %q is none of read, write and admin", level)
			}
			if _, twice := held[permission]; twice {
				return fmt.Errorf("%s names %s twice", owner, permission)
			}
			held[permission] = level
		}
	}
	f.held[owner] = held
	return nil
}

func fullRepositoryName(full string) bool {
	owner, name, ok := githubname.SplitEntry(full)
	return ok && githubname.ValidLogin(owner) && githubname.ValidRepositoryName(name)
}

type repositoryFlags struct {
	ids map[string]int64
}

func (f repositoryFlags) String() string { return "" }

func (f repositoryFlags) Set(value string) error {
	full, id, _ := strings.Cut(value, "=")
	if !fullRepositoryName(full) {
		return fmt.Errorf("%q is no OWNER/REPO: want <owner>/<repo>=<id>", full)
	}
	repository, err := strconv.ParseInt(id, 10, 64)
	if err != nil || repository <= 0 {
		return fmt.Errorf("the repository id %q is no positive number", id)
	}
	for other, known := range f.ids {
		switch {
		case strings.EqualFold(other, full):
			return fmt.Errorf("--repository names %s twice", full)
		case known == repository:
			return fmt.Errorf("--repository gives %s and %s the one id %d", other, full, repository)
		}
	}
	f.ids[full] = repository
	return nil
}

type personalTokenFlags struct {
	tokens map[string][]string
}

func (f personalTokenFlags) String() string { return "" }

func (f personalTokenFlags) Set(value string) error {
	full, token, _ := strings.Cut(value, "=")
	if !fullRepositoryName(full) {
		return fmt.Errorf("%q is no OWNER/REPO: want <owner>/<repo>=<token>", full)
	}
	if token == "" {
		return errors.New("names no token: want <owner>/<repo>=<token>")
	}
	if slices.ContainsFunc(f.tokens[token], func(read string) bool { return strings.EqualFold(read, full) }) {
		return fmt.Errorf("--personal-token names %s twice for one token", full)
	}
	f.tokens[token] = append(f.tokens[token], full)
	return nil
}
