// Package paneuser is the Unix user a tmux pane runs as. Where a deployment gives its panes a
// user of their own, boot looks that account up once and hands it to every rule that depends on
// whose user a pane is: the names every pane carries hold the account's own HOME, USER and
// LOGNAME under one (tmux.CheckOperatorNames). The package is a leaf — the account and nothing
// that reads a configuration or a runtime — so the daemon, its configuration and the tmux runtime
// can each name it without importing one another.
package paneuser

// Account is the Unix user a deployment's panes run as, as boot looked it up: the user's name,
// its uid, the gid of its own primary group and its home directory. The zero Account is no pane
// user: the panes of a deployment that names none run as the daemon's own user, under the
// daemon's own home, as every pane did before a deployment could name one.
type Account struct {
	Name     string
	UID, GID int
	Home     string
}
