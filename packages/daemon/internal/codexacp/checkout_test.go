package codexacp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func enteredHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	writeFixture(t, filepath.Join(home, "config.toml"), "model = \"gpt-5.5\"\n")
	return home
}

func enter(t *testing.T, home, dir string) string {
	t.Helper()
	entered := make(chan error, 1)
	go func() { entered <- enterCheckout(home, dir) }()
	select {
	case err := <-entered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("entering the checkout never ended")
	}
	guide, err := os.ReadFile(filepath.Join(home, "AGENTS.md"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return string(guide)
}

func TestEnterCheckoutRecordsADirectoryOnce(t *testing.T) {
	t.Parallel()
	home, first, second := enteredHome(t), t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second, first} {
		enter(t, home, dir)
	}
	config, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	want := "model = \"gpt-5.5\"\n\n[projects.\"" + first + "\"]\ntrust_level = \"untrusted\"\n\n[projects.\"" + second + "\"]\ntrust_level = \"untrusted\"\n"
	if string(config) != want {
		t.Fatalf("config.toml = %q, want %q", config, want)
	}
	writeFixture(t, filepath.Join(home, "config.toml"), strings.Replace(want, `"untrusted"`, `"trusted"`, 1))
	enter(t, home, first)
	if config, err = os.ReadFile(filepath.Join(home, "config.toml")); err != nil || string(config) != want {
		t.Errorf("a checkout that Codex had trusted reads %q, %v, want %q", config, err, want)
	}
	if err := enterCheckout(home, "relative"); err == nil {
		t.Fatal("a relative directory was recorded")
	}
}

func TestEnterCheckoutCarriesTheGuideThatCodexWouldRead(t *testing.T) {
	t.Parallel()
	home, dir := enteredHome(t), t.TempDir()
	writeFixture(t, filepath.Join(dir, "AGENTS.md"), "shared guide\n")
	if got := enter(t, home, dir); got != "shared guide\n" {
		t.Fatalf("the home's guide = %q", got)
	}
	writeFixture(t, filepath.Join(dir, "AGENTS.override.md"), "local guide\n")
	if got := enter(t, home, dir); got != "local guide\n" {
		t.Errorf("with an override, the home's guide = %q", got)
	}
	if got := enter(t, home, t.TempDir()); got != "" {
		t.Errorf("a checkout with no guide kept the one of the checkout before it: %q", got)
	}
	linked := t.TempDir()
	writeFixture(t, filepath.Join(linked, "CLAUDE.md"), "linked guide\n")
	if err := os.Symlink("CLAUDE.md", filepath.Join(linked, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if got := enter(t, home, linked); got != "linked guide\n" {
		t.Errorf("a guide that links to a file beside it = %q", got)
	}
}

func TestEnterCheckoutReadsNothingOutsideTheCheckout(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	secret := filepath.Join(outside, "boot-token")
	writeFixture(t, secret, "a secret of the worker\n")
	for name, plant := range map[string]func(guide string) error{
		"an absolute link": func(guide string) error { return os.Symlink(secret, guide) },
		"a link up and out": func(guide string) error {
			return os.Symlink(filepath.Join("..", filepath.Base(outside), "boot-token"), guide)
		},
		"a link through a directory": func(guide string) error {
			return errors.Join(os.Symlink(outside, guide+".d"), os.Symlink("AGENTS.md.d/boot-token", guide))
		},
		"a named pipe with no writer": func(guide string) error { return syscall.Mkfifo(guide, 0o600) },
		"a directory":                 func(guide string) error { return os.Mkdir(guide, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home, dir := enteredHome(t), filepath.Join(filepath.Dir(outside), filepath.Base(t.TempDir())+strings.ReplaceAll(name, " ", "-"))
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := plant(filepath.Join(dir, "AGENTS.md")); err != nil {
				t.Fatal(err)
			}
			if got := enter(t, home, dir); got != "" {
				t.Fatalf("the home's guide = %q", got)
			}
		})
	}
}

func TestEnterCheckoutTakesAsMuchOfAGuideAsCodexDoes(t *testing.T) {
	t.Parallel()
	home, dir := enteredHome(t), t.TempDir()
	writeFixture(t, filepath.Join(dir, "AGENTS.md"), strings.Repeat("x", 100<<10))
	if got := enter(t, home, dir); len(got) != 32<<10 {
		t.Fatalf("the home's guide has %d bytes, and Codex reads 32768 of a project's guide", len(got))
	}
}
