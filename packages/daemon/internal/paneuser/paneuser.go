package paneuser

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

type Account struct {
	Name     string
	UID, GID int
	Home     string
}

func Lookup(name string) (Account, error) {
	found, err := user.Lookup(name)
	var unknown user.UnknownUserError
	switch {
	case errors.As(err, &unknown):
		return Account{}, fmt.Errorf("this host has no user %s: make the account and its own group first (docs/deployment.md)", userNamed(name))
	case err != nil && redact.TokenShaped(name):
		return Account{}, fmt.Errorf("look the user %s up on this host: %s", userNameShown, redact.TokenRunsShown(err.Error(), userNameShown))
	case err != nil:
		return Account{}, fmt.Errorf("look the user %q up on this host: %w", name, err)
	}
	uid, err := strconv.Atoi(found.Uid)
	if err != nil {
		return Account{}, fmt.Errorf("the user %s has the uid %q, which is no number", userNamed(name), found.Uid)
	}
	gid, err := strconv.Atoi(found.Gid)
	if err != nil {
		return Account{}, fmt.Errorf("the user %s has the group %q, which is no number", userNamed(name), found.Gid)
	}
	switch {
	case uid == 0:
		return Account{}, fmt.Errorf("the user %s is root: a pane that runs as root reads every file on this host, so it is no user to give panes", userNamed(name))
	case uid == os.Getuid():
		return Account{}, fmt.Errorf("the user %s is the daemon's own user: a pane that runs as it reads the daemon's database URL, its NATS credential and its operator token, which is what a user of the panes' own is for", userNamed(name))
	case !filepath.IsAbs(found.HomeDir):
		return Account{}, fmt.Errorf("the user %s has the home directory %q, which is no absolute path: it is the HOME every pane is given", userNamed(name), found.HomeDir)
	}
	return Account{Name: found.Username, UID: uid, GID: gid, Home: found.HomeDir}, nil
}

const userNameShown = "[a name that holds a token's run]"

func userNamed(name string) string {
	if redact.TokenShaped(name) {
		return userNameShown
	}
	return strconv.Quote(name)
}
