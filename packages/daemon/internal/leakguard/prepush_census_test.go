package leakguard_test

import (
	"bytes"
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

// prepushProcess is a process as /proc shows it: its pid, its command line, its environment, and
// the fields of its stat after the command's name (its state, its parent, its process group, its
// session, and on).
type prepushProcess struct {
	pid     int
	argv    []string
	environ []byte
	stat    []string
}

// processesOf is each process, but a zombie, whose environment holds the mark of the push whose
// directory is dir, or why the process table could not be read, which is no answer that no process
// is left.
func processesOf(dir string) ([]prepushProcess, error) {
	mark := []byte(prepushPushMark + "=" + dir + "\x00")
	// The mark as an entry after another, whose NUL byte comes before it.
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

// leftOf is each process, but a zombie, whose environment holds the mark of the push whose
// directory is dir, waited for until deadline to go: a process the step killed may take a moment
// to be reaped. Each is its pid and command line. A process table it cannot read fails the test.
func leftOf(t *testing.T, dir string, deadline time.Time) []string {
	t.Helper()
	for ; ; time.Sleep(100 * time.Millisecond) {
		processes, err := processesOf(dir)
		if err != nil {
			t.Fatal(err)
		}
		var left []string
		for _, process := range processes {
			left = append(left, strconv.Itoa(process.pid)+": "+strings.Join(process.argv, " "))
		}
		if len(left) == 0 || time.Now().After(deadline) {
			return left
		}
	}
}

// killMarked kills with SIGKILL each process the census finds with the mark of the push or the
// hand run whose directory is dir, by the pid the census read, and fails the test where it cannot
// read the process table. Its callers are cleanups, once no process of the push may still run.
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

// prepushPidChanged is how strace ends the line of an execve a thread made when the process takes
// its leader's pid, which the line that resumes it is under: ` <pid changed to <pid> ...>`.
var prepushPidChanged = regexp.MustCompile(` <pid changed to ([0-9]+) \.\.\.>$`)

// programsOf is every program strace logged in trace as started, with its arguments, with dir, the
// push's own directory, written <push> in each, and its environment, sorted by the arguments: two
// pushes that started the same programs give the same list, whatever order their processes ran in.
func programsOf(t *testing.T, trace, dir string) []prepushExec {
	t.Helper()
	read, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("the recorder wrote no log: %v", err)
	}
	// An execve strace could not print whole is left unfinished on the line of the thread that
	// made it and resumed on the line of the process: under a thread of a multi-threaded program,
	// legion's or jj's, the process takes the pid of its leader, and strace says so on the
	// unfinished line, or, now and then, does not; a line that resumes an execve of a pid with
	// none unfinished resumes the one execve left unfinished, where one alone is.
	unfinished := map[string]string{}
	var programs []prepushExec
	for line := range strings.Lines(string(read)) {
		line = strings.TrimSuffix(line, "\n")
		pid, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		rest = strings.TrimLeft(rest, " ")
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
		case strings.HasPrefix(rest, "<... execve resumed>"):
			before, ok := unfinished[pid]
			if !ok && len(unfinished) == 1 {
				for other, call := range unfinished {
					pid, before, ok = other, call, true
				}
			}
			if !ok {
				t.Fatalf("the recorder's line %q resumes an execve it did not start", line)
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
			t.Fatalf("the recorder's line %q: %v", line, err)
		}
		for i := range program {
			program[i] = strings.ReplaceAll(program[i], dir, "<push>")
		}
		programs = append(programs, prepushExec{argv: program, env: env})
	}
	sortPrograms(programs)
	return programs
}

// sortPrograms sorts programs by their arguments.
func sortPrograms(programs []prepushExec) {
	slices.SortFunc(programs, func(a, b prepushExec) int {
		return strings.Compare(strings.Join(a.argv, "\x00"), strings.Join(b.argv, "\x00"))
	})
}

// atKit is programs with kitDir, the directory of the kit the push ran, written <kit> in each, and
// sorted again: two pushes through two kits' copies of the wrappers and hook that started the
// same programs give the same list.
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

// prepushExec is one program the recorder logged as started: its path and then its arguments, and
// the environment it was started with.
type prepushExec struct {
	argv, env []string
}

// straceProgram is the path and the arguments of one execve, and its environment, as strace -v
// prints its arguments: `"<path>", ["<arg>", …], ["<name>=<value>", …]`, each string in C's
// escapes.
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

// straceString reads the quoted string s starts with and answers it and what follows it.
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
			// strace marks a string it cut with "..." after the quote; -s 65535 cuts none.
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

// samePrograms fails the test unless a push with the step and the same push with it taken out
// started the same programs, each with the same argument vector.
func samePrograms(t *testing.T, with, without []prepushExec) {
	t.Helper()
	if len(with) == 0 {
		t.Fatal("the recorder logged no program of the push")
	}
	if !slices.EqualFunc(with, without, func(a, b prepushExec) bool { return slices.Equal(a.argv, b.argv) }) {
		// One program a line, each word quoted, so two vectors that differ only in where a word
		// ends read apart.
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

// workShell is the pid of the step's work, prepush-work, run under timeout in a session of its own
// (prepush-check's `setsid -w timeout -k 10 215 <prepush-work> "$@"`), among the processes of the
// push whose directory is dir: the shell running prepush-work whose environment holds PREPUSH_DIR,
// which prepush-check exports before it starts the work, and whose parent is timeout, where the
// parent of each of the work's subshells is the work. 0 for none; the error is why the process
// table could not be read.
func workShell(dir string) (int, error) {
	processes, err := processesOf(dir)
	if err != nil {
		return 0, err
	}
	for _, process := range processes {
		if !slices.ContainsFunc(process.argv, func(arg string) bool { return strings.HasSuffix(arg, "/prepush-work") }) {
			continue
		}
		if !bytes.HasPrefix(process.environ, []byte("PREPUSH_DIR=")) && !bytes.Contains(process.environ, []byte("\x00PREPUSH_DIR=")) {
			continue
		}
		if parent, err := os.ReadFile(filepath.Join("/proc", process.stat[1], "comm")); err == nil && strings.TrimSpace(string(parent)) == "timeout" {
			return process.pid, nil
		}
	}
	return 0, nil
}
