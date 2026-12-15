// Package paneuser is the Unix user a tmux pane runs as. Where a deployment gives its panes a
// user of their own, boot looks that account up once (Lookup), builds the switch to it, and hands
// the whole of it (Deployment) to every rule that depends on whose user a pane is: the names every
// pane carries hold the account's own HOME, USER and LOGNAME under one (tmux.CheckOperatorNames),
// every file and directory a pane reads is given that user's group (Modes), and every act the
// daemon may no longer make itself goes through a Switch, which runs it as that user. The package
// is a leaf — the account, the modes and the switch, and nothing that reads a configuration or a
// runtime — so the daemon, its configuration and the tmux runtime can each name it without
// importing one another.
package paneuser

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

// Account is the Unix user a deployment's panes run as, as boot looked it up: the user's name,
// its uid, the gid of its own primary group and its home directory. The zero Account is no pane
// user: the panes of a deployment that names none run as the daemon's own user, under the
// daemon's own home, as every pane did before a deployment could name one.
type Account struct {
	Name     string
	UID, GID int
	Home     string
}

// Lookup is the account of the Unix user name in this host's own user database (os/user, which
// reads the passwd database the system names), as boot reads the pane user a deployment names
// once. Its group is that user's own primary group, which is the group every file and directory
// a pane reads is given (Modes) and the one the daemon must be a member of to write them.
//
// Three users are refused: a name this host has no account for, which is a name misspelled or an
// account nobody has made yet; root, because a pane that runs as root reads every file on the
// host, which is more than the daemon's own user reads; and the daemon's own user, because a
// pane under it reads the daemon's database URL, its NATS credential and its operator token,
// which is the whole of what a pane user is for. A home directory that is not an absolute path
// is refused as well: it is the HOME every pane is given (`sudo -H`). The caller names the
// setting the name came from, so a boot's refusal reads `runtime.tmux.pane_user: <this>`. Each
// refusal quotes the name as written unless it holds a token's run (userNamed), which can be a
// credential pasted where the name goes and which the configuration's own grammar for a user name
// lets through when it is lower-case.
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

// userNameShown stands for a user name that holds a token's run in Lookup's refusals.
const userNameShown = "[a name that holds a token's run]"

// userNamed is name as Lookup's refusals print it: quoted as written, or userNameShown where it
// holds a token's run (redact.TokenShaped, the daemon's one token rule).
func userNamed(name string) string {
	if redact.TokenShaped(name) {
		return userNameShown
	}
	return strconv.Quote(name)
}
