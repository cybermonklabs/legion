package ghroute

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

func DirFor(ownersDir, owner, name string) (string, error) {
	if name == "" {
		return ownerDir(ownersDir, owner)
	}
	pairs, err := ghconfig.ReadPairs(ownersDir)
	if err != nil {
		return "", fmt.Errorf("read the gh bundle's configured renames: %w", err)
	}
	dir, pair, moved := ghconfig.RouteDir(pairs, owner, name)
	if !moved {
		return ownerDir(ownersDir, owner)
	}
	answer, err := ownerDir(ownersDir, dir)
	if err != nil {
		return "", fmt.Errorf("the configured rename %s -> %s serves %s from %s's gh directory, and %w; GitHub holds the repository under the name it moved to, so no other token of this bundle reaches it",
			pair.From, pair.To, owner+"/"+name, dir, err)
	}
	return answer, nil
}

func ownerDir(ownersDir, owner string) (string, error) {
	dir := ghconfig.Dir(ownersDir, owner)
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir, nil
	}
	return "", &leakguard.OwnerNotServedError{Owner: owner, OwnersDir: ownersDir}
}

func ForkRepository(ownersDir, owner, name string) (repo ghrepo.Repository, ok bool) {
	var unserved *leakguard.OwnerNotServedError
	if _, err := ownerDir(ownersDir, owner); !errors.As(err, &unserved) {
		return ghrepo.Repository{}, false
	}
	repo, err := ghrepo.Parse("the repository the path names", owner+"/"+name)
	return repo, err == nil
}

func ForkDir(ownersDir string, repo ghrepo.Repository, parent, source string) (dir, route string, err error) {
	tried := make([]string, 0, 2)
	for _, upstream := range []struct {
		role     string
		fullName string
	}{{"parent", parent}, {"source", source}} {
		if upstream.fullName == "" {
			tried = append(tried, "GitHub names no "+upstream.role)
			continue
		}
		if err = upstreamOwnerServed(ownersDir, upstream.fullName); err != nil {
			tried = append(tried, fmt.Sprintf("the %s %s, since %v", upstream.role, upstream.fullName, err))
			continue
		}
		if dir, err = upstreamDir(ownersDir, upstream.fullName); err == nil {
			return dir, fmt.Sprintf("the fork %s routes to %s through its %s %s", repo, dir, upstream.role, upstream.fullName), nil
		}
		if upstream.role == "parent" {
			return "", "", fmt.Errorf("GitHub answers that %s is a fork of %s, whose owner the bundle holds a directory for, and a request for %s answers nothing, so the fork gets nothing either and its source is not tried: %v",
				repo, upstream.fullName, upstream.fullName, err)
		}
		tried = append(tried, fmt.Sprintf("the %s %s, since %v", upstream.role, upstream.fullName, err))
	}
	return "", "", fmt.Errorf("GitHub answers that %s is a fork, and neither repository it comes from routes to a directory of the bundle: %s",
		repo, strings.Join(tried, "; "))
}

func upstreamDir(ownersDir, fullName string) (string, error) {
	upstream, err := ghrepo.Parse("GitHub's full_name", fullName)
	if err != nil {
		return "", err
	}
	return DirFor(ownersDir, strings.ToLower(upstream.Owner()), ghconfig.RepositoryName(upstream.Name()))
}

func upstreamOwnerServed(ownersDir, fullName string) error {
	upstream, err := ghrepo.Parse("GitHub's full_name", fullName)
	if err != nil {
		return err
	}
	_, err = ownerDir(ownersDir, strings.ToLower(upstream.Owner()))
	return err
}
