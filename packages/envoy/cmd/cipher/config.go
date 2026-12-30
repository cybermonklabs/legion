package main

import (
	"os"
	"os/user"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

var clientConfig map[string]string

var passwdHome = func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.HomeDir
}

func homeGetenv(name string) string {
	value := os.Getenv(name)
	if value == "" && name == "HOME" {
		return passwdHome()
	}
	return value
}

func loadClientConfig() error {
	var err error
	clientConfig, err = cipherclient.ReadSettingsFile(homeGetenv, fileOwner)
	return err
}

func clientGetenv(name string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return clientConfig[name]
}
