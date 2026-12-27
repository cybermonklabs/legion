package codexacp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const (
	homeGuide     = "AGENTS.md"
	guideMaxBytes = 32 << 10
)

// enterCheckout readies home for a session in the checkout at dir, which must happen before Codex opens the session
// there. It records that Codex loads no settings from the checkout: the adapter trusts a directory that has no
// recorded decision, and a trusted checkout's .codex/config.toml can replace the legion MCP server, the compaction
// text and the sandbox. Codex also skips an untrusted checkout's own AGENTS.md, so home gets a copy, which Codex
// always reads. Codex still loads the checkout's skills.
func enterCheckout(home, dir string) error {
	if !filepath.IsAbs(home) || !filepath.IsAbs(dir) {
		return errors.New("a Codex session needs an absolute home and an absolute directory")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return fmt.Errorf("open the private Codex home: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := distrust(root, dir); err != nil {
		return err
	}
	guide, err := checkoutGuide(dir)
	if err != nil {
		return err
	}
	if len(guide) == 0 {
		if err := root.Remove(homeGuide); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove the last checkout's guide from the Codex home: %w", err)
		}
		return nil
	}
	if err := replacePrivateFile(root, homeGuide, guide); err != nil {
		return fmt.Errorf("copy the checkout's guide to the Codex home: %w", err)
	}
	return nil
}

func distrust(root *os.Root, dir string) error {
	config, err := root.ReadFile("config.toml")
	if err != nil {
		return fmt.Errorf("read the Codex configuration: %w", err)
	}
	quoted, err := json.Marshal(dir)
	if err != nil {
		return err
	}
	table := "[projects." + string(quoted) + "]\ntrust_level = "
	untrusted, trusted := []byte(table+"\"untrusted\"\n"), []byte(table+"\"trusted\"\n")
	switch {
	case bytes.Contains(config, untrusted):
		return nil
	case bytes.Contains(config, trusted):
		config = bytes.Replace(config, trusted, untrusted, 1)
	default:
		config = append(append(config, '\n'), untrusted...)
	}
	if err := replacePrivateFile(root, "config.toml", config); err != nil {
		return fmt.Errorf("record the Codex trust decision for the checkout: %w", err)
	}
	return nil
}

func checkoutGuide(dir string) ([]byte, error) {
	checkout, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the checkout: %w", err)
	}
	defer func() { _ = checkout.Close() }()
	for _, name := range []string{"AGENTS.override.md", "AGENTS.md"} {
		if guide, ok := regularFile(checkout, name); ok {
			return guide, nil
		}
	}
	return nil, nil
}

func regularFile(root *os.Root, name string) ([]byte, bool) {
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer func() { _ = file.Close() }()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(file, guideMaxBytes))
	return data, err == nil
}
