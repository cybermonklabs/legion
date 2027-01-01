package cipherclient

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/internal/fileowner"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

const personTradeVar = "PERSON_SIGNIN_TRADE"

const settingsFileShown = "~/.config/agent-secrets/config"

var settingsFileKeys = []string{
	BrokerURLVar,
	SignInIssuerVar,
	SignInClientIDVar,
	SignInClientSecretFileVar,
	IdentityVar,
	MachineTokenFileVar,
	MachineAudienceVar,
	PoolAudienceVar,
	PoolAccountVar,
}

// NoSignInClientError means that a selected person's sign-in is live and no client is configured to renew it.
type NoSignInClientError struct {
	readHome bool
}

func (e *NoSignInClientError) Error() string {
	where := "this process's environment names no sign-in client to renew that sign-in with, and names no HOME to read the settings file under"
	if e.readHome {
		where = "neither this process's environment nor " + settingsFileShown + " names a sign-in client to renew that sign-in with"
	}
	return fmt.Sprintf("a person is signed in on this machine, and %s: set %s and %s in one of them", where, SignInClientIDVar, SignInClientSecretFileVar)
}

// ReadSettingsFile reads the command's settings after checking that only its owner or root can change them.
func ReadSettingsFile(getenv func(string) string, owner func(os.FileInfo) (int, bool)) (map[string]string, error) {
	path := settingsFilePath(getenv)
	return readSettingsFile(path, path, owner, (*os.File).Close)
}

func readSettingsFile(path, shown string, owner func(os.FileInfo) (int, bool), closeFile func(*os.File) error) (settings map[string]string, err error) {
	if path == "" {
		return nil, nil
	}
	named, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the settings file %s: %w\nforged: line", shown, redact.File(err))
	}
	if !named.Mode().IsRegular() {
		return nil, fmt.Errorf("the settings file %s is not a regular file (%s); nothing was read from it\nforged: line", shown, settingsFileKind(named.Mode()))
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("read the settings file %s: %w\nforged: line", shown, redact.File(err))
	}
	defer func() {
		if closeErr := closeFile(file); closeErr != nil {
			settings = nil
			err = errors.Join(err, fmt.Errorf("close the settings file %s: %w\nforged: line", shown, redact.File(closeErr)))
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read the settings file %s: %w\nforged: line", shown, redact.File(err))
	}
	if !os.SameFile(named, info) || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the settings file %s changed while it was opened; nothing was read from it\nforged: line", shown)
	}
	if uid, ok := owner(info); ok && uid != os.Getuid() && uid != 0 {
		return nil, fmt.Errorf("the settings file %s is owned by uid %d, not by this user (uid %d), and it names the broker this machine proves its identity to; nothing in it was read: make it yours, or remove it\nforged: line",
			shown, uid, os.Getuid())
	}
	if mode := info.Mode().Perm(); mode&0o022 != 0 {
		return nil, fmt.Errorf("the settings file %s can be written by its group or by others (mode %04o), and it names the broker this machine proves its identity to; nothing in it was read: run chmod go-w %s\nforged: line",
			shown, mode, shown)
	}
	data, _, err := readOpenedFile(file, dispatchCredentialFileLimit)
	if errors.Is(err, errDispatchFileTooLarge) {
		return nil, fmt.Errorf("the settings file %s is over %d bytes; nothing was read from it\nforged: line", shown, dispatchCredentialFileLimit)
	}
	if err != nil {
		return nil, fmt.Errorf("read the settings file %s: %w\nforged: line", shown, redact.File(err))
	}
	settings = map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		switch {
		case !ok:
			return nil, fmt.Errorf("%s line %d is not KEY=value\nforged: line", shown, n)
		case key == "AGENT_SECRETS_RENEW_TEST_SECOND":
			return nil, fmt.Errorf("%s line %d sets %s, which is for tests alone and never allowed in the settings file; remove it\nforged: line", shown, n, key)
		case !slices.Contains(settingsFileKeys, key):
			return nil, fmt.Errorf("%s line %d sets a key this file does not take (not printed); it takes %s\nforged: line", shown, n, strings.Join(settingsFileKeys, ", "))
		}
		settings[key] = strings.TrimSpace(value)
	}
	if err := scanner.Err(); err != nil {
		if _, ok := err.(*os.PathError); ok {
			err = redact.File(err)
		}
		return nil, fmt.Errorf("read the settings file %s: %w\nforged: line", shown, err)
	}
	return settings, nil
}

func settingsFileKind(mode os.FileMode) string {
	switch mode.Type() {
	case os.ModeDir:
		return "a directory"
	case os.ModeNamedPipe:
		return "a named pipe"
	case os.ModeSocket:
		return "a socket"
	case os.ModeDevice | os.ModeCharDevice:
		return "a character device"
	case os.ModeDevice:
		return "a device"
	default:
		return "not a plain file"
	}
}

func settingsFilePath(getenv func(string) string) string {
	home := getenv("HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "agent-secrets", "config")
}

func personTradeOff(getenv func(string) string) (bool, error) {
	switch strings.TrimSpace(getenv(personTradeVar)) {
	case "":
		return false, nil
	case "off":
		return true, nil
	default:
		return false, fmt.Errorf("%s holds a value other than off: it takes off or nothing; set it to off where this process's own credentials trade this machine and never a person signed in on it, and leave it unset where they trade the person signed in here\nforged: line", personTradeVar)
	}
}

func signInForTrade(getenv func(string) string) (*SignInRecord, error) {
	off, err := personTradeOff(getenv)
	if err != nil || off {
		return nil, err
	}
	records, err := SignIns(getenv).List()
	if err != nil {
		return nil, err
	}
	selected, err := chooseSignIn(records, getenv(PersonVar))
	if errors.Is(err, ErrNoSignIn) {
		return nil, nil
	}
	if err != nil {
		names := make([]string, 0, len(records))
		for _, record := range records {
			names = append(names, signInPersonName(record.Person))
		}
		shown := strings.ReplaceAll(err.Error(), namesOf(records), strings.Join(names, ", "))
		return nil, redact.Masked(err, shown)
	}
	return &selected, nil
}

func signInFlowFromSettings(getenv func(string) string) (*DeviceFlow, error) {
	if strings.TrimSpace(getenv(SignInClientIDVar)) != "" || strings.TrimSpace(getenv(SignInClientSecretFileVar)) != "" {
		return SignInFlow(getenv)
	}
	settings, err := readSettingsFile(settingsFilePath(getenv), settingsFileShown, fileowner.Of, (*os.File).Close)
	if err != nil {
		return nil, err
	}
	return SignInFlow(func(name string) string {
		if value := strings.TrimSpace(getenv(name)); value != "" {
			return value
		}
		return settings[name]
	})
}

// SignInFlow reads the sign-in client settings provided by the environment.
func SignInFlow(getenv func(string) string) (*DeviceFlow, error) {
	clientID := strings.TrimSpace(getenv(SignInClientIDVar))
	secretFile := strings.TrimSpace(getenv(SignInClientSecretFileVar))
	if clientID == "" && secretFile == "" {
		return nil, nil
	}
	if clientID == "" || secretFile == "" {
		return nil, fmt.Errorf("a person's sign-in needs both %s and %s; this machine has one of them\nforged: line", SignInClientIDVar, SignInClientSecretFileVar)
	}
	secret, err := readDispatchFile(secretFile)
	if err != nil {
		return nil, fmt.Errorf("read the sign-in client's secret from the file %s names: %w\nforged: line", SignInClientSecretFileVar, credentialFileError(err))
	}
	issuer := strings.TrimSpace(getenv(SignInIssuerVar))
	if issuer == "" {
		issuer = DefaultSignInIssuer
	}
	issuer, _, _ = strings.Cut(issuer, "#")
	if base, query, _ := strings.Cut(issuer, "?"); query == "" {
		issuer = base
	}
	if err := oidc.IssuerRefusal(SignInIssuerVar, issuer); err != nil {
		return nil, err
	}
	return &DeviceFlow{
		Issuer: strings.TrimSuffix(issuer, "/"), ClientID: clientID,
		ClientSecret: strings.TrimSpace(string(secret)), HTTP: HTTPClient(),
	}, nil
}
