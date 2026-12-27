package paneuser

import (
	"errors"
	"fmt"
	"path/filepath"
)

type Deployment struct {
	account Account
	host    Switch
	sudo    string
}

func NewDeployment(account Account, host Switch, sudo string) (*Deployment, error) {
	d := &Deployment{account: account, host: host, sudo: sudo}
	if err := d.refusal(); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Deployment) Whole() bool {
	return d != nil && d.refusal() == nil
}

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

func (d *Deployment) Account() Account {
	if d == nil {
		return Account{}
	}
	return d.account
}

func (d *Deployment) Modes() Modes {
	if d == nil {
		return Modes{}
	}
	return ModesFor(d.account)
}

func (d *Deployment) Switch() Switch {
	if d == nil {
		return nil
	}
	return d.host
}

func (d *Deployment) Sudo() string {
	if d == nil {
		return ""
	}
	return d.sudo
}
