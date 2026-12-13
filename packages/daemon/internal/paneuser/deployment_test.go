package paneuser

import (
	"context"
	"os"
	"strings"
	"testing"
)

// noOps is a Switch that runs no op, for a row that only builds a Deployment.
type noOps struct{}

func (noOps) Host(context.Context, string, any, func([]byte) error) error { return nil }

// A Deployment is the whole of a pane user or nothing. NewDeployment refuses a value missing a
// part, so no reader meets an account with no switch or a switch with no account. A nil one
// answers the daemon's own user from every accessor. Whole holds a Deployment to NewDeployment's
// rule: one it made is whole, and neither a bare &Deployment{} nor nil is.
func TestADeploymentIsThePaneUserWholeOrNone(t *testing.T) {
	t.Parallel()
	account := Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	for _, tc := range []struct {
		name    string
		account Account
		host    Switch
		sudo    string
		says    string
	}{
		{name: "no account", host: noOps{}, sudo: "/usr/bin/sudo", says: "needs its account"},
		{name: "no switch", account: account, sudo: "/usr/bin/sudo", says: "needs the switch"},
		{name: "a relative sudo", account: account, host: noOps{}, sudo: "sudo", says: "no absolute path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := NewDeployment(tc.account, tc.host, tc.sudo)
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("NewDeployment = %v, %v; want a refusal that says %q", d, err, tc.says)
			}
		})
	}

	d, err := NewDeployment(account, noOps{}, "/usr/bin/sudo")
	if err != nil {
		t.Fatalf("NewDeployment of a whole pane user: %v", err)
	}
	if d.Account() != account || d.Switch() == nil || d.Sudo() != "/usr/bin/sudo" || d.Modes() != ModesFor(account) {
		t.Errorf("the pane user answers %+v, %v, %q, %+v; want %+v, its switch, /usr/bin/sudo and its modes", d.Account(), d.Switch(), d.Sudo(), d.Modes(), account)
	}
	if !d.Whole() {
		t.Error("a pane user NewDeployment made is not whole")
	}
	if (&Deployment{}).Whole() {
		t.Error("a bare Deployment, with no account and no switch, is whole")
	}

	var none *Deployment
	if none.Account() != (Account{}) || none.Switch() != nil || none.Sudo() != "" || none.Modes() != (Modes{}) {
		t.Errorf("no pane user answers %+v, %v, %q, %+v; want the daemon's own user: the zero Account, no switch, no sudo, the zero Modes",
			none.Account(), none.Switch(), none.Sudo(), none.Modes())
	}
	if none.Whole() {
		t.Error("no pane user at all is a whole pane user")
	}
}
