//go:build e2e && linux

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

const killWorldPodRoot = `set -e
root=/mnt
mount -t tmpfs none $root
for each in /*; do
	name=${each#/}
	case $name in mnt | proc | run | home | legion) continue ;; esac
	if [ -L "$each" ]; then
		cp -P "$each" "$root/$name"
	elif [ -d "$each" ]; then
		mkdir "$root/$name"
		mount --rbind "$each" "$root/$name"
	fi
done
mkdir -p $root/proc $root/run/lock $root/home/legion $root/run/legion $root/.old
for own in gh private state agent-secrets; do mkdir "$root/run/legion/$own"; done
mkdir -m 0700 $root/run/legion/watchman
: >$root/run/legion/testpg.log
mount -t proc proc $root/proc
work=$1
image=$2
shift 2
layer() {
	for each in "$1"/*; do
		name=${each##*/}
		if [ -e "$each" ] && [ ! -e "$2/$name" ]; then ln -s "/run/image$1/$name" "$3/$name"; fi
	done
	for each in "$2"/* "$2"/.[!.]*; do
		name=${each##*/}
		if [ -d "$each" ] && [ -d "$1/$name" ]; then
			mkdir "$3/$name"
			layer "$1/$name" "$each" "$3/$name"
		elif [ -e "$each" ]; then
			ln -s "$each" "$3/$name"
		fi
	done
}
if [ -n "$image" ]; then
	mkdir -p $root/run/image/opt $root/run/image/usr $root/opt
	mount --rbind /usr $root/run/image/usr
	if [ -d /opt ]; then mount --rbind /opt $root/run/image/opt; fi
	mount -t tmpfs none $root/opt
	layer /opt "$image/opt" $root/opt
	mount -t tmpfs none $root/usr/local/bin
	layer /usr/local/bin "$image/usr/local/bin" $root/usr/local/bin
fi
while [ "$1" != -- ]; do
	at=$root$(readlink -m "$2")
	mkdir -p "$at"
	mount --bind "$1" "$at"
	if [ "$3" = ro ]; then mount -o remount,bind,ro "$at"; fi
	shift 3
done
shift
cd $root
pivot_root . .old
cd /
umount -l /.old
rmdir /.old
mkdir -p "$work"
cd "$work"
exec setpriv --ambient-caps=-all --inh-caps=-all -- "$@"`

func killWorldAgent(t *testing.T, agent string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion")
	if err := execfile.Write(path, []byte("#!/bin/sh\nsetsid sleep 100000 </dev/null >/dev/null 2>&1 &\nexec "+shellQuote(agent)+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

type killWorldPod struct {
	uid      string
	secrets  map[string]corev1.Volume
	command  []string
	mounts   []killWorldMount
	environ  []string
	starts   int
	launcher *exec.Cmd
	old      []string
	gone     bool
	lost     bool
	left     []string

	ended  bool
	killed time.Time
	pipe   string
	space  string
	below  []string
}

type killWorldMount struct{ dir, path string }

const killWorldBegan = "/kill-world/began"

type killWorldBegin struct {
	Role       claim.Role
	Generation uint64
	Old        []string
}

type killWorldHold struct{ reached, release chan struct{} }

func (w *killWorld) podReady(pod, uid string, _ map[string]string) {
	if pod != w.pod {
		return
	}
	p, err := w.makePod(pod, uid)
	if err != nil {
		w.t.Errorf("start pod %s: %v", pod, err)
		return
	}
	w.mu.Lock()
	if old := w.running; old != nil {
		w.t.Logf("%s pod %s starts; the pod before it is %s, gone %t", time.Now().UTC().Format(time.TimeOnly), uid, old.uid, old.gone)
	}
	w.running = p
	w.pods = append(w.pods, p)
	w.mu.Unlock()
	w.waiting.Add(1)
	go func() {
		defer w.waiting.Done()
		w.runLauncher(p)
		w.mu.Lock()
		p.ended = true
		w.mu.Unlock()
	}()
}

func (w *killWorld) makePod(pod, uid string) (*killWorldPod, error) {
	w.kube.mu.Lock()
	body, err := json.Marshal(w.kube.objects["pods"][pod]["spec"])
	w.kube.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var spec corev1.PodSpec
	if err := json.Unmarshal(body, &spec); err != nil {
		return nil, err
	}
	at := slices.IndexFunc(spec.Containers, func(c corev1.Container) bool { return c.Name == runtime.IssuePodContainer })
	if at < 0 || spec.RestartPolicy != corev1.RestartPolicyAlways {
		return nil, fmt.Errorf("its containers are %+v with restart policy %q; want a container %s that starts again", spec.Containers, spec.RestartPolicy, runtime.IssuePodContainer)
	}
	container := spec.Containers[at]
	if len(container.Args) > 0 || len(container.VolumeDevices) > 0 || !slices.Contains(container.Command, "--roles-dir") {
		return nil, fmt.Errorf("its container is %+v; want a launcher with --roles-dir, without arguments or block devices", container)
	}
	p := &killWorldPod{uid: uid, secrets: map[string]corev1.Volume{}, environ: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + launcher.Home}}
	for _, variable := range container.Env {
		value := kubeletRead(variable.Value)
		if from := variable.ValueFrom; from != nil {
			if from.FieldRef == nil || from.FieldRef.FieldPath != "metadata.uid" {
				return nil, fmt.Errorf("its variable %s comes from %+v, which this world does not read", variable.Name, from)
			}
			value = uid
		}
		p.environ = append(p.environ, variable.Name+"="+value)
	}
	p.command = []string{"--user", "--map-current-user", "--keep-caps", "--mount", "--pid", "--fork", "--kill-child",
		"sh", "-c", killWorldPodRoot, "sh", container.WorkingDir, w.image()}
	slices.SortFunc(container.VolumeMounts, func(a, b corev1.VolumeMount) int { return strings.Compare(a.MountPath, b.MountPath) })
	for _, mount := range container.VolumeMounts {
		from := slices.IndexFunc(spec.Volumes, func(v corev1.Volume) bool { return v.Name == mount.Name })
		if from < 0 {
			return nil, fmt.Errorf("its mount %s names no volume", mount.Name)
		}
		dir, err := w.makeVolume(p, spec.Volumes[from])
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(dir, mount.SubPath)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		mode := "rw"
		if mount.ReadOnly {
			mode = "ro"
		}
		p.command = append(p.command, dir, mount.MountPath, mode)
		p.mounts = append(p.mounts, killWorldMount{dir, mount.MountPath})
		if mount.MountPath == sandbox.RolesDir {
			for i, arg := range container.Command[1:] {
				if container.Command[i] == "--role" {
					w.agents.setPrivate(w.key, arg, filepath.Join(dir, arg, launcher.RolePrivateDir))
				}
			}
		}
	}
	p.command = append(p.command, "--", w.legion)
	for _, arg := range container.Command[1:] {
		p.command = append(p.command, kubeletRead(arg))
	}
	return p, nil
}

func kubeletRead(text string) string { return strings.ReplaceAll(text, "$$", "$") }

func (w *killWorld) makeVolume(p *killWorldPod, volume corev1.Volume) (string, error) {
	dir := filepath.Join(w.disk, p.uid, volume.Name)
	switch {
	case volume.PersistentVolumeClaim != nil:
		return filepath.Join(w.disk, "claims", volume.PersistentVolumeClaim.ClaimName), nil
	case volume.EmptyDir != nil, volume.Ephemeral != nil:
		return dir, nil
	case volume.Secret != nil, volume.Projected != nil:
		p.secrets[dir] = volume
		return dir, w.fillVolume(p.uid, dir, volume)
	}
	return "", fmt.Errorf("its volume %s is %+v, which this world does not make", volume.Name, volume.VolumeSource)
}

func (w *killWorld) fillVolume(uid, dir string, volume corev1.Volume) error {
	var failed []error
	var sources []corev1.SecretProjection
	if secret := volume.Secret; secret != nil {
		sources = append(sources, corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: secret.SecretName}, Items: secret.Items})
	} else {
		for _, source := range volume.Projected.Sources {
			switch {
			case source.Secret != nil:
				sources = append(sources, *source.Secret)
			case source.ServiceAccountToken != nil:
				failed = append(failed, w.writeProjected(filepath.Join(dir, source.ServiceAccountToken.Path), []byte(killWorldPodToken(uid))))
			default:
				return fmt.Errorf("its volume %s projects %+v, which this world does not make", volume.Name, source)
			}
		}
	}
	for _, source := range sources {
		w.kube.mu.Lock()
		data := secretData(w.kube.objects["secrets"][source.Name])
		w.kube.mu.Unlock()
		if len(source.Items) == 0 {
			failed = append(failed, fmt.Errorf("its volume %s takes the whole secret %s, which this world does not make", volume.Name, source.Name))
		}
		for _, item := range source.Items {
			body, ok := data[item.Key]
			if !ok {
				failed = append(failed, fmt.Errorf("the secret %s of its volume %s holds no %s", source.Name, volume.Name, item.Key))
				continue
			}
			failed = append(failed, w.writeProjected(filepath.Join(dir, item.Path), body))
		}
	}
	return errors.Join(failed...)
}

func (w *killWorld) writeProjected(path string, body []byte) error {
	whole := path + ".new"
	return errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(whole, body, 0o600), os.Rename(whole, path))
}

func (w *killWorld) secretWritten(pod, slot string, _ map[string][]byte) {
	w.mu.Lock()
	p := w.running
	w.mu.Unlock()
	if pod != w.pod || p == nil {
		return
	}
	for dir, volume := range p.secrets {
		if err := w.fillVolume(p.uid, dir, volume); err != nil {
			_, _ = fmt.Fprintf(w.dirs.logs, "the volume %s after the write for %s: %v\n", volume.Name, slot, err)
		}
	}
}

func (w *killWorld) runLauncher(p *killWorldPod) {
	for {
		w.mu.Lock()
		if p.gone {
			w.mu.Unlock()
			return
		}
		process := exec.Command("unshare", p.command...)
		process.Dir, process.Env, process.Stdout, process.Stderr = w.disk, p.environ, w.dirs.logs, w.dirs.logs
		process.WaitDelay = 5 * time.Second
		p.old = living(w.watched)
		if err := process.Start(); err != nil {
			w.mu.Unlock()
			w.t.Error(err)
			return
		}
		p.starts++
		p.launcher = process
		p.pipe, _ = os.Readlink(fmt.Sprintf("/proc/%d/fd/1", process.Process.Pid))
		w.mu.Unlock()
		waited := process.Wait()
		w.tellWhatOutlived(p, waited)
		_, _ = fmt.Fprintf(w.dirs.logs, "the launcher of pod %s ended: %v\n", p.uid, process.ProcessState)
		time.Sleep(time.Second)
	}
}

func (w *killWorld) podGone(pod string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.running
	if pod != w.pod || p == nil || p.gone || p.lost {
		return
	}
	p.gone = true
	if p.launcher == nil {
		return
	}
	for _, first := range childrenOf(p.launcher.Process.Pid) {
		p.left = identities(processesBelow(first))
	}
	p.endLocked(w)
}

// endLocked kills the pod's first process, after it has noted what runs below it.
func (p *killWorldPod) endLocked(w *killWorld) {
	outside := p.launcher.Process.Pid
	p.below = identities(processesBelow(outside))
	for _, first := range childrenOf(outside) {
		p.space, _ = os.Readlink(fmt.Sprintf("/proc/%d/ns/pid", first))
	}
	w.t.Logf("%s the pod %s ends: %d processes below its first one, %d in its PID namespace %q, %d hold its output %q",
		time.Now().UTC().Format(time.TimeOnly), p.uid, len(p.below), len(killWorldInSpace(p.space)), p.space, len(killWorldHolders(p.pipe)), p.pipe)
	p.killed = time.Now()
	_ = p.launcher.Process.Kill()
}

// tellWhatOutlived runs when Wait returned: at once, or after WaitDelay where a process still holds the output.
func (w *killWorld) tellWhatOutlived(p *killWorldPod, waited error) {
	w.mu.Lock()
	below, space, killed := p.below, p.space, p.killed
	w.mu.Unlock()
	if killed.IsZero() {
		w.t.Logf("the launcher of pod %s ended without the pod's end: %v", p.uid, waited)
		return
	}
	w.t.Logf("the launcher of pod %s ended %s after the kill: %v; alive of the %d below it: %q; in its PID namespace: %q; hold its output: %q",
		p.uid, time.Since(killed), waited, len(below), killWorldDescribed(living(below)), killWorldInSpace(space), killWorldHolders(p.pipe))
	for len(living(below)) > 0 && time.Since(killed) < 20*time.Second {
		time.Sleep(5 * time.Millisecond)
	}
	w.t.Logf("%s after the kill of pod %s there live of the %d below it: %q", time.Since(killed), p.uid, len(below), killWorldDescribed(living(below)))
}

// awaitLaunchers waits for the end of each pod's launcher, and names and ends those that nobody ended.
func (w *killWorld) awaitLaunchers() {
	done := make(chan struct{})
	go func() {
		w.waiting.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	case <-time.After(30 * time.Second):
	}
	w.mu.Lock()
	for _, p := range w.pods {
		if p.ended {
			continue
		}
		w.t.Errorf("30 s after the test the launcher of pod %s still runs; gone %t, which is false where the cluster never said that the pod went", p.uid, p.gone)
		if !p.gone {
			p.gone = true
			p.endLocked(w)
		}
	}
	w.mu.Unlock()
	<-done
}

func killWorldDescribe(pid string) string {
	command, _ := os.ReadFile("/proc/" + pid + "/cmdline")
	status, _ := os.ReadFile("/proc/" + pid + "/status")
	space, _ := os.Readlink("/proc/" + pid + "/ns/pid")
	told := []string{pid, space}
	for line := range strings.Lines(string(status)) {
		if name, _, _ := strings.Cut(line, ":"); name == "PPid" || name == "NSpid" || name == "State" {
			told = append(told, strings.Join(strings.Fields(line), " "))
		}
	}
	line := strings.TrimSpace(strings.ReplaceAll(string(command), "\x00", " "))
	return strings.Join(append(told, line[:min(len(line), 300)]), " | ")
}

func killWorldDescribed(processes []string) []string {
	var told []string
	for _, process := range processes {
		pid, _, _ := strings.Cut(process, "@")
		told = append(told, killWorldDescribe(pid))
	}
	return told
}

func killWorldInSpace(space string) []string {
	return killWorldMatching("/proc/[0-9]*/ns/pid", space)
}

func killWorldHolders(pipe string) []string {
	return killWorldMatching("/proc/[0-9]*/fd/*", pipe)
}

// matching describes each other process with a link of that name that leads to target.
func killWorldMatching(links, target string) []string {
	var told []string
	var last string
	all, _ := filepath.Glob(links)
	for _, link := range all {
		pid := strings.Split(link, "/")[2]
		if pid == last || pid == strconv.Itoa(os.Getpid()) || target == "" {
			continue
		}
		if to, err := os.Readlink(link); err == nil && to == target {
			last = pid
			told = append(told, killWorldDescribe(pid))
		}
	}
	return told
}

func (w *killWorld) leftWhenThePodWent() ([]string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running.left, w.running.gone
}

func (w *killWorld) serveAgents(answer http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(answer, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var said struct {
		Role       claim.Role
		Generation uint64
		Kind       string
	}
	_ = json.Unmarshal(body, &said)
	var hold *killWorldHold
	w.mu.Lock()
	switch {
	case r.URL.Path == "/agent/boot-token", r.URL.Path == killWorldBegan:
		w.begun = append(w.begun, killWorldBegin{Role: said.Role, Generation: said.Generation, Old: living(w.watched)})
	case said.Kind == "turn_end":
		hold, w.hold = w.hold, nil
	}
	w.mu.Unlock()
	if r.URL.Path == killWorldBegan {
		return
	}
	if r.URL.Path == "/agent/boot-token" && w.way != nil {
		w.nameSlot(said.Role, said.Generation)
	}
	w.agents.ServeHTTP(answer, r)
	if hold == nil {
		return
	}
	close(hold.reached)
	select {
	case <-hold.release:
	case <-w.t.Context().Done():
	}
}

func (w *killWorld) holdTurnEnd() *killWorldHold {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hold = &killWorldHold{reached: make(chan struct{}), release: make(chan struct{})}
	return w.hold
}

func (w *killWorld) watch(processes []string) {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watched = processes
	if alive := living(processes); len(processes) == 0 || !slices.Equal(alive, processes) {
		w.t.Fatalf("of the processes %v the world sees %v alive; want every one before the kill", processes, alive)
	}
}

func (w *killWorld) oldWhenItBegan(role claim.Role, generation uint64) []string {
	w.t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, begin := range w.begun {
		if begin.Role == role && begin.Generation == generation {
			return begin.Old
		}
	}
	w.t.Fatalf("no agent of the %s began generation %d: %+v", role, generation, w.begun)
	return nil
}

func (w *killWorld) oldWhenTheLauncherBegan() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running.old
}

func (w *killWorld) kill(process string) {
	w.t.Helper()
	pid, _, _ := strings.Cut(process, "@")
	number, err := strconv.Atoi(pid)
	if err == nil {
		err = syscall.Kill(number, syscall.SIGKILL)
	}
	if err != nil {
		w.t.Fatalf("kill %q: %v", process, err)
	}
}

func podProcesses(outside int, role claim.Role) (first string, agent []string) {
	for _, pid := range childrenOf(outside) {
		first = identity(pid)
		for _, child := range childrenOf(pid) {
			if startsRole(child, role) {
				agent = append(agent, identities(append([]int{child}, processesBelow(child)...))...)
			}
		}
	}
	return first, agent
}

func startsRole(pid int, role claim.Role) bool {
	command, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	argv := strings.Split(string(command), "\x00")
	at := slices.Index(argv, "--role")
	return err == nil && slices.Contains(argv, launcher.RoleInitSubcommand) && at > 0 && at+1 < len(argv) && argv[at+1] == string(role)
}

func childrenOf(pid int) []int {
	children, listed := rigListedChildren(pid)
	if !listed {
		children = rigChildrenByParent(pid)
	}
	children = slices.DeleteFunc(children, func(child int) bool { return !leadsItsThreads(child) })
	slices.Sort(children)
	return slices.Compact(children)
}

func processesBelow(pid int) []int {
	var below []int
	for _, child := range childrenOf(pid) {
		below = append(append(below, child), processesBelow(child)...)
	}
	return below
}

func leadsItsThreads(pid int) bool {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	return err == nil && slices.Contains(strings.Split(string(status), "\n"), fmt.Sprintf("Tgid:\t%d", pid))
}

func identity(pid int) string {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return ""
	}
	return fmt.Sprintf("%d@%s", pid, fields[19])
}

func identities(pids []int) []string {
	var alive []string
	for _, pid := range pids {
		if process := identity(pid); process != "" {
			alive = append(alive, process)
		}
	}
	return alive
}

func living(processes []string) []string {
	var alive []string
	for _, process := range processes {
		pid, _, _ := strings.Cut(process, "@")
		if number, err := strconv.Atoi(pid); err == nil && identity(number) == process {
			alive = append(alive, process)
		}
	}
	return alive
}
