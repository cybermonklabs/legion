package ghtool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
)

type standInSource struct {
	body     []byte
	manifest string
	tags     []string
}

func (s *standInSource) Get(_ context.Context, tag string) (leakguard.Served, error) {
	s.tags = append(s.tags, tag)
	return leakguard.Served{Tag: tag, Body: s.body, ManifestSHA256: s.manifest}, nil
}

func servedSource(t *testing.T, check map[string]leakguardtest.Member) *standInSource {
	t.Helper()
	body, manifest, err := leakguard.PackTarballManifest("", bytes.NewReader(leakguardtest.GitHubTarball(t, check)))
	if err != nil {
		t.Fatalf("pack the served check: %v", err)
	}
	return &standInSource{body: body, manifest: manifest}
}

type refusingSource struct{ err error }

func (s refusingSource) Get(context.Context, string) (leakguard.Served, error) {
	return leakguard.Served{}, s.err
}

func servedCheck(runs, record string) map[string]leakguardtest.Member {
	return checkFiles("#!/bin/sh\nif [ \"$1\" = --help ]; then\n" + leakguardtest.AnswersHelp(runs) + "fi\n" + recordsIn(record, checkPasses))
}

func checkFiles(launcher string) map[string]leakguardtest.Member {
	return map[string]leakguardtest.Member{
		leakguardtest.CheckName:    {Body: launcher, Mode: 0o755},
		leakguardtest.ProgramName:  {Body: leakguardtest.Program, Mode: 0o644},
		leakguardtest.ReadmeName:   {Body: leakguardtest.Readme, Mode: 0o644},
		leakguardtest.MustPassName: {Body: leakguardtest.MustPass, Mode: 0o644},
	}
}

func installedAt(check string) *LeakCheck {
	return &LeakCheck{tag: "leak-check-v18", installed: check}
}

func daemonEnviron(t *testing.T, extra ...string) []string {
	t.Helper()
	home := t.TempDir()
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + t.TempDir()}
	if check, err := leakguard.New(leakguard.Options{Env: env}).Resolve(); err == nil {
		t.Fatalf("the daemon's environment resolves the check %s, where it must hold none", check)
	}
	return append(env, extra...)
}

func TestACallRunsUnderTheCheckAKubernetesDaemonInstalled(t *testing.T) {
	t.Parallel()
	const tag = "leak-check-v18"
	runs, record := filepath.Join(t.TempDir(), "help-runs"), filepath.Join(t.TempDir(), "leak-check-record")
	source := servedSource(t, servedCheck(runs, record))
	stateDir := t.TempDir()
	check, _, err := installLeakCheck(context.Background(), source, tag, source.manifest, stateDir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("installLeakCheck: %v", err)
	}
	if want := filepath.Join(stateDir, "leak-check", leakguardtest.CheckName); check != want || !slices.Equal(source.tags, []string{tag}) {
		t.Fatalf("the install is at %s after reads at %q, want %s from one read at %s", check, source.tags, want, tag)
	}
	if verified, _ := os.ReadFile(runs); string(verified) != "help\n" {
		t.Fatalf("the install ran the served check %q, want its one --help run", verified)
	}
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}

	t.Run("the installed check clears the call and gh runs", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
		f.record = record
		f.answer.host.LeakCheck, f.answer.host.Environ = installedAt(check), daemonEnviron(t)
		f.answer.host.LeakCheckManifestSHA256 = source.manifest
		got := f.run(1, argv...)
		if !got.Ran || got.Exit != 0 || got.Output != "posted\n" {
			t.Fatalf("gh %q = %+v; want gh's answer, exit 0, and no setup failure", argv, got)
		}
		if ran := f.invocations(false); len(ran) != 1 {
			t.Fatalf("gh %q ran gh %d times: %+v", argv, len(ran), ran)
		}
		if checked := f.checked(); !strings.Contains(checked, checkedCall(argv[:4])) {
			t.Errorf("the installed check recorded %q, want the call", checked)
		}
	})

	t.Run("the daemon's environment resolves none", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
		environ := daemonEnviron(t)
		f.answer.host.LeakCheck, f.answer.host.Environ = MachineLeakCheck{Environ: environ}, environ
		got := f.run(1, argv...)
		const want = "LEAK CHECK SETUP ERROR: the gh call: the shared public leak check could not be found"
		if got.Ran || got.Exit != -1 || !strings.HasPrefix(got.Output, "refused: ") || !strings.Contains(got.Output, want) {
			t.Fatalf("gh %q = %+v; want a refusal containing %q, gh never run", argv, got, want)
		}
		if ran := f.invocations(false); len(ran) != 0 {
			t.Errorf("gh ran for a call no check cleared: %+v", ran)
		}
	})
}

func TestAFailedInstallIsItsCauseSentenceAndAFailedReadIsTheReadsOwn(t *testing.T) {
	const tag = "leak-check-v18"
	silent := servedSource(t, checkFiles("#!/bin/sh\nexit 2\n"))
	_, _, err := installLeakCheck(context.Background(), silent, tag, silent.manifest, t.TempDir(), slog.New(slog.DiscardHandler))
	if want := leakguard.RefusalPrefix + "the served check did not answer: its --help names no check-public-text shape"; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("the install of a check whose --help fails = %v, want the cause sentence %q…", err, want)
	}

	read := errors.New(leakguard.RefusalPrefix + "GitHub answered the read of example-org/deployment at " + tag + " with HTTP 502")
	_, _, err = installLeakCheck(context.Background(), refusingSource{err: read}, tag, silent.manifest, t.TempDir(), slog.New(slog.DiscardHandler))
	if !errors.Is(err, read) || err.Error() != read.Error() {
		t.Fatalf("an install whose read failed = %v, want the read's own error %q", err, read)
	}
}

func TestACallBeforeTheInstallLandsIsRefusedAndTheNextAfterItRuns(t *testing.T) {
	t.Parallel()
	const tag = "leak-check-v18"
	f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
	source := servedSource(t, servedCheck(filepath.Join(t.TempDir(), "help-runs"), f.record))
	pending := NewLeakCheck(tag, source.manifest)
	stateDir := t.TempDir()
	cause := errors.New(leakguard.RefusalPrefix + "GitHub answered the read of example-org/deployment at " + tag + " with HTTP 502")
	if err := pending.Install(context.Background(), refusingSource{err: cause}, stateDir, slog.New(slog.DiscardHandler)); !errors.Is(err, cause) {
		t.Fatalf("a try whose read failed = %v, want the read's own error", err)
	}
	f.answer.host.LeakCheck, f.answer.host.Environ = pending, daemonEnviron(t)
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}

	got := f.run(1, argv...)
	want := "refused: LEAK CHECK SETUP ERROR: the gh call: the shared public leak check at " + tag + ", the pin " + leakguard.TagVariable +
		" names, is not installed yet, and the daemon tries the install again until it is: " + cause.Error()
	if got.Ran || got.Exit != -1 || got.Output != want {
		t.Fatalf("gh %q before the install = %+v; want the refusal %q, gh never run", argv, got, want)
	}
	if ran := f.invocations(true); len(ran) != 0 {
		t.Errorf("gh ran for a call refused before the install landed: %+v", ran)
	}
	row, recorded := f.calls.row(question, 1)
	if !recorded || row.Result == nil || *row.Result != got.Output || row.Exit != nil || row.Owner != "" {
		t.Errorf("the refused call is recorded as %+v (%t); want its refusal, no exit and no owner", row, recorded)
	}
	if lines := f.logLines("answers: gh call refused by the leak guard"); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["why"]), "is not installed yet") {
		t.Errorf("the refusal logged %v; want one line naming the pending install", lines)
	}

	if err := pending.Install(context.Background(), source, stateDir, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("a try the reader serves: %v", err)
	}
	if got := f.run(2, argv...); !got.Ran || got.Exit != 0 || got.Output != "posted\n" {
		t.Fatalf("gh %q after the install = %+v; want gh's answer, exit 0", argv, got)
	}
	if checked := f.checked(); !strings.Contains(checked, checkedCall(argv[:4])) {
		t.Errorf("the installed check recorded %q, want the call after the install", checked)
	}
	if check, _, err := pending.Check(); err != nil || check != filepath.Join(stateDir, "leak-check", leakguardtest.CheckName) {
		t.Errorf("the check after the install = %q, %v; want the copy under %s", check, err, stateDir)
	}
}

func TestACallAfterTheInstallStoppedIsRefusedSayingTheNextBootTriesAgain(t *testing.T) {
	const tag = "leak-check-v18"
	f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
	stopped := NewLeakCheck(tag, strings.Repeat("5e", 32))
	cause := errors.New(leakguard.RefusalPrefix + "GitHub answered the read of example-org/deployment at " + tag + " with HTTP 404")
	if err := stopped.Install(context.Background(), refusingSource{err: cause}, t.TempDir(), slog.New(slog.DiscardHandler)); !errors.Is(err, cause) {
		t.Fatalf("a try whose read failed = %v, want the read's own error", err)
	}
	stopped.Stop(cause)
	f.answer.host.LeakCheck, f.answer.host.Environ = stopped, daemonEnviron(t)
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}
	want := "refused: LEAK CHECK SETUP ERROR: the gh call: the shared public leak check at " + tag + ", the pin " + leakguard.TagVariable +
		" names, could not be installed, and the daemon tries the install again only at its next boot: " + cause.Error()
	for seq := 1; seq <= 2; seq++ {
		if got := f.run(seq, argv...); got.Ran || got.Exit != -1 || got.Output != want {
			t.Fatalf("gh %q, call %d, after the install stopped = %+v; want the refusal %q, gh never run", argv, seq, got, want)
		}
	}
	if ran := f.invocations(true); len(ran) != 0 {
		t.Errorf("gh ran for a call refused after the install stopped: %+v", ran)
	}
}

type noCheck struct{}

func (noCheck) Check() (path, bytecodeEnv string, err error) { return "", "", nil }

func TestACallWhoseHostAnswersAnEmptyCheckIsRefusedBeforeTheGuardRuns(t *testing.T) {
	t.Parallel()
	f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
	configHome := t.TempDir()
	pointer := filepath.Join(configHome, "public-leak-check", "path")
	if err := os.MkdirAll(filepath.Dir(pointer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pointer, []byte(f.path+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.answer.host.LeakCheck = noCheck{}
	f.answer.host.Environ = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "XDG_CONFIG_HOME=" + configHome, "XDG_STATE_HOME=" + t.TempDir()}
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}

	got := f.run(1, argv...)
	const why = "LEAK CHECK SETUP ERROR: the gh call: the daemon handed the guard no shared public leak check for this call, " +
		"and the gh tool runs no check but the one the daemon hands it: the check's path is empty"
	if got.Ran || got.Exit != -1 || got.Output != "refused: "+why {
		t.Fatalf("gh %q under a host that answers an empty check = %+v; want the refusal %q, gh never run", argv, got, "refused: "+why)
	}
	if ran := f.invocations(false); len(ran) != 0 {
		t.Errorf("gh ran for a call whose host answered an empty check: %+v", ran)
	}
	if checked := f.checked(); checked != "" {
		t.Errorf("the check the pointer file names recorded %q, want it never run", checked)
	}
	row, recorded := f.calls.row(question, 1)
	if !recorded || row.Result == nil || *row.Result != got.Output || row.Exit != nil || row.Owner != "" {
		t.Errorf("the refused call is recorded as %+v (%t); want its refusal, no exit and no owner", row, recorded)
	}
	if lines := f.logLines("answers: gh call refused by the leak guard"); len(lines) != 1 || lines[0]["why"] != why {
		t.Errorf("the refusal logged %v; want one line naming the empty check", lines)
	}
}

func TestEachCallRunsTheMachinesCheckAsItIsWhenTheCallIsMade(t *testing.T) {
	t.Parallel()
	f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
	configHome := t.TempDir()
	pointer := filepath.Join(configHome, "public-leak-check", "path")
	point := func(check string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(pointer), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pointer, []byte(check+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	firstRecord, againRecord := filepath.Join(t.TempDir(), "first"), filepath.Join(t.TempDir(), "again")
	first := leakguardtest.Write(t, t.TempDir(), recordsIn(firstRecord, checkPasses))
	republished := leakguardtest.Write(t, t.TempDir(), recordsIn(againRecord, checkPasses))
	environ := []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "XDG_CONFIG_HOME=" + configHome, "XDG_STATE_HOME=" + t.TempDir()}
	f.answer.host.LeakCheck, f.answer.host.Environ = MachineLeakCheck{Environ: environ}, environ
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}
	checked := func(record string) int {
		t.Helper()
		recorded, err := os.ReadFile(record)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return bytes.Count(recorded, []byte(checkedCall(argv[:4])))
	}

	point(first)
	if got := f.run(1, argv...); !got.Ran || got.Exit != 0 || checked(firstRecord) != 1 {
		t.Fatalf("the first call = %+v, checked %d times by the machine's check; want it run, checked once", got, checked(firstRecord))
	}
	point(republished)
	if got := f.run(2, argv...); !got.Ran || got.Exit != 0 || checked(againRecord) != 1 || checked(firstRecord) != 1 {
		t.Fatalf("the call after the check moved = %+v, checked %d times by the new copy and %d by the old; want it run under the new copy alone",
			got, checked(againRecord), checked(firstRecord))
	}
	if err := os.Remove(pointer); err != nil {
		t.Fatal(err)
	}
	got := f.run(3, argv...)
	const want = "LEAK CHECK SETUP ERROR: the gh call: the shared public leak check could not be found"
	if got.Ran || got.Exit != -1 || !strings.Contains(got.Output, want) {
		t.Fatalf("the call on a machine with no check = %+v; want a refusal containing %q", got, want)
	}
	if ran := f.invocations(false); len(ran) != 2 {
		t.Errorf("gh ran %d calls, want the two the machine's check cleared: %+v", len(ran), ran)
	}
}

func TestTheMachinesCheckIsResolvedInTheDaemonsEnvironmentAndNotTheGuards(t *testing.T) {
	t.Parallel()
	f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
	namedRecord, onGuardPathRecord := filepath.Join(t.TempDir(), "named"), filepath.Join(t.TempDir(), "on-guard-path")
	named := leakguardtest.Write(t, t.TempDir(), recordsIn(namedRecord, checkPasses))
	leakguardtest.Write(t, f.stand, recordsIn(onGuardPathRecord, checkPasses))
	environ := []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "XDG_CONFIG_HOME=" + t.TempDir(), "XDG_STATE_HOME=" + t.TempDir(),
		leakguard.CheckVar + "=" + named}
	f.answer.host.LeakCheck, f.answer.host.Environ = MachineLeakCheck{Environ: environ}, environ
	if resolved, err := leakguard.New(leakguard.Options{Env: f.answer.guardEnv(t.TempDir(), "")}).Resolve(); err != nil || filepath.Dir(resolved) != f.stand {
		t.Fatalf("the guard's environment resolves %q, %v; want the check in gh's directory %s", resolved, err, f.stand)
	}
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}
	if got := f.run(1, argv...); !got.Ran || got.Exit != 0 || got.Output != "posted\n" {
		t.Fatalf("gh %q = %+v; want gh's answer, exit 0", argv, got)
	}
	checked := func(record string) int {
		t.Helper()
		recorded, err := os.ReadFile(record)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return bytes.Count(recorded, []byte(checkedCall(argv[:4])))
	}
	if byName, onGuardPath := checked(namedRecord), checked(onGuardPathRecord); byName != 1 || onGuardPath != 0 {
		t.Fatalf("the call was checked %d times by the check %s names and %d by the one on the guard's PATH; want once by the named one alone",
			byName, leakguard.CheckVar, onGuardPath)
	}
}

func TestAnInstallAtANewPinReplacesTheOneBefore(t *testing.T) {
	runs := filepath.Join(t.TempDir(), "help-runs")
	source := servedSource(t, servedCheck(runs, filepath.Join(t.TempDir(), "leak-check-record")))
	stateDir := t.TempDir()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	first, _, err := installLeakCheck(context.Background(), source, "leak-check-v18", source.manifest, stateDir, log)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := installLeakCheck(context.Background(), source, "leak-check-v19", source.manifest, stateDir, log)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(stateDir, "leak-check")
	if second != first {
		t.Fatalf("the second install is at %s, want the first's path %s", second, first)
	}
	if check, err := leakguard.Installed([]string{leakguard.TagVariable + "=leak-check-v19", leakguard.CheckerVar + "=" + source.manifest}, dir); err != nil || check != second {
		t.Fatalf("the install at %s reads back as %q, %v; want %s, of leak-check-v19 and the digest %s", dir, check, err, second, source.manifest)
	}
	if want := "answers: the install of leak-check-v19 replaced the install of leak-check-v18 at " + dir; !strings.Contains(logs.String(), want) {
		t.Errorf("the re-pin logged %q, want the line %q", logs.String(), want)
	}
}

func TestTheGuardIsHeldToTheDeploymentsDigestOnlyWhereItNamesOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
	leakguardtest.Companions(t, f.check, leakguardtest.Program)
	own, err := leakguard.Manifest("", func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(f.check, name)) })
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Repeat("0", 64)
	f.answer.host.Environ = append(f.answer.host.Environ, leakguard.CheckerVar+"="+strings.Repeat("7c", 32))
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}
	for seq, tc := range []struct {
		name, manifest string
		told           []string
		runs           bool
	}{
		{name: "a deployment that names the check's own digest", manifest: own, told: []string{own}, runs: true},
		{name: "a deployment that names none", runs: true},
		{name: "a deployment that names another digest", manifest: other, told: []string{other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.answer.host.LeakCheckManifestSHA256 = tc.manifest
			var told []string
			for _, pair := range f.answer.guardEnv(t.TempDir(), "") {
				if value, ok := strings.CutPrefix(pair, leakguard.CheckerVar+"="); ok {
					told = append(told, value)
				}
			}
			if !slices.Equal(told, tc.told) {
				t.Fatalf("the guard is told %s %q, want %q", leakguard.CheckerVar, told, tc.told)
			}
			ran := len(f.invocations(false))
			got := f.run(seq+1, argv...)
			if tc.runs {
				if !got.Ran || got.Exit != 0 || got.Output != "posted\n" {
					t.Fatalf("gh %q = %+v; want gh's answer, exit 0", argv, got)
				}
				return
			}
			const refused = "LEAK CHECK SETUP ERROR: the gh call: the shared public leak check found is not the one the deployment names: "
			if got.Ran || got.Exit != -1 || !strings.Contains(got.Output, refused+leakguard.CheckerVar+"="+other) ||
				!strings.Contains(got.Output, "has the manifest digest "+own) {
				t.Fatalf("gh %q = %+v; want the setup failure naming the digest told and the check's own, gh never run", argv, got)
			}
			if now := len(f.invocations(false)); now != ran {
				t.Errorf("gh ran %d calls for a call refused for its check's digest", now-ran)
			}
		})
	}
}

func TestACallUnderTheDigestRunsTheCheckFromACopyUnderTheStateDirectory(t *testing.T) {
	t.Parallel()
	f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
	ran := filepath.Join(t.TempDir(), "ran-from")
	f.leakCheck("echo \"$(dirname \"$(readlink -f \"$0\")\")\" >>'" + ran + "'\n" + checkPasses)
	leakguardtest.Companions(t, f.check, leakguardtest.Program)
	own, err := leakguard.Manifest("", func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(f.check, name)) })
	if err != nil {
		t.Fatal(err)
	}
	f.answer.host.LeakCheckManifestSHA256 = own
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}
	if got := f.run(1, argv...); !got.Ran || got.Exit != 0 || got.Output != "posted\n" {
		t.Fatalf("gh %q = %+v; want gh's answer, exit 0", argv, got)
	}
	recorded, err := os.ReadFile(ran)
	if err != nil {
		t.Fatalf("the check recorded no run: %v", err)
	}
	copies, err := filepath.EvalSymlinks(f.answer.copies)
	if err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(f.host.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	from := strings.TrimSpace(string(recorded))
	if filepath.Dir(from) != copies || !strings.HasPrefix(copies, state+string(filepath.Separator)) {
		t.Fatalf("the check ran from %q, want one copy in %s, under the state directory %s", from, copies, state)
	}
	if info, err := os.Stat(copies); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the copies' directory %s is %v, %v; want a 0700 directory", copies, info, err)
	}
	if _, err := os.Lstat(from); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy %s is still there once the call answered (%v)", from, err)
	}
}

const installedBytecodeFile = "__pycache__/public_leak_check.cpython-313.pyc"

func servedBytecodeCheck(runs, record string) map[string]leakguardtest.Member {
	return checkFiles("#!/bin/sh\nhere=\"$(dirname \"$0\")\"\n" +
		"if [ \"$1\" = --help ]; then\n" +
		"echo '# --build-bytecode builds the bytecode.'\n" + leakguardtest.AnswersHelp(runs) + "fi\n" +
		"if [ \"$1\" = --build-bytecode ]; then\n" +
		"printf '%s\\n' \"$here\" >>'" + runs + "'\n" +
		"mkdir \"$here/__pycache__\"\n" +
		"printf 'synthetic checked bytecode\\n' >\"$here/" + installedBytecodeFile + "\"\n" +
		"(cd \"$here\" && sha256sum " + leakguardtest.ProgramName + " " + installedBytecodeFile +
		" >__pycache__/public_leak_check.cpython-313.sha256)\nexit $?\nfi\n" +
		recordsIn(record, "if [ -f \"$here/"+installedBytecodeFile+"\" ]; then\n"+
			"echo 'ran beside bytecode' >>\"$LEAK_CHECK_RECORD\"\nfi\n"+checkPasses))
}

func tamperInstalledBytecode(t *testing.T, check string) {
	t.Helper()
	path := filepath.Join(filepath.Dir(check), installedBytecodeFile)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("changed bytecode\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

type installLogWriter func([]byte) (int, error)

func (w installLogWriter) Write(p []byte) (int, error) { return w(p) }

func TestAnInstalledBytecodePairIsHeldThroughValidationAndEveryCall(t *testing.T) {
	t.Parallel()
	const tag = "leak-check-v18"
	argv := []string{"pr", "comment", "5", "-R", "acme/widgets", "--body", "Done."}
	install := func(t *testing.T) (*fixture, *standInSource, *LeakCheck, string, string) {
		t.Helper()
		f := newFixture(t, implementer, behaviour{Stdout: "posted\n"})
		runs, state := filepath.Join(t.TempDir(), "build-runs"), filepath.Join(t.TempDir(), "state")
		source := servedSource(t, servedBytecodeCheck(runs, f.record))
		check := NewLeakCheck(tag, source.manifest)
		if err := check.Install(context.Background(), source, state, slog.New(slog.DiscardHandler)); err != nil {
			t.Fatalf("install the bytecode check: %v", err)
		}
		f.answer.host.LeakCheck, f.answer.host.LeakCheckManifestSHA256 = check, source.manifest
		f.answer.host.Environ = daemonEnviron(t, leakguard.BytecodeCheckerVar+"=not-the-installed-pair")
		return f, source, check, state, runs
	}

	t.Run("a call runs beside the installed pair", func(t *testing.T) {
		t.Parallel()
		f, _, installed, state, runs := install(t)
		check, bytecodeEnv, err := installed.Check()
		if err != nil || check != filepath.Join(state, leakCheckDir, leakguardtest.CheckName) ||
			!strings.HasPrefix(bytecodeEnv, leakguard.BytecodeCheckerVar+"=cpython-313:") {
			t.Fatalf("the installed snapshot = %q, %q, %v; want the installed path and built pair", check, bytecodeEnv, err)
		}
		recorded, err := os.ReadFile(runs)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(recorded)), "\n")
		build := filepath.Join(state, leakCheckBuildDir)
		if len(lines) != 2 || lines[0] != "help" || filepath.Dir(filepath.Dir(lines[1])) != build {
			t.Fatalf("the install ran from %q; want help and one build on its private copy under %s", recorded, build)
		}
		if info, err := os.Stat(build); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("the build directory = %v, %v; want 0700", info, err)
		}
		if entries, err := os.ReadDir(build); err != nil || len(entries) != 0 {
			t.Fatalf("the build directory holds %v, %v; want nothing after cleanup", entries, err)
		}
		if got := f.run(1, argv...); !got.Ran || got.Exit != 0 || got.Output != "posted\n" {
			t.Fatalf("the call under the installed pair = %+v; want gh to run successfully", got)
		}
		if checked := f.checked(); !strings.Contains(checked, "ran beside bytecode\n"+checkedCall(argv[:4])) {
			t.Fatalf("the check recorded %q; want it run from the guard's copy beside the installed pair", checked)
		}
	})

	t.Run("the immediate installed read refuses a tampered pair", func(t *testing.T) {
		t.Parallel()
		f, source, installed, state, _ := install(t)
		path, _, err := installed.Check()
		if err != nil {
			t.Fatal(err)
		}
		tampered := false
		log := slog.New(slog.NewTextHandler(installLogWriter(func(p []byte) (int, error) {
			if strings.Contains(string(p), " replaced ") {
				tamperInstalledBytecode(t, path)
				tampered = true
			}
			return len(p), nil
		}), nil))
		pending := NewLeakCheck(tag, source.manifest)
		err = pending.Install(context.Background(), source, state, log)
		if !tampered {
			t.Fatal("the replacement log never changed the landed pair before Installed")
		}
		var setup *leakguard.SetupFailure
		if !errors.As(err, &setup) || !strings.Contains(err.Error(), "holds no bytecode pair of "+leakguard.BytecodeCheckerVar+"=") ||
			!strings.Contains(err.Error(), "has the digest") {
			t.Fatalf("the install-time read accepted a tampered pair or returned another failure: %v", err)
		}
		f.answer.host.LeakCheck = pending
		if got := f.run(1, argv...); got.Ran || got.Exit != -1 || !strings.Contains(got.Output, err.Error()) {
			t.Fatalf("the call after the refused install = %+v; want that install's refusal before gh runs", got)
		}
		if ran := f.invocations(true); len(ran) != 0 {
			t.Fatalf("gh ran after the install-time read refused the pair: %+v", ran)
		}
	})

	t.Run("each call refuses a tampered pair", func(t *testing.T) {
		t.Parallel()
		f, _, installed, _, _ := install(t)
		if got := f.run(1, argv...); !got.Ran || got.Exit != 0 {
			t.Fatalf("the call before tampering = %+v; want it to run", got)
		}
		path, _, err := installed.Check()
		if err != nil {
			t.Fatal(err)
		}
		tamperInstalledBytecode(t, path)
		got := f.run(2, argv...)
		if got.Ran || got.Exit != -1 || !strings.HasPrefix(got.Output, "refused: LEAK CHECK SETUP ERROR: ") ||
			!strings.Contains(got.Output, leakguard.BytecodeCheckerVar+"=") ||
			!strings.Contains(got.Output, "bytecode pair of the check at") || !strings.Contains(got.Output, "has the digest") {
			t.Fatalf("the per-call guard accepted a tampered pair or returned another failure: %+v", got)
		}
		if ran := f.invocations(false); len(ran) != 1 {
			t.Fatalf("gh ran after the pair changed: %+v; want only the call before tampering", ran)
		}
		if checked := f.checked(); strings.Count(checked, checkedCall(argv[:4])) != 1 {
			t.Fatalf("the check ran after its pair changed: %q; want only the call before tampering", checked)
		}
	})
}
