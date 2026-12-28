package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "ghshim: %v\n", err)
		os.Exit(2)
	}
}

func run() error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this executable: %w", err)
	}
	dir := filepath.Dir(self)
	raw, err := os.ReadFile(filepath.Join(dir, "ghshim.json"))
	if err != nil {
		return fmt.Errorf("read the ghshim.json beside this executable: %w", err)
	}
	var config struct {
		GH     string `json:"gh"`
		Socket string `json:"socket"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return fmt.Errorf("decode %s: %w", filepath.Join(dir, "ghshim.json"), err)
	}
	if config.GH == "" || config.Socket == "" {
		return fmt.Errorf("%s names no gh or no socket: %s", filepath.Join(dir, "ghshim.json"), raw)
	}
	source := os.Getenv("GH_CONFIG_DIR")
	if source == "" {
		return errors.New("GH_CONFIG_DIR is unset: the daemon's gh tool names the gh directory it wrote")
	}
	private, err := os.MkdirTemp(dir, "config-")
	if err != nil {
		return fmt.Errorf("make the private gh directory: %w", err)
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return fmt.Errorf("read GH_CONFIG_DIR %s: %w", source, err)
	}
	for _, entry := range entries {
		if entry.Name() == "config.yml" {
			continue
		}
		if err := os.Symlink(filepath.Join(source, entry.Name()), filepath.Join(private, entry.Name())); err != nil {
			return fmt.Errorf("link %s into the private gh directory: %w", entry.Name(), err)
		}
	}
	settings, err := os.ReadFile(filepath.Join(source, "config.yml"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", filepath.Join(source, "config.yml"), err)
	}
	if err := os.WriteFile(filepath.Join(private, "config.yml"), []byte(withSocket(string(settings), config.Socket)), 0o600); err != nil {
		return fmt.Errorf("write the private config.yml: %w", err)
	}
	if err := os.Setenv("GH_CONFIG_DIR", private); err != nil {
		return err
	}
	return syscall.Exec(config.GH, append([]string{config.GH}, os.Args[1:]...), os.Environ())
}

func withSocket(settings, socket string) string {
	var kept []string
	for _, line := range strings.Split(settings, "\n") {
		if line == "" || strings.HasPrefix(line, "http_unix_socket:") {
			continue
		}
		kept = append(kept, line)
	}
	kept = append(kept, "http_unix_socket: "+strconv.Quote(socket))
	return strings.Join(kept, "\n") + "\n"
}
