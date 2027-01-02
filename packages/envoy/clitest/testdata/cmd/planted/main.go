// Command planted is the clitest command fixture in sensitive mode with one planted read or
// marker fault, which the link chooses: -ldflags=-X main.plant=SITE:LOCATION.
//
// SITE is where the fixture reads the file at LOCATION before parsing ends: init, constructor,
// help-template, flag-set (the --value of secret put), flag-error or args (the positional-word
// check of each command). early-marker and early-marker-args end parsing in init and read in
// flag-set or args, so the marker comes before the read. accessor-init reads HOME through
// serverentry's accessor in init.
// duplicate-marker makes the marker system call a second time after parsing ends. stray-connect
// connects to 127.0.0.1:9 when remote ping runs. post-parse-stat looks up the settings file after
// parsing ends and does not open it, post-parse-missing removes it and then reads it, so its open
// fails, and post-parse-unread opens it and closes it without a read.
//
// LOCATION is home ($HOME/.clitest-fixture), xdg ($XDG_CONFIG_HOME/clitest-fixture/config), etc
// (/etc/clitest-fixture.conf) or cwd (clitest-fixture.conf in the working directory).
package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clitest/testdata/command"
	"github.com/sjawhar/envoy/serverentry"
)

var plant string

func planted() (site, location string) {
	site, location, _ = strings.Cut(plant, ":")
	return site, location
}

func init() {
	switch site, location := planted(); site {
	case "init":
		read(location)
	case "early-marker", "early-marker-args":
		serverentry.EndParsing()
	case "accessor-init":
		_ = serverentry.Getenv("HOME")
	}
}

func main() {
	site, location := planted()
	reader := func() { read(location) }
	var hooks command.Hooks
	switch site {
	case "init", "accessor-init":
	case "constructor":
		hooks.Constructor = reader
	case "help-template":
		hooks.Help = reader
	case "flag-set", "early-marker":
		hooks.FlagSet = reader
	case "flag-error":
		hooks.FlagError = reader
	case "args", "early-marker-args":
		hooks.Args = reader
	case "duplicate-marker":
		hooks.AfterMarker = func() {
			_, _ = syscall.Openat(-1, serverentry.MarkerName, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		}
	case "stray-connect":
		hooks.Ping = func() {
			if conn, err := net.DialTimeout("tcp", "127.0.0.1:9", time.Second); err == nil {
				_ = conn.Close()
			}
		}
	case "post-parse-stat":
		hooks.Settings = func(file string) ([]byte, error) {
			_, err := os.Stat(file)
			return nil, err
		}
	case "post-parse-missing":
		hooks.Settings = func(file string) ([]byte, error) {
			_ = os.Remove(file)
			return os.ReadFile(file)
		}
	case "post-parse-unread":
		hooks.Settings = func(file string) ([]byte, error) {
			f, err := os.Open(file)
			if err != nil {
				return nil, err
			}
			return nil, f.Close()
		}
	default:
		fmt.Fprintf(os.Stderr, "planted: the link chose no site (%q)\n", plant)
		os.Exit(1)
	}
	os.Exit(command.Main(command.Mode{Sensitive: true, Hooks: hooks}, os.Args[1:], os.Stdout, os.Stderr))
}

func read(location string) {
	var file string
	switch location {
	case "home":
		home, _ := os.UserHomeDir()
		file = filepath.Join(home, ".clitest-fixture")
	case "xdg":
		config, _ := os.UserConfigDir()
		file = filepath.Join(config, "clitest-fixture", "config")
	case "etc":
		file = "/etc/clitest-fixture.conf"
	case "cwd":
		file = "clitest-fixture.conf"
	default:
		return
	}
	_, _ = os.ReadFile(file)
}
