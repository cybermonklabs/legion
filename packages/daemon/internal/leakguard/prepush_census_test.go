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
// A scan reads /proc's list once and then each process on it, so a child forked after the list was
// read, of a parent that exited before it was read, is missed by that scan: none is left only once
// two scans in a row find none, the second begun after the first ended.
func leftOf(t *testing.T, dir string, deadline time.Time) []string {
	t.Helper()
	return leftWhere(t, dir, deadline, func(prepushProcess) bool { return true })
}

// leftWhere is leftOf of the processes keep holds. A deadline that has passed reads them at once:
// the first scan that finds one answers it, and two scans in a row that find none answer none.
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

// prepushSuperseded is the line strace writes under the pid of a process's leader when a thread of
// the process made an execve and the process took the leader's pid, before the line that resumes
// that execve: `+++ superseded by execve in pid <thread> +++`.
var prepushSuperseded = regexp.MustCompile(`^\+\+\+ superseded by execve in pid ([0-9]+) \+\+\+$`)

// prepushSupersededAtEnd is that record where strace writes it on the end of the leader's own
// unended line, with no line break before its pid: strace 6.8 drops the leader's record there and
// moves the leader's column to the thread, so it ends no line before it writes the record
// (maybe_switch_tcbs in src/strace.c).
var prepushSupersededAtEnd = regexp.MustCompile(`\+\+\+ superseded by execve in pid [0-9]+ \+\+\+$`)

// prepushLogWindow bounds what programsOf prints of the recorder's log where the test runs without
// Bazel's undeclared outputs: a log under -v holds each program's whole environment.
const prepushLogWindow = 64 << 10

// programsOf is the programs strace logged in trace as started (programsOfLog), and fails the test
// where it cannot read the log or a line of it, keeping the log (keepStraceLog): the trace is in
// the test's temporary directory, which goes when the test ends.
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

// keepStraceLog keeps log, which programsOfLog refused with err, and says where: whole, in Bazel's
// undeclared test outputs, which CI uploads with each target's testlogs, or else its last
// prepushLogWindow bytes up to and with the refused line, in the test's output.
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

// straceLogError is programsOfLog's refusal of a line, with the offset where that line ends.
type straceLogError struct {
	end int
	err error
}

func (e *straceLogError) Error() string { return e.err.Error() }

func (e *straceLogError) Unwrap() error { return e.err }

// programsOfLog is every program strace logged in log as started, with its arguments, with dir,
// the push's own directory, written <push> in each, and its environment, sorted by the arguments:
// two pushes that started the same programs give the same list, whatever order their processes
// ran in. The error names the line it could not read.
func programsOfLog(log []byte, dir string) ([]prepushExec, error) {
	// An execve strace could not print whole is left unfinished on a line of the pid that made it
	// and resumed on a later line of the pid it is under by then, so each resume is matched by its
	// own pid alone. That pid is the maker's but in one case: when a thread of a multi-threaded
	// program, legion's or jj's, makes an execve, its process takes the pid of its leader, and
	// strace moves the call to the leader's pid and says so: at the end of the thread's line,
	// ` <pid changed to <leader> ...>`, or, where another process's line came between and strace
	// had ended the thread's line ` <unfinished ...>`, in a `superseded` record, which comes before
	// the resume in both cases. strace drops the leader's own record there, so nothing the leader
	// left unfinished resumes. The record is a line of its own or, where the leader's own line was
	// the one left open, the end of that line: the leader's execve start, or the `???(` strace
	// prints for a call whose registers it could not read because the thread's execve was killing
	// the leader. A resume under a pid with nothing unfinished is no log strace writes.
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
			// Where the thread's line already moved the call, nothing is unfinished under its pid.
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

// supersededAtEnd splits rest, the text of a line of pid, into the leader's unended start and the
// superseded record strace wrote on its end, where it holds both: the record's own pid prefix is
// exactly the one strace writes for pid, the pid padded to five places and a space (printleader's
// "%-5u" in src/strace.c). The start cannot be read for that, since an argument list strace could
// not read is printed as an address, which can end in a digit. A shorter pid's padding sets its
// prefix apart from another pid's that ends in the same digits; a pid of five digits or more
// cannot be set apart from a longer one that ends in it.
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

// programsOf reads back each execve with its own arguments: one resumed under the pid that made
// it, and one a thread of a multi-threaded process made, which strace resumes under the pid of the
// process's leader and says so at the end of the thread's line or, where it had ended that line
// unfinished, in a `superseded` record, while another process's execve may be unfinished. The
// record is a line of its own, or the end of the leader's unended line: its `???(` or its own
// execve start, neither of which is a program.
func TestProgramsOfFollowsAThreadsExecveIntoItsLeadersPid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		log  string
		want []prepushExec
	}{
		{
			name: "an execve resumed under its own pid",
			log: `100   execve("/bin/sh", ["sh", "-c", "true"], ["S=1"] <unfinished ...>
101   execve("/usr/bin/true", ["true"], ["T=1"]) = 0
100   <... execve resumed>) = 0
`,
			want: []prepushExec{
				{argv: []string{"/bin/sh", "sh", "-c", "true"}, env: []string{"S=1"}},
				{argv: []string{"/usr/bin/true", "true"}, env: []string{"T=1"}},
			},
		},
		{
			name: "a thread's execve whose line says the pid changed",
			log: `201   execve("/usr/bin/git", ["git", "push"], ["G=1"] <pid changed to 200 ...>
200   +++ superseded by execve in pid 201 +++
200   <... execve resumed>) = 0
`,
			want: []prepushExec{
				{argv: []string{"/usr/bin/git", "git", "push"}, env: []string{"G=1"}},
			},
		},
		{
			name: "a thread's unfinished execve beside another process's",
			log: `201   execve("/usr/bin/git", ["git", "push"], ["G=1"] <unfinished ...>
300   execve("/bin/sh", ["sh", "-c", "true"], ["S=1"] <unfinished ...>
200   +++ superseded by execve in pid 201 +++
200   <... execve resumed>) = 0
300   <... execve resumed>) = 0
`,
			want: []prepushExec{
				{argv: []string{"/bin/sh", "sh", "-c", "true"}, env: []string{"S=1"}},
				{argv: []string{"/usr/bin/git", "git", "push"}, env: []string{"G=1"}},
			},
		},
		{
			name: "a thread's execve whose record strace wrote on the leader's unended ??? line",
			log: `72031 execve("/usr/bin/git", ["git", "push"], ["G=1"] <unfinished ...>
72024 ???(72024 +++ superseded by execve in pid 72031 +++
72024 <... execve resumed>)             = 0
`,
			want: []prepushExec{
				{argv: []string{"/usr/bin/git", "git", "push"}, env: []string{"G=1"}},
			},
		},
		{
			name: "a thread's execve whose record strace wrote on the leader's own unended execve line",
			log: `201   execve("/usr/bin/git", ["git", "push"], ["G=1"] <unfinished ...>
200   execve("/bin/sh", ["sh", "-c", "true"], ["S=1"]200   +++ superseded by execve in pid 201 +++
200   <... execve resumed>) = 0
`,
			want: []prepushExec{
				{argv: []string{"/usr/bin/git", "git", "push"}, env: []string{"G=1"}},
			},
		},
		{
			name: "a thread execve whose record strace wrote after a leader execve start that ends in an address",
			log: `201   execve("/usr/bin/git", ["git", "push"], ["G=1"] <unfinished ...>
200   execve("/bin/sh", ["sh"], 0x7ffd5e1c3a28200   +++ superseded by execve in pid 201 +++
200   <... execve resumed>) = 0
`,
			want: []prepushExec{
				{argv: []string{"/usr/bin/git", "git", "push"}, env: []string{"G=1"}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			trace := filepath.Join(dir, "trace")
			if err := os.WriteFile(trace, []byte(tc.log), 0o600); err != nil {
				t.Fatal(err)
			}
			got := programsOf(t, trace, dir)
			if !slices.EqualFunc(got, tc.want, func(a, b prepushExec) bool {
				return slices.Equal(a.argv, b.argv) && slices.Equal(a.env, b.env)
			}) {
				t.Errorf("programsOf read the log\n%s\nas the programs %q, want %q", tc.log, got, tc.want)
			}
		})
	}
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
// (prepush-check's `setsid -w timeout -k "$grace" "$work" <prepush-work> "$@"`), among the
// processes of the push whose directory is dir: the shell running prepush-work whose parent is
// timeout, where the parent of each of the work's subshells is the work. 0 for none; the error is
// why the process table could not be read.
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
