package launcher

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type checkInstall struct {
	pin, dir            string
	buildDir            string
	start               procgroup.Starter
	freshOnGroupRefusal bool
	done                atomic.Bool
	bytecode            atomic.Pointer[string]

	mu              sync.Mutex
	sequence        string
	count           int
	digest          string
	slices          [][]byte
	installedDigest string
}

func newCheckInstall(pin, dir, buildDir string, start procgroup.Starter, freshOnGroupRefusal bool) *checkInstall {
	if start == nil {
		panic("launcher: the leak-check install was given no starter")
	}
	if dir == "" {
		dir = leakguard.InstallDir
	}
	return &checkInstall{pin: pin, dir: dir, buildDir: buildDir, start: start, freshOnGroupRefusal: freshOnGroupRefusal}
}

func (c *checkInstall) hello() (tag string, installed bool) {
	if c == nil || c.pin == "" {
		return "", false
	}
	return c.pin, c.done.Load()
}

func (c *checkInstall) receive(ctx context.Context, frame shimwire.LauncherLeakCheck, logf func(string, ...any)) shimwire.LauncherLeakCheckResult {
	refuse := func(cause string) shimwire.LauncherLeakCheckResult {
		return shimwire.LauncherLeakCheckResult{ID: frame.ID, Index: frame.Index, Error: cause}
	}
	if err := frame.Validate(); err != nil {
		return refuse(leakguard.Cause("the pod's launcher could not take a slice of the check the daemon served", err))
	}
	switch {
	case c.pin == "":
		return refuse(leakguard.Cause(fmt.Sprintf("the pod's launcher was served %s, and its environment names no pin (%s)",
			frame.Tag, leakguard.TagVariable), nil))
	case frame.Tag != c.pin:
		return refuse(leakguard.Cause(fmt.Sprintf("the pod's launcher was served %s, not its own pin %s", frame.Tag, c.pin), nil))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if frame.SHA256 == c.installedDigest {
		return shimwire.LauncherLeakCheckResult{ID: frame.ID, Index: frame.Index, OK: true, Installed: true}
	}
	if frame.ID != c.sequence {
		c.sequence, c.count, c.digest = frame.ID, frame.Count, frame.SHA256
		c.slices = make([][]byte, frame.Count)
	}
	if frame.Count != c.count || frame.SHA256 != c.digest {
		return refuse(leakguard.Cause(fmt.Sprintf("the pod's launcher was served slice %d of %d of %s, which does not match its sequence's %d slices of %s",
			frame.Index, frame.Count, frame.SHA256, c.count, c.digest), nil))
	}
	c.slices[frame.Index] = frame.Payload
	body := joined(c.slices)
	if body == nil {
		return shimwire.LauncherLeakCheckResult{ID: frame.ID, Index: frame.Index, OK: true}
	}
	c.sequence, c.count, c.digest, c.slices = "", 0, "", nil
	if got := shimwire.SequenceDigest(body); got != frame.SHA256 {
		return refuse(leakguard.Cause(fmt.Sprintf("the check the daemon served rebuilt to sha256 %s, not the %s its slices declared",
			got, frame.SHA256), nil))
	}
	bytecode, err := leakguard.InstallServed(ctx, leakguard.ServedInstall{
		Dir: c.dir, BuildDir: c.buildDir, Tag: frame.Tag, Body: body, Start: c.start, FreshOnGroupRefusal: c.freshOnGroupRefusal,
		Log: func(format string, args ...any) { logf("launcher: "+format, args...) },
	})
	if err != nil {
		return refuse(leakguard.Cause(err.Error(), nil))
	}
	c.installedDigest = frame.SHA256
	c.bytecode.Store(&bytecode)
	c.done.Store(true)
	logf("launcher: installed the shared public leak check %s at %s, served by the daemon (sha256 %s)",
		frame.Tag, c.dir, frame.SHA256[:12])
	return shimwire.LauncherLeakCheckResult{ID: frame.ID, Index: frame.Index, OK: true, Installed: true}
}

func joined(slices [][]byte) []byte {
	size := 0
	for _, slice := range slices {
		if slice == nil {
			return nil
		}
		size += len(slice)
	}
	body := make([]byte, 0, size)
	for _, slice := range slices {
		body = append(body, slice...)
	}
	return body
}

func (c *checkInstall) bytecodeChecker() string {
	if c == nil {
		return ""
	}
	if bytecode := c.bytecode.Load(); bytecode != nil {
		return *bytecode
	}
	return ""
}

func (c *checkInstall) installedEnv(env []string) ([]string, error) {
	dir := ""
	if c != nil {
		dir = c.dir
	}
	check, err := leakguard.Installed(env, dir)
	if err != nil || check == "" || shimwire.EnvValue(env, leakguard.CheckVar) != "" {
		return env, err
	}
	return append(slices.Clone(env), leakguard.CheckVar+"="+check), nil
}

func bytecodeCheckerEnv(env []string, bytecode string) []string {
	env = shimwire.WithoutEnv(env, leakguard.BytecodeCheckerVar)
	if bytecode == "" || shimwire.EnvValue(env, leakguard.CheckerVar) == "" {
		return env
	}
	return append(env, leakguard.BytecodeCheckerVar+"="+bytecode)
}
