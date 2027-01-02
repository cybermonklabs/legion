//go:build actorjobs

package actorjobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	actorRootEnv  = "ACTORJOBS_ACTOR_ROOT"
	actorImageEnv = "ACTORJOBS_ACTOR_IMAGE"
	imageProbeEnv = "ACTORJOBS_IMAGE_PROBE"
)

type imageBind struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type imageFile struct {
	Target string `json:"target"`
	Body   string `json:"body"`
	Mode   uint32 `json:"mode"`
}

type imagePlan struct {
	Root  string      `json:"root"`
	Binds []imageBind `json:"binds"`
	Files []imageFile `json:"files"`
	Dirs  []string    `json:"dirs"`
	Argv  []string    `json:"argv"`
	Env   []string    `json:"env"`
	Dir   string      `json:"dir"`
}

type actorIdentity struct {
	Atespace, Name, UID, Volume, Share, Metadata string
}

func readActorIdentity() (actorIdentity, error) {
	id := actorIdentity{Volume: os.Getenv("ATEFAKE_VOLUME"), Share: os.Getenv("ATEFAKE_SHARE"), Metadata: os.Getenv("ATEFAKE_METADATA")}
	if id.Share == "" || id.Metadata == "" {
		return id, errors.New("ATEFAKE_SHARE and ATEFAKE_METADATA are unset: atefake starts this helper as an actor's PID 1")
	}
	for name, target := range map[string]*string{"atespace": &id.Atespace, "actor-name": &id.Name, "actor-uid": &id.UID} {
		raw, err := os.ReadFile(filepath.Join(id.Metadata, name))
		if err != nil {
			return id, err
		}
		*target = strings.TrimSpace(string(raw))
	}
	return id, nil
}

func actorRootMain() int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, "actorjobs actor root: "+format+"\n", args...)
		return 70
	}
	id, err := readActorIdentity()
	if err != nil {
		return fail("%v", err)
	}
	query := url.Values{"template": {os.Getenv(actorTemplateEnv)}, "atespace": {id.Atespace}, "name": {id.Name}, "uid": {id.UID}, "volume": {id.Volume}, "share": {id.Share}, "metadata": {id.Metadata}}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Get(os.Getenv(actorRootEnv) + "/image?" + query.Encode())
	if err != nil {
		return fail("ask the harness for %s/%s's image: %v", id.Atespace, id.Name, err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		return fail("the harness refused %s/%s's image (%s, %v): %s", id.Atespace, id.Name, resp.Status, err, body)
	}
	planFile := filepath.Join(id.Share, "image-plan.json")
	if err := os.WriteFile(planFile, body, 0o600); err != nil {
		return fail("%v", err)
	}
	child := imageCommand(planFile)
	child.Stdin, child.Stdout, child.Stderr = nil, os.Stdout, os.Stderr
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2)
	if err := child.Start(); err != nil {
		return fail("start %s/%s's PID 1 in its own user, mount and PID namespaces: %v", id.Atespace, id.Name, err)
	}
	_ = os.WriteFile(filepath.Join(id.Share, "launcher.pid"), []byte(strconv.Itoa(child.Process.Pid)+"\n"), 0o600)
	fmt.Fprintf(os.Stderr, "actorjobs actor root: %s/%s's PID 1 is host PID %d under root helper PID %d\n", id.Atespace, id.Name, child.Process.Pid, os.Getpid())
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	for {
		select {
		case sig := <-signals:
			fmt.Fprintf(os.Stderr, "actorjobs actor root: forward %s to host PID %d\n", sig, child.Process.Pid)
			_ = child.Process.Signal(sig)
		case err := <-done:
			var exit *exec.ExitError
			switch {
			case err == nil:
				return 0
			case errors.As(err, &exit):
				if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					fmt.Fprintf(os.Stderr, "actorjobs actor root: PID 1 ended by %s\n", status.Signal())
					return 128 + int(status.Signal())
				}
				return exit.ExitCode()
			default:
				return fail("wait for PID 1: %v", err)
			}
		}
	}
}

func imageCommand(planFile string) *exec.Cmd {
	child := exec.Command(os.Args[0])
	child.Env = []string{actorImageEnv + "=" + planFile, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	child.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	return child
}

func imageProbeMain() int {
	say := func(key, value string) { fmt.Printf("%s=%s\n", key, strings.ReplaceAll(value, "\n", `\n`)) }
	result := func(err error) string {
		if err != nil {
			return err.Error()
		}
		return "ok"
	}
	stage := os.Getenv(imageProbeEnv)
	say(stage+"-pid", strconv.Itoa(os.Getpid()))
	if status, err := os.ReadFile("/proc/self/status"); err != nil {
		say(stage+"-status", err.Error())
	} else {
		for _, line := range strings.Split(string(status), "\n") {
			if key, value, ok := strings.Cut(line, ":"); ok && key == "Uid" {
				say(stage+"-uid", strings.Join(strings.Fields(value), " "))
			}
		}
	}
	if stage == "role" {
		say("role-proc", result(syscall.Mount("proc", "/proc", "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "")))
		say("role-overlay", result(probeOverlay("/legion/.probe")))
		return 0
	}
	file, err := os.ReadFile("/opt/actorjobs/probe")
	say("pid1-file", cmpOr(strings.TrimSpace(string(file)), result(err)))
	hosts, err := os.ReadFile("/etc/hosts")
	say("pid1-hosts", cmpOr(strings.TrimSpace(string(hosts)), result(err)))
	say("pid1-volume-write", result(os.WriteFile("/legion/written", []byte("pid1\n"), 0o644)))
	if _, err := os.Stat("/.oldroot"); errors.Is(err, os.ErrNotExist) {
		say("pid1-oldroot", "absent")
	} else {
		say("pid1-oldroot", result(err))
	}
	role := exec.Command("/proc/self/exe")
	role.Env = []string{imageProbeEnv + "=role"}
	role.Stdout, role.Stderr = os.Stdout, os.Stderr
	role.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	say("role-run", result(role.Run()))
	return 0
}

func probeOverlay(dir string) error {
	layer, lower, merged := filepath.Join(dir, "layer"), filepath.Join(dir, "lower"), filepath.Join(dir, "merged")
	for _, path := range []string{layer, lower, merged} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(lower, "kept"), []byte("lower\n"), 0o644); err != nil {
		return err
	}
	if err := syscall.Mount("tmpfs", layer, "tmpfs", 0, "size=1m,mode=0755"); err != nil {
		return fmt.Errorf("mount the layer's tmpfs: %w", err)
	}
	upper, work := filepath.Join(layer, "upper"), filepath.Join(layer, "work")
	for _, path := range []string{upper, work} {
		if err := os.Mkdir(path, 0o755); err != nil {
			return err
		}
	}
	options := "lowerdir=" + lower + ",upperdir=" + upper + ",workdir=" + work + ",userxattr"
	if err := syscall.Mount("overlay", merged, "overlay", 0, options); err != nil {
		return fmt.Errorf("mount an overlay with %s: %w", options, err)
	}
	if err := os.WriteFile(filepath.Join(merged, "kept"), []byte("upper\n"), 0o644); err != nil {
		return fmt.Errorf("write through the overlay: %w", err)
	}
	if raw, err := os.ReadFile(filepath.Join(lower, "kept")); err != nil || string(raw) != "lower\n" {
		return fmt.Errorf("a write through the overlay reached its lower directory: %q, %v", raw, err)
	}
	return nil
}

func actorImageMain() int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, "actorjobs actor image: "+format+"\n", args...)
		return 71
	}
	if os.Getpid() != 1 {
		return fail("the image's first process is PID %d of its namespace, want 1", os.Getpid())
	}
	raw, err := os.ReadFile(os.Getenv(actorImageEnv))
	if err != nil {
		return fail("%v", err)
	}
	var plan imagePlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return fail("%v", err)
	}
	if err := layImage(plan); err != nil {
		return fail("%v", err)
	}
	if err := os.Chdir(cmpOr(plan.Dir, "/")); err != nil {
		return fail("%v", err)
	}
	if len(plan.Argv) == 0 {
		return fail("the plan names no PID 1 command")
	}
	path := plan.Argv[0]
	if !strings.Contains(path, "/") {
		if path, err = exec.LookPath(path); err != nil {
			return fail("%v", err)
		}
	}
	fmt.Fprintf(os.Stderr, "%s, laid out at %s: exec %q\n", pidOneLine, plan.Root, plan.Argv)
	return fail("exec %s: %v", path, syscall.Exec(path, plan.Argv, plan.Env))
}

func layImage(plan imagePlan) error {
	root := plan.Root
	step := func(what string, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}
	if err := step("make / private", syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, "")); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if err := step("mount the new root", syscall.Mount("tmpfs", root, "tmpfs", 0, "mode=0755")); err != nil {
		return err
	}
	if err := syscall.Mount("", root, "", syscall.MS_UNBINDABLE, ""); err != nil && !errors.Is(err, syscall.EINVAL) {
		return fmt.Errorf("make the new root unbindable: %w", err)
	}
	entries, err := os.ReadDir("/")
	if err != nil {
		return err
	}
	holdsRoot := func(e os.DirEntry) int {
		if strings.HasPrefix(root, "/"+e.Name()+"/") {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(entries, func(a, b os.DirEntry) int { return holdsRoot(a) - holdsRoot(b) })
	for _, entry := range entries {
		name := entry.Name()
		target := filepath.Join(root, name)
		switch {
		case name == "proc" || name == "opt" || name == "run" || name == "home" || name == "legion" || name == "lost+found":
			continue
		case entry.Type()&os.ModeSymlink != 0:
			link, err := os.Readlink("/" + name)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, target); err != nil {
				return err
			}
		case entry.IsDir():
			if err := os.Mkdir(target, 0o755); err != nil {
				return err
			}
			if err := step("bind /"+name, syscall.Mount("/"+name, target, "", syscall.MS_BIND|syscall.MS_REC, "")); err != nil {
				return err
			}
		}
	}
	for _, dir := range []string{"proc", "opt", "run", "home", "legion"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return err
		}
	}
	if err := step("mount /proc", syscall.Mount("proc", filepath.Join(root, "proc"), "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "")); err != nil {
		return err
	}
	for _, dir := range []string{"opt", "run", "home"} {
		if err := step("mount /"+dir, syscall.Mount("tmpfs", filepath.Join(root, dir), "tmpfs", 0, "mode=0755")); err != nil {
			return err
		}
	}
	for _, dir := range plan.Dirs {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return err
		}
	}
	for _, file := range plan.Files {
		target := filepath.Join(root, file.Target)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(file.Body), os.FileMode(cmpOr(file.Mode, 0o644))); err != nil {
			return err
		}
	}
	for _, bind := range plan.Binds {
		info, err := os.Stat(bind.Source)
		if err != nil {
			return fmt.Errorf("bind %s: %w", bind.Target, err)
		}
		target := filepath.Join(root, bind.Target)
		if info.IsDir() {
			err = os.MkdirAll(target, 0o755)
		} else if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
			if _, statErr := os.Stat(target); errors.Is(statErr, os.ErrNotExist) {
				err = os.WriteFile(target, nil, 0o644)
			}
		}
		if err != nil {
			return fmt.Errorf("make the mount point %s: %w", bind.Target, err)
		}
		if err := step("bind "+bind.Source+" at "+bind.Target, syscall.Mount(bind.Source, target, "", syscall.MS_BIND|syscall.MS_REC, "")); err != nil {
			return err
		}
	}
	if err := os.Chdir(root); err != nil {
		return err
	}
	if err := os.Mkdir(".oldroot", 0o700); err != nil {
		return err
	}
	if err := step("pivot_root", syscall.PivotRoot(".", ".oldroot")); err != nil {
		return err
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	if err := step("detach the old root", syscall.Unmount("/.oldroot", syscall.MNT_DETACH)); err != nil {
		return err
	}
	return os.Remove("/.oldroot")
}

func cmpOr[T comparable](values ...T) T {
	var zero T
	for _, v := range values {
		if v != zero {
			return v
		}
	}
	return zero
}
