package paneuser

import (
	"errors"
	"fmt"
	"path/filepath"
)

// Deployment is the pane user of a deployment, whole: the account boot looked up (Lookup), the
// switch every act the daemon may no longer make in its own process runs through as that user
// (NewSwitch), and the sudo a pane's own command switches to that user through. It is the one
// answer to whether a deployment has a pane user. A deployment that names none has no Deployment
// at all, and every accessor of a nil one answers the daemon's own user: the zero Account, the
// zero Modes, no switch and no sudo. A non-nil one is made by NewDeployment, which refuses a
// part of it missing, so no reader meets an account with no switch beside it, or a switch with
// no account; a reader handed one it did not build asks Whole.
type Deployment struct {
	account Account
	host    Switch
	sudo    string
}

// NewDeployment is the pane user of a deployment whose panes run as account: host is the switch
// every act runs through as that user, and sudo the sudo a pane's own command switches to it
// through, as boot resolved it (LEGION_SUDO_PATH, else the first sudo on the daemon's PATH past
// the launcher directory). It refuses the zero Account, a nil switch and a sudo that is no
// absolute path.
//
// An empty sudo runs each pane's command as this process's own user. No boot builds one: boot
// resolves a sudo wherever it reads a pane user. It is what a test asks for when it stands its
// own account in for the pane user, as NewSwitch's empty sudo is.
func NewDeployment(account Account, host Switch, sudo string) (*Deployment, error) {
	d := &Deployment{account: account, host: host, sudo: sudo}
	if err := d.refusal(); err != nil {
		return nil, err
	}
	return d, nil
}

// Whole is whether d is a pane user NewDeployment would have made: false for nil, which is no
// pane user at all, and for a Deployment built any other way, such as a bare &Deployment{}, whose
// accessors would answer a pane user with no account or no switch. It holds d to NewDeployment's
// own refusals, so a reader handed a Deployment it did not build holds it to the one rule boot
// builds by.
func (d *Deployment) Whole() bool {
	return d != nil && d.refusal() == nil
}

// refusal is NewDeployment's rule over d's parts: the zero Account, a nil switch and a sudo that
// is no absolute path are each refused, and nil is the answer for a whole pane user.
func (d *Deployment) refusal() error {
	switch {
	case d.account == (Account{}):
		return errors.New("a pane user needs its account")
	case d.host == nil:
		return fmt.Errorf("the pane user %s needs the switch every act runs through as that user", d.account.Name)
	case d.sudo != "" && !filepath.IsAbs(d.sudo):
		return fmt.Errorf("the sudo a pane's command switches to %s through is %q, which is no absolute path", d.account.Name, d.sudo)
	}
	return nil
}

// Account is the Unix user the panes run as, and the zero Account without a pane user.
func (d *Deployment) Account() Account {
	if d == nil {
		return Account{}
	}
	return d.account
}

// Modes is what every writer of a file or a directory a pane reads gives it under this pane user
// (ModesFor of the account), and the zero Modes without one.
func (d *Deployment) Modes() Modes {
	if d == nil {
		return Modes{}
	}
	return ModesFor(d.account)
}

// Switch is how an act the daemon may no longer make in its own process runs as the pane user,
// and nil without a pane user, where every such act stays in the daemon's own process.
func (d *Deployment) Switch() Switch {
	if d == nil {
		return nil
	}
	return d.host
}

// Sudo is the sudo a pane's own command switches to the pane user through, and "" without a pane
// user, where the pane's command has no sudo part at all.
func (d *Deployment) Sudo() string {
	if d == nil {
		return ""
	}
	return d.sudo
}
