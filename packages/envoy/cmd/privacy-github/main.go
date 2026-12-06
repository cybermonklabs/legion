//go:build privacyharness

// privacy-github is built by the process harness, never by a release target.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/sjawhar/envoy/internal/testprivacy"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) > 1 && os.Args[1] == "token-command" {
		flags := flag.NewFlagSet("token-command", flag.ContinueOnError)
		file := flags.String("file", "", "private inventory JSON")
		app := flags.String("app", "", "fixture App name")
		if err := flags.Parse(os.Args[2:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *file == "" || *app == "" {
			return errors.New("token-command needs --file and --app")
		}
		return testprivacy.WriteRelease(os.Stdout, *file, *app, os.Getenv("LEGION_GITHUB_OWNER"), os.Getenv("LEGION_GITHUB_READ_ONLY"))
	}
	flags := flag.NewFlagSet("privacy-github", flag.ContinueOnError)
	configFile := flags.String("config", "", "owner-only configuration JSON")
	readyFile := flags.String("ready-file", "", "owner-only ready JSON path")
	systemCA := flags.String("system-ca-file", "", "new .crt path in the disposable Job's system CA directory")
	apiFD := flags.Int("api-fd", -1, "inherited API listener descriptor")
	gitFD := flags.Int("git-fd", -1, "inherited git listener descriptor")
	proxyFD := flags.Int("proxy-fd", -1, "inherited CONNECT listener descriptor")
	controlFD := flags.Int("control-fd", -1, "inherited control listener descriptor")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *configFile == "" || !filepath.IsAbs(*readyFile) {
		return errors.New("privacy-github needs --config and an absolute --ready-file")
	}
	config, err := testprivacy.ReadConfig(*configFile)
	if err != nil {
		return err
	}
	var held []net.Listener
	defer func() {
		for _, l := range held {
			_ = l.Close()
		}
	}()
	listener := func(fd int) (net.Listener, error) {
		if fd < 0 {
			return nil, nil
		}
		file := os.NewFile(uintptr(fd), "fixture-held-"+strconv.Itoa(fd))
		defer file.Close()
		l, err := net.FileListener(file)
		if err == nil {
			held = append(held, l)
		}
		return l, err
	}
	api, err := listener(*apiFD)
	if err != nil {
		return err
	}
	git, err := listener(*gitFD)
	if err != nil {
		return err
	}
	proxy, err := listener(*proxyFD)
	if err != nil {
		return err
	}
	control, err := listener(*controlFD)
	if err != nil {
		return err
	}
	peer, err := testprivacy.Start(config, testprivacy.Listeners{API: api, Git: git, Proxy: proxy, Control: control})
	held = nil // Start owns every supplied listener, even on failure.
	if err != nil {
		return err
	}
	defer peer.Close()
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(stopped)
	if *systemCA != "" {
		if err = peer.InstallCA(*systemCA); err != nil {
			return err
		}
		// The Job is disposable. Add just this run's CA; never install a host key,
		// a fixture credential, or a permanent trust bypass in the image.
		cmd := exec.Command("update-ca-certificates")
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err = cmd.Run(); err != nil {
			return errors.New("install fixture system CA failed")
		}
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	commands := map[string]string{}
	for _, app := range config.Apps {
		path, e := peer.TokenCommand(app.Name, binary)
		if e != nil {
			return e
		}
		commands[app.Name] = path
	}
	ready := struct {
		testprivacy.Ready
		TokenCommands map[string]string `json:"token_commands"`
	}{peer.Ready(), commands}
	body, err := json.Marshal(ready)
	if err != nil {
		return err
	}
	if err = publishReady(*readyFile, append(body, '\n')); err != nil {
		return err
	}
	// Stdout is JSONL only. The ready record contains paths and socket addresses,
	// not the contents of any private file.
	if err = json.NewEncoder(os.Stdout).Encode(map[string]any{"kind": "ready", "peer": "github", "ready": ready}); err != nil {
		return err
	}
	<-stopped
	peer.Close()
	return peer.Err()
}

func publishReady(path string, body []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".github-ready-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(body)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// Publishing is atomic and never replaces a different process's ready file.
	return os.Link(file.Name(), path)
}
