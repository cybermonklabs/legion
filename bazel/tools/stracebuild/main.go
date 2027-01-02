// Command stracebuild builds strace from its pinned source archive and patches, for the strace rule.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

func main() {
	var b build
	for name, path := range map[string]*string{
		"archive": &b.archive, "manifest": &b.manifest, "patches": &b.patches, "out": &b.out, "busybox": &b.busybox,
		"loader": &b.loader, "make": &b.make, "patch": &b.patch, "zig": &b.zig,
	} {
		flag.StringVar(path, name, "", "the path of the "+name)
	}
	flag.StringVar(&b.target, "target", "", "the zig target that strace is built for")
	flag.Parse()
	if err := b.run(); err != nil {
		fmt.Fprintln(os.Stderr, "stracebuild:", err)
		os.Exit(1)
	}
}

type build struct {
	archive, manifest, patches, out, busybox, loader, make, patch, zig, target string
}

type pin struct {
	version, digest string
	size            int64
	patches         []patchPin
}

type patchPin struct{ file, digest string }

var machines = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}

func (b build) run() (err error) {
	machine, _, _ := strings.Cut(b.target, "-")
	if machine != machines[runtime.GOARCH] {
		return fmt.Errorf("%s needs a native %s build worker, and this one is %s", b.target, machine, runtime.GOARCH)
	}
	for _, path := range []*string{&b.archive, &b.manifest, &b.patches, &b.out, &b.busybox, &b.loader, &b.make, &b.patch, &b.zig} {
		if *path, err = filepath.Abs(*path); err != nil {
			return err
		}
	}
	text, err := os.ReadFile(b.manifest)
	if err != nil {
		return err
	}
	p, err := readPin(string(text))
	if err != nil {
		return err
	}
	archive, err := verified(b.archive, p.digest)
	if err != nil {
		return err
	}
	if int64(len(archive)) != p.size {
		return fmt.Errorf("%s has %d bytes, and its pin says %d", b.archive, len(archive), p.size)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(cwd, "strace.")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	return b.compile(work, p, archive)
}

func (b build) compile(work string, p pin, archive []byte) error {
	bin := filepath.Join(work, "bin")
	for _, dir := range []string{bin, filepath.Join(work, "home"), filepath.Join(work, "tmp")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
	}
	shell := filepath.Join(bin, "sh")
	env := append(os.Environ(),
		"PATH="+bin, "HOME="+filepath.Join(work, "home"), "TMPDIR="+filepath.Join(work, "tmp"),
		"CONFIG_SHELL="+shell, "CONFIG_SITE=/dev/null", "SHELL="+shell,
		"ZIG_GLOBAL_CACHE_DIR="+filepath.Join(work, "zig-global"), "ZIG_LOCAL_CACHE_DIR="+filepath.Join(work, "zig-local"))
	step := func(dir string, stdin io.Reader, env []string, name string, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, env, stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w", cmd, err)
		}
		return nil
	}

	if err := step(work, nil, env, b.busybox, "--install", "-s", bin); err != nil {
		return err
	}
	if err := step(work, bytes.NewReader(archive), env, filepath.Join(bin, "tar"), "-xJf", "-"); err != nil {
		return err
	}
	src := filepath.Join(work, "strace-"+p.version)
	for _, pinned := range p.patches {
		patch, err := verified(filepath.Join(b.patches, pinned.file), pinned.digest)
		if err != nil {
			return err
		}
		if err := step(work, bytes.NewReader(patch), env, b.loader, b.patch,
			"--directory="+src, "-p1", "--batch", "--forward", "--fuzz=0"); err != nil {
			return fmt.Errorf("%s: %w", pinned.file, err)
		}
	}

	maker := filepath.Join(bin, "make")
	wrapper := fmt.Sprintf("#!%s\nexec %q %q \"$@\"\n", shell, b.loader, b.make)
	if err := os.WriteFile(maker, []byte(wrapper), 0o755); err != nil {
		return err
	}
	for _, helper := range []string{"generate_sen.sh", "gen_bpf_attr_check.sh", "xlat/gen.sh"} {
		if err := setInterpreter(filepath.Join(src, "src", helper), shell); err != nil {
			return err
		}
	}

	machine, _, _ := strings.Cut(b.target, "-")
	cc := b.zig + " cc -target " + b.target
	configure := slices.Concat(env, []string{
		"MAKE=" + maker, "CC=" + cc, "CC_FOR_BUILD=" + cc, "AR=" + b.zig + " ar", "RANLIB=" + b.zig + " ranlib",
		"CFLAGS=-O2 -g0 -ffile-prefix-map=" + work + "=.", "LDFLAGS=-s",
	})
	if err := step(src, nil, configure, shell, "./configure", "--build="+machine+"-unknown-linux-gnu",
		"--disable-maintainer-mode", "--enable-mpers=no", "--enable-stacktrace=no", "--with-libselinux=no",
		"--enable-bundled=yes"); err != nil {
		return err
	}
	if err := step(src, nil, env, maker, "SHELL="+shell, "MAKE="+maker, "-j2", "SUBDIRS=bundled src"); err != nil {
		return err
	}
	built, err := os.ReadFile(filepath.Join(src, "src", "strace"))
	if err != nil {
		return err
	}
	return os.WriteFile(b.out, built, 0o755)
}

func readPin(text string) (pin, error) {
	lines := bufio.NewScanner(strings.NewReader(text))
	lines.Scan()
	header := strings.Fields(lines.Text())
	if len(header) != 3 {
		return pin{}, fmt.Errorf("the manifest's first line is %q, not a version, a size and a digest", lines.Text())
	}
	size, err := strconv.ParseInt(header[1], 10, 64)
	if err != nil {
		return pin{}, err
	}
	p := pin{version: header[0], size: size, digest: header[2]}
	for lines.Scan() {
		row := strings.Fields(lines.Text())
		if len(row) != 2 || strings.Contains(row[0], "/") || strings.HasPrefix(row[0], ".") {
			return pin{}, fmt.Errorf("the manifest's line %q is not a patch's file name and a digest", lines.Text())
		}
		p.patches = append(p.patches, patchPin{file: row[0], digest: row[1]})
	}
	return p, lines.Err()
}

func verified(path, digest string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != digest {
		return nil, fmt.Errorf("%s has the SHA-256 digest %x, and its pin says %s", path, sum, digest)
	}
	return data, nil
}

func setInterpreter(path, interpreter string) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	first, rest, _ := bytes.Cut(text, []byte("\n"))
	if !bytes.HasPrefix(first, []byte("#!")) {
		return fmt.Errorf("%s starts with %q, not with an interpreter", path, first)
	}
	return os.WriteFile(path, append([]byte("#!"+interpreter+"\n"), rest...), 0o755)
}
