package leakguard_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type prepushProcess struct {
	pid     int
	argv    []string
	environ []byte
	stat    []string
}

func processesOf(dir string) ([]prepushProcess, error) {
	mark := []byte(prepushPushMark + "=" + dir + "\x00")
	afterEntry := append([]byte{0}, mark...)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	var found []prepushProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil || !bytes.HasPrefix(environ, mark) && !bytes.Contains(environ, afterEntry) {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(fields) < 4 || fields[0] == "Z" {
			continue
		}
		cmdline, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		found = append(found, prepushProcess{pid: pid, argv: strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00"), environ: environ, stat: fields})
	}
	return found, nil
}

func leftOf(t *testing.T, dir string, deadline time.Time) []string {
	t.Helper()
	return leftWhere(t, dir, deadline, func(prepushProcess) bool { return true })
}

func leftWhere(t *testing.T, dir string, deadline time.Time, keep func(prepushProcess) bool) []string {
	t.Helper()
	empty := 0
	for ; ; time.Sleep(100 * time.Millisecond) {
		processes, err := processesOf(dir)
		if err != nil {
			t.Fatal(err)
		}
		var left []string
		for _, process := range processes {
			if keep(process) {
				left = append(left, strconv.Itoa(process.pid)+": "+strings.Join(process.argv, " "))
			}
		}
		switch {
		case len(left) == 0:
			if empty++; empty == 2 {
				return nil
			}
		case time.Now().After(deadline):
			return left
		default:
			empty = 0
		}
	}
}

func killMarked(t testing.TB, dir string) {
	processes, err := processesOf(dir)
	if err != nil {
		t.Error(err)
		return
	}
	for _, process := range processes {
		_ = syscall.Kill(process.pid, syscall.SIGKILL)
	}
}

var prepushPidChanged = regexp.MustCompile(` <pid changed to ([0-9]+) \.\.\.>$`)

var prepushSuperseded = regexp.MustCompile(`^\+\+\+ superseded by execve in pid ([0-9]+) \+\+\+$`)

var prepushSupersededAtEnd = regexp.MustCompile(`\+\+\+ superseded by execve in pid [0-9]+ \+\+\+$`)

const prepushLogWindow = 64 << 10

func programsOf(t *testing.T, trace, dir string) []prepushExec {
	t.Helper()
	read, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("the recorder wrote no log: %v", err)
	}
	programs, err := programsOfLog(read, dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, keepStraceLog(t, read, err))
	}
	return programs
}

func keepStraceLog(t *testing.T, log []byte, err error) string {
	note := ""
	if outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); outputs != "" {
		name := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
				return r
			}
			return '_'
		}, t.Name()) + ".strace"
		werr := os.WriteFile(filepath.Join(outputs, name), log, 0o644)
		if werr == nil {
			return fmt.Sprintf("The recorder's whole log is %s in the test's undeclared outputs (test.outputs/outputs.zip).", name)
		}
		note = fmt.Sprintf("The recorder's log could not be kept in the test's undeclared outputs: %v.\n", werr)
	}
	end := len(log)
	var refused *straceLogError
	if errors.As(err, &refused) {
		end = refused.end
	}
	start := max(0, end-prepushLogWindow)
	return fmt.Sprintf("%sThe recorder's log, bytes %d to %d of %d:\n%s", note, start, end, len(log), log[start:end])
}

type straceLogError struct {
	end int
	err error
}

func (e *straceLogError) Error() string { return e.err.Error() }

func (e *straceLogError) Unwrap() error { return e.err }

func programsOfLog(log []byte, dir string) ([]prepushExec, error) {
	unfinished := map[string]string{}
	var programs []prepushExec
	end := 0
	for line := range strings.Lines(string(log)) {
		end += len(line)
		line = strings.TrimSuffix(line, "\n")
		pid, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		rest = strings.TrimLeft(rest, " ")
		if start, record, ok := supersededAtEnd(pid, rest); ok {
			if !strings.HasPrefix(start, "execve(") && !strings.HasPrefix(start, "???(") {
				return nil, &straceLogError{end, fmt.Errorf("the recorder's line %q ends a start that is no execve with a superseded record", line)}
			}
			rest = record
		}
		var call string
		switch {
		case strings.HasPrefix(rest, "execve("):
			call = strings.TrimPrefix(rest, "execve(")
			if before, ok := strings.CutSuffix(call, " <unfinished ...>"); ok {
				unfinished[pid] = before
				continue
			}
			if changed := prepushPidChanged.FindStringSubmatchIndex(call); changed != nil {
				unfinished[call[changed[2]:changed[3]]] = call[:changed[0]]
				continue
			}
		case strings.HasPrefix(rest, "+++ "):
			if superseded := prepushSuperseded.FindStringSubmatch(rest); superseded != nil {
				if moved, ok := unfinished[superseded[1]]; ok {
					delete(unfinished, superseded[1])
					unfinished[pid] = moved
				}
			}
			continue
		case strings.HasPrefix(rest, "<... execve resumed>"):
			before, ok := unfinished[pid]
			if !ok {
				return nil, &straceLogError{end, fmt.Errorf("the recorder's line %q resumes an execve it did not start", line)}
			}
			call = before + strings.TrimPrefix(rest, "<... execve resumed>")
			delete(unfinished, pid)
		default:
			continue
		}
		if !strings.HasSuffix(call, " = 0") {
			continue
		}
		program, env, err := straceProgram(call)
		if err != nil {
			return nil, &straceLogError{end, fmt.Errorf("the recorder's line %q: %w", line, err)}
		}
		for i := range program {
			program[i] = strings.ReplaceAll(program[i], dir, "<push>")
		}
		programs = append(programs, prepushExec{argv: program, env: env})
	}
	sortPrograms(programs)
	return programs, nil
}

func supersededAtEnd(pid, rest string) (start, record string, ok bool) {
	at := prepushSupersededAtEnd.FindStringIndex(rest)
	if at == nil || at[0] == 0 {
		return "", "", false
	}
	start, ok = strings.CutSuffix(rest[:at[0]], fmt.Sprintf("%-5s ", pid))
	if !ok || start == "" {
		return "", "", false
	}
	return start, rest[at[0]:], true
}

// A line that resumes an execve under a pid with none unfinished there, and no `superseded` line
// that moved one there, is refused with an error that names the line, though another process has
// an execve unfinished: that call is the other process's, and the reader does not hand it to this
// pid.
func TestProgramsOfRefusesAResumeOfNoStartedExecve(t *testing.T) {
	t.Parallel()
	const resume = `200   <... execve resumed>) = 0`
	log := `300   execve("/bin/sh", ["sh", "-c", "true"], ["S=1"] <unfinished ...>` + "\n" + resume + "\n"
	programs, err := programsOfLog([]byte(log), "/push")
	want := fmt.Sprintf("the recorder's line %q resumes an execve it did not start", resume)
	if err == nil || err.Error() != want {
		t.Errorf("programsOfLog read the log\n%s\nas the programs %q and the error %v, want the error %q", log, programs, err, want)
	}
}

// A superseded record on the end of a line is the leader's own only after its execve start or its
// `???(`, and only with the line's pid as the record's whole prefix. After any other start the log
// is refused, and a record whose prefix only ends in the line's pid is another pid's: it moves no
// execve, so the leader's resume is refused as one of no started execve.
func TestProgramsOfRefusesASupersededRecordItCannotPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, log, refused, why string
	}{
		{
			name: "a record on the end of a start that is no execve",
			log: `201   execve("/usr/bin/git", ["git", "push"], ["G=1"] <unfinished ...>
200   futex(200   +++ superseded by execve in pid 201 +++
200   <... execve resumed>) = 0
`,
			refused: `200   futex(200   +++ superseded by execve in pid 201 +++`,
			why:     "ends a start that is no execve with a superseded record",
		},
		{
			name: "a record whose pid only ends in the line's pid",
			log: `201   execve("/usr/bin/git", ["git", "push"], ["G=1"] <unfinished ...>
200   ???(1200  +++ superseded by execve in pid 201 +++
200   <... execve resumed>) = 0
`,
			refused: `200   <... execve resumed>) = 0`,
			why:     "resumes an execve it did not start",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			programs, err := programsOfLog([]byte(tc.log), "/push")
			want := fmt.Sprintf("the recorder's line %q %s", tc.refused, tc.why)
			if err == nil || err.Error() != want {
				t.Errorf("programsOfLog read the log\n%s\nas the programs %q and the error %v, want the error %q", tc.log, programs, err, want)
			}
		})
	}
}

func sortPrograms(programs []prepushExec) {
	slices.SortFunc(programs, func(a, b prepushExec) int {
		return strings.Compare(strings.Join(a.argv, "\x00"), strings.Join(b.argv, "\x00"))
	})
}

func atKit(programs []prepushExec, kitDir string) []prepushExec {
	normal := make([]prepushExec, len(programs))
	for i, program := range programs {
		argv := make([]string, len(program.argv))
		for j, arg := range program.argv {
			argv[j] = strings.ReplaceAll(arg, kitDir, "<kit>")
		}
		normal[i] = prepushExec{argv: argv, env: program.env}
	}
	sortPrograms(normal)
	return normal
}

type prepushExec struct {
	argv, env []string
}

func straceProgram(call string) (program, env []string, err error) {
	path, rest, err := straceString(call)
	if err != nil {
		return nil, nil, err
	}
	program = []string{path}
	for _, list := range []*[]string{&program, &env} {
		var ok bool
		if rest, ok = strings.CutPrefix(rest, ", ["); !ok {
			return nil, nil, fmt.Errorf("no list of strings where %q stands", rest)
		}
		for !strings.HasPrefix(rest, "]") {
			var word string
			if word, rest, err = straceString(rest); err != nil {
				return nil, nil, err
			}
			*list = append(*list, word)
			rest = strings.TrimPrefix(rest, ", ")
		}
		rest = strings.TrimPrefix(rest, "]")
	}
	return program, env, nil
}

func straceString(s string) (string, string, error) {
	if !strings.HasPrefix(s, `"`) {
		return "", "", fmt.Errorf("no string at %q", s)
	}
	var out strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			rest := s[i+1:]
			if strings.HasPrefix(rest, "...") {
				return "", "", fmt.Errorf("strace cut the string %q", s[:i+1])
			}
			return out.String(), rest, nil
		case c != '\\':
			out.WriteByte(c)
		case i+1 < len(s):
			i++
			switch e := s[i]; e {
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			case 'r':
				out.WriteByte('\r')
			case 'v':
				out.WriteByte('\v')
			case 'f':
				out.WriteByte('\f')
			case 'x':
				value, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
				if err != nil {
					return "", "", err
				}
				out.WriteByte(byte(value))
				i += 2
			case '0', '1', '2', '3', '4', '5', '6', '7':
				end := i
				for end < len(s) && end < i+3 && s[end] >= '0' && s[end] <= '7' {
					end++
				}
				value, err := strconv.ParseUint(s[i:end], 8, 8)
				if err != nil {
					return "", "", err
				}
				out.WriteByte(byte(value))
				i = end - 1
			default:
				out.WriteByte(e)
			}
		}
	}
	return "", "", fmt.Errorf("an unterminated string at %q", s)
}

func samePrograms(t *testing.T, with, without []prepushExec) {
	t.Helper()
	if len(with) == 0 {
		t.Fatal("the recorder logged no program of the push")
	}
	if !slices.EqualFunc(with, without, func(a, b prepushExec) bool { return slices.Equal(a.argv, b.argv) }) {
		show := func(programs []prepushExec) string {
			lines := make([]string, len(programs))
			for i, program := range programs {
				lines[i] = fmt.Sprintf("%q", program.argv)
			}
			return strings.Join(lines, "\n")
		}
		t.Errorf("the push started %d programs, and the same push with the step taken out %d; with the step:\n%s\nwithout it:\n%s",
			len(with), len(without), show(with), show(without))
	}
}

func workShell(dir string) (int, error) {
	processes, err := processesOf(dir)
	if err != nil {
		return 0, err
	}
	for _, process := range processes {
		if !slices.ContainsFunc(process.argv, func(arg string) bool { return strings.HasSuffix(arg, "/prepush-work") }) {
			continue
		}
		if parent, err := os.ReadFile(filepath.Join("/proc", process.stat[1], "comm")); err == nil && strings.TrimSpace(string(parent)) == "timeout" {
			return process.pid, nil
		}
	}
	return 0, nil
}
