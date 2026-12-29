package gcp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

type gcpSource int

const (
	sourceLentToken gcpSource = iota
	sourceCredentialsFile
	sourceChosenGcloud
	sourceWellKnownFile
	sourceActiveGcloud
	sourceMetadata
)

func (s gcpSource) name() string {
	switch s {
	case sourceLentToken:
		return "CLOUDSDK_AUTH_ACCESS_TOKEN"
	case sourceCredentialsFile:
		return "GOOGLE_APPLICATION_CREDENTIALS"
	case sourceChosenGcloud:
		return "CLOUDSDK_ACTIVE_CONFIG_NAME and CLOUDSDK_CORE_ACCOUNT"
	case sourceWellKnownFile:
		return wellKnownCredentialsName()
	case sourceActiveGcloud:
		return "the active gcloud account"
	case sourceMetadata:
		return "the metadata server"
	}
	return "an unknown source"
}

func gcloudConfigDir() string {
	if dir := os.Getenv("CLOUDSDK_CONFIG"); dir != "" {
		return dir
	}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "gcloud")
		}
		return ""
	}
	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".config", "gcloud")
	}
	return ""
}

func WellKnownCredentialsFile() string {
	dir := gcloudConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "application_default_credentials.json")
}

func wellKnownCredentialsName() string {
	const file = "the well-known credentials file (application_default_credentials.json in "
	switch {
	case os.Getenv("CLOUDSDK_CONFIG") != "":
		return file + "the directory CLOUDSDK_CONFIG names)"
	case runtime.GOOS == "windows":
		return file + `%APPDATA%\gcloud)`
	default:
		return file + "$HOME/.config/gcloud)"
	}
}

func gcloudConfigurations() []string {
	dir := gcloudConfigDir()
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, "configurations"))
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutPrefix(entry.Name(), "config_"); ok && name != "" && !entry.IsDir() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func gcloudConfigurationList() string {
	if names := gcloudConfigurations(); len(names) > 0 {
		return strings.Join(names, ", ")
	}
	return "none"
}

func gcloudConfigurationAccount(name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(gcloudConfigDir(), "configurations", "config_"+name))
	if err != nil {
		return "", fmt.Errorf("read the gcloud configuration %s: %w", name, redact.File(err))
	}
	section, account := "", ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || line[0] == '#' || line[0] == ';':
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
		case section == "core":
			if i := strings.IndexAny(line, "=:"); i > 0 && strings.EqualFold(strings.TrimSpace(line[:i]), "account") {
				account = strings.TrimSpace(line[i+1:])
			}
		}
	}
	return account, nil
}

func activeGcloudConfiguration() string {
	if dir := gcloudConfigDir(); dir != "" {
		if data, err := os.ReadFile(filepath.Join(dir, "active_config")); err == nil {
			if name := strings.TrimSpace(string(data)); name != "" {
				return name
			}
		}
	}
	return "default"
}
