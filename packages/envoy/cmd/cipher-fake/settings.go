package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// settings are the accounts that the environment lists. Each list is of words in the form that the
// broker's own setting has.
type settings struct {
	// exchangeAudience is empty where the program takes no pod's trade or registration.
	exchangeAudience string
	podAudience      string
	registrars       []registrar
	accounts         map[string]exchangeAccount
	// serviceLogins and services are by account.
	serviceLogins map[string]string
	services      map[string]string
	// enrollers is each logged-in service's list of the services whose pods it launches.
	enrollers map[string][]string
}

type registrar struct {
	account, registers string
}

type exchangeAccount struct {
	project, person string
	// session is the one name that the account trades under, or empty where its pods are registered.
	session string
}

var (
	serviceForm = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	accountForm = regexp.MustCompile(`^system:serviceaccount:[a-z0-9]([-a-z0-9]*[a-z0-9])?:[a-z0-9]([-.a-z0-9]*[a-z0-9])?$`)
)

func readSettings(getenv func(string) string) (settings, error) {
	read := settings{
		exchangeAudience: strings.TrimSpace(getenv("FAKE_BROKER_EXCHANGE_AUDIENCE")),
		podAudience:      strings.TrimSpace(getenv("FAKE_BROKER_POD_AUDIENCE")),
		accounts:         map[string]exchangeAccount{}, enrollers: map[string][]string{},
	}
	if read.exchangeAudience != "" {
		if read.podAudience == "" {
			return read, errors.New("FAKE_BROKER_POD_AUDIENCE is required beside FAKE_BROKER_EXCHANGE_AUDIENCE")
		}
		if read.podAudience == read.exchangeAudience {
			return read, errors.New("FAKE_BROKER_POD_AUDIENCE must differ from FAKE_BROKER_EXCHANGE_AUDIENCE")
		}
		if err := read.readExchange(getenv); err != nil {
			return read, err
		}
	}
	var err error
	if read.serviceLogins, err = readServices("FAKE_BROKER_SERVICE_LOGINS", getenv); err != nil {
		return read, err
	}
	if read.services, err = readServices("FAKE_BROKER_SERVICES", getenv); err != nil {
		return read, err
	}
	return read, read.readEnrollers(getenv)
}

func notDefault(name, entry, account string) error {
	if strings.HasSuffix(account, ":default") {
		return fmt.Errorf("%s entry %s names a namespace's default account, which every pod of the namespace that names no account runs as; the broker refuses it", name, entry)
	}
	return nil
}

func (s *settings) readExchange(getenv func(string) string) error {
	const registrarsName, accountsName = "FAKE_BROKER_POD_REGISTRARS", "FAKE_BROKER_EXCHANGE_ACCOUNTS"
	for _, entry := range strings.Fields(getenv(registrarsName)) {
		parts := strings.Split(entry, "=")
		if len(parts) != 2 || slices.Contains(parts, "") {
			return fmt.Errorf("%s entry %s is not registrar=account", registrarsName, entry)
		}
		if err := errors.Join(notDefault(registrarsName, entry, parts[0]), notDefault(registrarsName, entry, parts[1])); err != nil {
			return err
		}
		s.registrars = append(s.registrars, registrar{account: parts[0], registers: parts[1]})
	}
	for _, entry := range strings.Fields(getenv(accountsName)) {
		parts := strings.Split(entry, "=")
		if len(parts) != 3 && len(parts) != 4 || slices.Contains(parts, "") {
			return fmt.Errorf("%s entry %s is not account=PROJECT=person[=session]", accountsName, entry)
		}
		if err := notDefault(accountsName, entry, parts[0]); err != nil {
			return err
		}
		if _, listed := s.accounts[parts[0]]; listed {
			return fmt.Errorf("%s lists %s twice", accountsName, parts[0])
		}
		account := exchangeAccount{project: parts[1], person: parts[2]}
		if len(parts) == 4 {
			account.session = parts[3]
		}
		s.accounts[parts[0]] = account
	}
	return nil
}

func readServices(name string, getenv func(string) string) (map[string]string, error) {
	byAccount := map[string]string{}
	for _, entry := range strings.Fields(getenv(name)) {
		service, account, _ := strings.Cut(entry, "=")
		if !serviceForm.MatchString(service) || !accountForm.MatchString(account) {
			return nil, fmt.Errorf("%s entry %s is not service=system:serviceaccount:<namespace>:<name>", name, entry)
		}
		if err := notDefault(name, entry, account); err != nil {
			return nil, err
		}
		if _, listed := byAccount[account]; listed {
			return nil, fmt.Errorf("%s names %s twice", name, account)
		}
		byAccount[account] = service
	}
	return byAccount, nil
}

func (s *settings) readEnrollers(getenv func(string) string) error {
	const name = "FAKE_BROKER_SERVICE_ENROLLERS"
	names := func(byAccount map[string]string, service string) bool {
		for _, named := range byAccount {
			if named == service {
				return true
			}
		}
		return false
	}
	for _, entry := range strings.Fields(getenv(name)) {
		enroller, pods, _ := strings.Cut(entry, "=")
		switch {
		case !serviceForm.MatchString(enroller) || !serviceForm.MatchString(pods):
			return fmt.Errorf("%s entry %s is not enroller=pod-service", name, entry)
		case !names(s.serviceLogins, enroller):
			return fmt.Errorf("%s names %s, which no FAKE_BROKER_SERVICE_LOGINS entry logs in as", name, enroller)
		case !names(s.services, pods):
			return fmt.Errorf("%s names %s, which no FAKE_BROKER_SERVICES entry binds an account to", name, pods)
		}
		s.enrollers[enroller] = append(s.enrollers[enroller], pods)
	}
	return nil
}
