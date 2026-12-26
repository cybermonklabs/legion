package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type projectMoveDiagnostic struct {
	t        *testing.T
	began    time.Time
	events   *os.File
	runtime  *os.File
	launcher *os.File
	snapshot *os.File
	mu       sync.Mutex
	next     uint64
	active   map[uint64]projectMoveStage
	streams  []*projectMoveStream
	writes   []projectMoveWrite
	wake     chan struct{}
	stop     chan struct{}
	done     chan struct{}
}

type projectMoveWrite struct {
	file *os.File
	data []byte
}

type projectMoveScope struct {
	Cluster string `json:"cluster,omitempty"`
	Pod     string `json:"pod"`
	Slot    string `json:"slot"`
	PodUID  string `json:"pod_uid,omitempty"`
}

type projectMoveStage struct {
	projectMoveScope
	ID      uint64 `json:"id"`
	Stage   string `json:"stage"`
	BeginNS int64  `json:"begin_ns"`
	PID     int    `json:"pid,omitempty"`
}

func newProjectMoveDiagnostic(t *testing.T) *projectMoveDiagnostic {
	t.Helper()
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		t.Fatal("the project-move diagnostic requires TEST_UNDECLARED_OUTPUTS_DIR to retain its complete output")
	}
	dir, err := os.MkdirTemp(outputs, "project-move-")
	if err != nil {
		t.Fatalf("make the project-move diagnostic output directory: %v", err)
	}
	d := &projectMoveDiagnostic{t: t, began: time.Now(), active: map[uint64]projectMoveStage{},
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	for _, output := range []struct {
		name string
		file **os.File
	}{
		{"operations.jsonl", &d.events},
		{"runtime.jsonl", &d.runtime},
		{"launchers.jsonl", &d.launcher},
		{"readiness-snapshot.jsonl", &d.snapshot},
	} {
		file, err := os.OpenFile(filepath.Join(dir, output.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatalf("open the project-move diagnostic %s: %v", output.name, err)
		}
		*output.file = file
		t.Cleanup(func() {
			if err := file.Close(); err != nil {
				t.Errorf("close the project-move diagnostic %s: %v", output.name, err)
			}
		})
	}
	go d.writeOutputs()
	t.Cleanup(func() {
		d.mu.Lock()
		streams := slices.Clone(d.streams)
		d.mu.Unlock()
		for _, stream := range streams {
			stream.flush()
		}
		close(d.stop)
		<-d.done
	})
	t.Logf("project-move diagnostic outputs: %s/{operations.jsonl,runtime.jsonl,launchers.jsonl,readiness-snapshot.jsonl}", filepath.Base(dir))
	return d
}

func (d *projectMoveDiagnostic) write(file *os.File, value any) {
	data, err := json.Marshal(value)
	if err == nil {
		d.enqueue(file, append(data, '\n'))
	}
	if err != nil {
		d.t.Errorf("write the project-move diagnostic %s: %v", filepath.Base(file.Name()), err)
	}
}

func (d *projectMoveDiagnostic) enqueue(file *os.File, data []byte) {
	d.mu.Lock()
	d.writes = append(d.writes, projectMoveWrite{file: file, data: data})
	d.mu.Unlock()
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *projectMoveDiagnostic) writeOutputs() {
	defer close(d.done)
	for {
		stopped := false
		select {
		case <-d.wake:
		case <-d.stop:
			stopped = true
		}
		d.mu.Lock()
		writes := d.writes
		d.writes = nil
		d.mu.Unlock()
		for _, output := range writes {
			if _, err := output.file.Write(output.data); err != nil {
				d.t.Errorf("retain the project-move diagnostic %s: %v", filepath.Base(output.file.Name()), err)
			}
		}
		if stopped {
			return
		}
	}
}

func (d *projectMoveDiagnostic) begin(scope projectMoveScope, stage string) uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	d.next++
	op := projectMoveStage{projectMoveScope: scope, ID: d.next, Stage: stage, BeginNS: time.Since(d.began).Nanoseconds()}
	d.active[op.ID] = op
	d.mu.Unlock()
	d.write(d.events, struct {
		projectMoveStage
		Event string `json:"event"`
	}{op, "begin"})
	return op.ID
}

func (d *projectMoveDiagnostic) started(id uint64, pid int) {
	d.mu.Lock()
	op := d.active[id]
	op.PID = pid
	d.active[id] = op
	d.mu.Unlock()
	d.write(d.events, struct {
		projectMoveStage
		Event string `json:"event"`
		AtNS  int64  `json:"at_ns"`
	}{op, "process_started", time.Since(d.began).Nanoseconds()})
}

func (d *projectMoveDiagnostic) end(id uint64) {
	if d == nil {
		return
	}
	end := time.Since(d.began).Nanoseconds()
	d.mu.Lock()
	op := d.active[id]
	delete(d.active, id)
	d.mu.Unlock()
	d.write(d.events, struct {
		projectMoveStage
		Event      string `json:"event"`
		EndNS      int64  `json:"end_ns"`
		DurationNS int64  `json:"duration_ns"`
	}{op, "end", end, end - op.BeginNS})
}

func (d *projectMoveDiagnostic) fixtureRun(run fixturegit.Runner, scope projectMoveScope, stage, dir string, argv ...string) string {
	if d == nil {
		return run.Run(dir, argv...)
	}
	id := d.begin(scope, stage)
	defer d.end(id)
	return run.Run(dir, argv...)
}

func (d *projectMoveDiagnostic) command(cmd *exec.Cmd, scope projectMoveScope, stage string) ([]byte, error) {
	if d == nil {
		return cmd.CombinedOutput()
	}
	id := d.begin(scope, stage)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Start()
	if err == nil {
		d.started(id, cmd.Process.Pid)
		err = cmd.Wait()
	}
	d.end(id)
	return output.Bytes(), err
}

func (d *projectMoveDiagnostic) pending(t *testing.T) func() {
	began := time.Now()
	bound := testwait.Remaining(t)
	cutoff := began.Add(bound)
	ctx, cancel := context.WithDeadline(t.Context(), cutoff)
	done := make(chan struct{})
	snapshotAt := cutoff.Add(-min(5*time.Second, bound/4))
	d.write(d.events, struct {
		Event      string `json:"event"`
		AtNS       int64  `json:"at_ns"`
		SnapshotNS int64  `json:"snapshot_ns"`
		CutoffNS   int64  `json:"cutoff_ns"`
	}{"initial_readiness_pending", time.Since(d.began).Nanoseconds(), snapshotAt.Sub(d.began).Nanoseconds(), cutoff.Sub(d.began).Nanoseconds()})
	timer := time.NewTimer(time.Until(snapshotAt))
	go func() {
		defer close(done)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if ctx.Err() == nil && time.Now().Before(cutoff) {
				d.capture(ctx)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
			d.write(d.events, struct {
				Event string `json:"event"`
				AtNS  int64  `json:"at_ns"`
			}{"initial_readiness_diagnostic_joined", time.Since(d.began).Nanoseconds()})
		})
	}
}

type projectMoveProcess struct {
	PID       int    `json:"pid"`
	Parent    int    `json:"parent"`
	Group     int    `json:"group"`
	State     string `json:"state"`
	StartTick uint64 `json:"start_tick"`
}

func (d *projectMoveDiagnostic) capture(ctx context.Context) {
	d.mu.Lock()
	active := make([]projectMoveStage, 0, len(d.active))
	for _, op := range d.active {
		active = append(active, op)
	}
	d.mu.Unlock()
	slices.SortFunc(active, func(a, b projectMoveStage) int { return cmp.Compare(a.ID, b.ID) })
	d.write(d.snapshot, struct {
		Event  string             `json:"event"`
		AtNS   int64              `json:"at_ns"`
		Active []projectMoveStage `json:"active"`
	}{"snapshot_begin", time.Since(d.began).Nanoseconds(), active})
	stacks := make([]byte, 1<<20)
	n := runtime.Stack(stacks, true)
	for n == len(stacks) && ctx.Err() == nil {
		stacks = make([]byte, 2*len(stacks))
		n = runtime.Stack(stacks, true)
	}
	var safe strings.Builder
	for line := range strings.SplitSeq(string(stacks[:n]), "\n") {
		if !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "created by ") {
			if at := strings.LastIndexByte(line, '('); at >= 0 {
				line = line[:at] + "(arguments withheld)"
			}
		}
		safe.WriteString(line)
		safe.WriteByte('\n')
	}
	d.write(d.snapshot, struct {
		Event     string `json:"event"`
		AtNS      int64  `json:"at_ns"`
		Stacks    string `json:"stacks"`
		Truncated bool   `json:"truncated"`
	}{"goroutines", time.Since(d.began).Nanoseconds(), safe.String(), n == len(stacks)})
	entries, err := os.ReadDir("/proc")
	if err != nil {
		d.t.Errorf("read process identifiers for the project-move diagnostic: %v", err)
		return
	}
	processes := make([]projectMoveProcess, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		end := bytes.LastIndexByte(data, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(data[end+1:]))
		if len(fields) < 20 || len(fields[0]) != 1 || !strings.Contains("RSDZTWtXxKPI", fields[0]) {
			continue
		}
		parent, parentErr := strconv.Atoi(fields[1])
		group, groupErr := strconv.Atoi(fields[2])
		start, startErr := strconv.ParseUint(fields[19], 10, 64)
		if parentErr == nil && groupErr == nil && startErr == nil {
			processes = append(processes, projectMoveProcess{pid, parent, group, fields[0], start})
		}
	}
	slices.SortFunc(processes, func(a, b projectMoveProcess) int { return cmp.Compare(a.PID, b.PID) })
	own := map[int]bool{os.Getpid(): true}
	for changed := true; changed; {
		changed = false
		for _, process := range processes {
			if own[process.Parent] && !own[process.PID] {
				own[process.PID], changed = true, true
			}
		}
	}
	for _, process := range processes {
		if own[process.PID] {
			d.write(d.snapshot, struct {
				projectMoveProcess
				Event string `json:"event"`
			}{process, "process"})
		}
	}
	d.write(d.snapshot, struct {
		Event     string `json:"event"`
		AtNS      int64  `json:"at_ns"`
		Cancelled bool   `json:"cancelled"`
	}{"snapshot_end", time.Since(d.began).Nanoseconds(), ctx.Err() != nil})
}

type projectMoveStream struct {
	d        *projectMoveDiagnostic
	scope    projectMoveScope
	kind     string
	buffer   io.Writer
	mu       sync.Mutex
	partial  []byte
	withheld []string
}

func (d *projectMoveDiagnostic) stream(scope projectMoveScope, kind string, buffer io.Writer, withheld ...string) io.Writer {
	if d == nil {
		return buffer
	}
	s := &projectMoveStream{d: d, scope: scope, kind: kind, buffer: buffer, withheld: withheld}
	d.mu.Lock()
	d.streams = append(d.streams, s)
	d.mu.Unlock()
	return s
}

func (s *projectMoveStream) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kind == "runtime" {
		if _, err := s.buffer.Write(data); err != nil {
			return 0, err
		}
		s.d.enqueue(s.d.runtime, bytes.Clone(data))
		return len(data), nil
	}
	s.partial = append(s.partial, data...)
	for {
		at := bytes.IndexByte(s.partial, '\n')
		if at < 0 {
			break
		}
		s.emit(s.partial[:at+1])
		s.partial = s.partial[at+1:]
	}
	return len(data), nil
}

func (s *projectMoveStream) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.partial) > 0 {
		s.emit(s.partial)
		s.partial = nil
	}
}

func (s *projectMoveStream) emit(data []byte) {
	text := string(data)
	for _, private := range s.withheld {
		if private != "" {
			text = strings.ReplaceAll(text, private, "[withheld]")
		}
	}
	text = projectMoveSafeText(text)
	if _, err := io.WriteString(s.buffer, text); err != nil {
		s.d.t.Errorf("retain the project-move launcher buffer: %v", err)
	}
	s.d.write(s.d.launcher, struct {
		projectMoveScope
		AtNS   int64  `json:"at_ns"`
		Stream string `json:"stream"`
		Text   string `json:"text"`
	}{s.scope, time.Since(s.d.began).Nanoseconds(), s.kind, text})
}

var projectMoveCredentialValue = regexp.MustCompile(`(?i)(?:gh[pousr]_[a-z0-9_]+|github_pat_[a-z0-9_]+|bearer[ \t]+[^\s",;]+)`)

var projectMovePrivateField = regexp.MustCompile(`(?i)(?:["'](?:[a-z0-9_.-]*(?:token|secret|password|credential|authorization)[a-z0-9_.-]*|env|environ|environment|argv|args|files|headers|body|data)["'][ \t]*:|(?:[a-z0-9_.-]*(?:token|secret|password|credential|authorization)[a-z0-9_.-]*|env|environ|environment|argv|args|files|headers|body|data)[ \t]*=|authorization[ \t]*:)[ \t]*`)

func projectMoveLogAttr(groups []string, attr slog.Attr) slog.Attr {
	for _, group := range groups {
		if projectMovePrivateKey(group) {
			return slog.String(attr.Key, "[withheld]")
		}
	}
	if projectMovePrivateKey(attr.Key) {
		return slog.String(attr.Key, "[withheld]")
	}
	switch attr.Value.Kind() {
	case slog.KindString:
		attr.Value = slog.StringValue(projectMoveSafeText(attr.Value.String()))
	case slog.KindGroup:
		nested := attr.Value.Group()
		nextGroups := append(slices.Clone(groups), attr.Key)
		filtered := make([]slog.Attr, len(nested))
		for i, entry := range nested {
			filtered[i] = projectMoveLogAttr(nextGroups, entry)
		}
		attr.Value = slog.GroupValue(filtered...)
	case slog.KindAny:
		attr.Value = slog.AnyValue(projectMoveLogValue("", attr.Value.Any()))
	}
	return attr
}

func projectMoveSafeText(text string) string {
	for _, marker := range []string{"no --connect in ", "no pod (", "no daemon (", "LEGION_GENERATION ", idleRigDeadlineVariable + " "} {
		if at := strings.Index(text, marker); at >= 0 {
			return text[:at] + "[initialization arguments/environment withheld]\n"
		}
	}
	text = redact.URLCredentials(text)
	text = projectMoveCredentialValue.ReplaceAllString(text, "[credential withheld]")
	if field := projectMovePrivateField.FindStringIndex(text); field != nil {
		suffix := ""
		if strings.HasSuffix(text, "\n") {
			suffix = "\n"
		}
		return text[:field[1]] + `"[withheld]"` + suffix
	}
	return text
}

func projectMovePrivateKey(key string) bool {
	key = strings.ToLower(key)
	for _, private := range []string{"token", "secret", "password", "credential", "authorization"} {
		if strings.Contains(key, private) {
			return true
		}
	}
	switch key {
	case "env", "environ", "environment", "argv", "args", "files", "headers", "body", "data":
		return true
	}
	return false
}

func projectMoveLogValue(key string, value any) any {
	if projectMovePrivateKey(key) {
		return "[withheld]"
	}
	switch value := value.(type) {
	case error:
		return projectMoveSafeText(value.Error())
	case fmt.Stringer:
		return projectMoveSafeText(value.String())
	case []string:
		shown := make([]string, len(value))
		for i, entry := range value {
			shown[i] = projectMoveSafeText(entry)
		}
		return shown
	case map[string]any:
		shown := make(map[string]any, len(value))
		for key, entry := range value {
			shown[key] = projectMoveLogValue(key, entry)
		}
		return shown
	case []any:
		shown := make([]any, len(value))
		for i, entry := range value {
			shown[i] = projectMoveLogValue("", entry)
		}
		return shown
	case string:
		return projectMoveSafeText(value)
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, time.Duration, time.Time:
		return value
	default:
		return "[unsupported value withheld]"
	}
}
