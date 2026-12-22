// Command ghshim is the gh the answer loop's proof names as the daemon's gh (LEGION_GH_PATH): it runs
// the real gh, sent to the stand-in GitHub's socket (githubtest.World), through gh's own
// http_unix_socket setting.
//
// It reads ghshim.json beside its own executable ({"gh": the real gh, "socket": the World's socket},
// githubtest.ShimConfig), makes a private copy of the gh configuration directory GH_CONFIG_DIR names,
// beside itself — config.yml copied with http_unix_socket set to the socket, every other entry
// (hosts.yml among them) linked — points GH_CONFIG_DIR at the copy, and execs the real gh with its own
// arguments. gh then sends every request as plain HTTP over that socket, with the real Host header
// and the token the daemon wrote, and the directory the daemon wrote is left as it wrote it. No
// product code changes for the stand-in: the daemon runs this program as the gh it was named.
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

// withSocket is the text of a config.yml with its top-level http_unix_socket line, where it has one,
// replaced by one naming socket.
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
