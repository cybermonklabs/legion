package main

import (
	"encoding/json"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func agentFixture(t *testing.T, deps string, files map[string]string) *world {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.org/fixture\n\ngo 1.27.3\n" + deps
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if deps != "" {
		cmd := exec.Command("go", "mod", "tidy", "-e")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
		}
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func rowWith(rows []row, kind, role, name string) (row, via, bool) {
	for _, r := range rows {
		if r.Kind != kind {
			continue
		}
		for _, v := range r.Via {
			if v.Role == role && v.Name == name {
				return r, v, true
			}
		}
	}
	return row{}, via{}, false
}

func dump(rows []row) string {
	data, _ := json.MarshalIndent(rows, "", "  ")
	return string(data)
}

func toEnds(r row) []end {
	ends, _ := r.To.([]end)
	return ends
}

const cobraLegion = `package main

import (
	"os"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{Use: "legion"}
	shim := &cobra.Command{Use: "worker-shim [flags] -- <argv>", RunE: runShim}
	root.AddCommand(shim)
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}

func runShim(*cobra.Command, []string) error { return nil }
`

func TestProcessStartWithConstantArgsJoinsTheCobraCommand(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": cobraLegion,
		"cmd/daemon/main.go": `package main

import "os/exec"

const legion = "/opt/legion/bin/legion"

func main() { start("/tmp/work") }

func start(dir string) { _ = exec.Command(legion, "worker-shim", "--dir", dir).Start() }
`,
	})
	rows := processRows(w)
	start, v, ok := rowWith(rows, kindProcess, "start", "legion worker-shim")
	if !ok || v.Medium != "process" || start.From[0].File != "cmd/daemon/main.go" || !strings.Contains(v.How, "runs in daemon") {
		t.Fatalf("no start of legion worker-shim from the daemon:\n%s", dump(rows))
	}
	if v.Store != "child process" || v.Waits || len(start.Via) != 1 {
		t.Fatalf("the start is not one via for a child process the daemon does not wait for:\n%s", dump(rows))
	}
	ends := toEnds(start)
	if len(ends) != 1 || ends[0].File != "cmd/legion/main.go" || !strings.Contains(ends[0].Symbol, "runShim") {
		t.Fatalf("the start does not reach the worker-shim command's run function:\n%s", dump(rows))
	}
	receive, rv, ok := rowWith(rows, kindProcess, "receive", "legion worker-shim")
	if !ok || rv.Medium != "process" || len(toEnds(receive)) != 1 || !strings.Contains(toEnds(receive)[0].Symbol, "runShim") ||
		receive.From[0] != toEnds(receive)[0] || receive.From[0] != ends[0] {
		t.Fatalf("the receiving row is not at the worker-shim command's run function:\n%s", dump(rows))
	}
	if _, _, ok := rowWith(rows, kindProcess, "receive", "legion"); ok {
		t.Fatalf("a root command without a run function receives nothing:\n%s", dump(rows))
	}
}

func TestProcessReadsTheCommandHandedToTmux(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": cobraLegion,
		"cmd/legiond/main.go": `package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

type runtime struct {
	tmux, legion string
	run          func(context.Context, []string) error
}

func sibling(name string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(self), name), nil
}

func newRuntime(legion string) *runtime {
	r := &runtime{tmux: "/usr/bin/tmux", legion: legion}
	r.run = r.runTmux
	return r
}

func (r *runtime) runTmux(ctx context.Context, argv []string) error {
	return exec.CommandContext(ctx, r.tmux, argv[1:]...).Run()
}

func tmuxArgv(socket string, rest ...string) []string { return append([]string{"tmux", "-L", socket}, rest...) }

func paneCommand(command string) []string { return []string{"/bin/sh", "-c", command} }

func (r *runtime) open(ctx context.Context, window string, pane []string) error {
	return r.run(ctx, tmuxArgv("legion-x", append([]string{"new-window", "-d", "-t", "legion-x", "-n", window}, pane...)...))
}

func (r *runtime) kill(ctx context.Context, pane string) error {
	return r.run(ctx, tmuxArgv("legion-x", "kill-pane", "-t", pane))
}

func (r *runtime) launch(ctx context.Context, dir, inner string) error {
	command := "export PATH=/usr/bin && exec " + r.legion + " worker-shim --dir " + dir + " -- " + inner
	return r.open(ctx, "issue", paneCommand(command))
}

func main() {
	legion, _ := sibling("legion")
	r := newRuntime(legion)
	_ = r.launch(context.Background(), os.Args[1], os.Args[2])
	_ = r.kill(context.Background(), os.Args[3])
}
`,
	})
	rows := processRows(w)
	pane, v, ok := rowWith(rows, kindProcess, "start", "legion worker-shim")
	if !ok || v.Store != "tmux pane" || pane.From[0].File != "cmd/legiond/main.go" || !strings.Contains(pane.From[0].Expr, "r.open(") {
		t.Fatalf("no start of legion worker-shim in a tmux pane at the launch:\n%s", dump(rows))
	}
	ends := toEnds(pane)
	if len(ends) != 1 || !strings.Contains(ends[0].Symbol, "runShim") {
		t.Fatalf("the pane's command does not reach the worker-shim command:\n%s", dump(rows))
	}
	if len(pane.Via) != 1 || v.Waits {
		t.Fatalf("the pane row is not one via that does not wait:\n%s", dump(rows))
	}
	var window, kill *row
	for i, r := range rows {
		if r.Kind != kindProcess || r.Via[0].Role != "start" || r.Via[0].Name != "tmux" {
			continue
		}
		if r.To != (agentOutsideEnd{Thing: "outside|tmux"}) || r.Via[0].Open != "" {
			t.Fatalf("a tmux start does not end at the outside program tmux:\n%s", dump(rows))
		}
		switch {
		case strings.Contains(r.Via[0].How, "new-window"):
			window = &rows[i]
		case strings.Contains(r.Via[0].How, "kill-pane"):
			kill = &rows[i]
		}
	}
	if window == nil || window.From[0] != pane.From[0] || window.Via[0].Store != "child process" || !window.Via[0].Waits || len(window.Via) != 1 {
		t.Fatalf("no row of its own for the tmux client that opens the window and is waited for:\n%s", dump(rows))
	}
	if kill == nil || !strings.Contains(kill.From[0].Expr, "r.run(") {
		t.Fatalf("no tmux kill-pane start at the call that builds it:\n%s", dump(rows))
	}
}

const k8sDeps = "require (\n\tgolang.org/x/net v0.65.0\n\tgolang.org/x/oauth2 v0.38.0\n\tgolang.org/x/sys v0.51.0\n\tgolang.org/x/term v0.49.0\n\tgolang.org/x/text v0.45.0\n\tgolang.org/x/time v0.16.0\n\tk8s.io/api v0.37.1\n\tk8s.io/apimachinery v0.37.1\n\tk8s.io/client-go v0.37.1\n)\n"

func TestKubernetesTypedClientCreate(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"pods/pods.go": `package pods

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const namespace = "agents"

func Create(ctx context.Context, c kubernetes.Interface) {
	_, _ = c.CoreV1().Pods(namespace).Create(ctx, &corev1.Pod{}, metav1.CreateOptions{})
}

func Watch(ctx context.Context, c kubernetes.Interface, ns string) {
	_, _ = c.CoreV1().Secrets(ns).Watch(ctx, metav1.ListOptions{})
}
`,
	})
	rows := kubernetesRows(w)
	create, v, ok := rowWith(rows, kindKubernetes, "create", "v1 Pod")
	if !ok || v.Medium != "kubernetes" || v.Store != "agents" || create.From[0].File != "pods/pods.go" {
		t.Fatalf("no create of v1 Pod in namespace agents:\n%s", dump(rows))
	}
	if _, v, ok := rowWith(rows, kindKubernetes, "watch", "v1 Secret"); !ok || v.Store != "" {
		t.Fatalf("no watch of v1 Secret with a run-time namespace:\n%s", dump(rows))
	}
}

func TestKubernetesDynamicClientGroupVersionResource(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"sandbox/sandbox.go": `package sandbox

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var sandboxGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1alpha1", Resource: "sandboxes"}

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

type sandbox struct{ metav1.TypeMeta }

func Manifest() sandbox {
	return sandbox{TypeMeta: metav1.TypeMeta{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox"}}
}

type Runtime struct {
	dyn       dynamic.Interface
	namespace string
}

func New(d dynamic.Interface) *Runtime { return &Runtime{dyn: d, namespace: "legion"} }

func (r *Runtime) client() dynamic.ResourceInterface { return r.dyn.Resource(sandboxGVR).Namespace(r.namespace) }

func (r *Runtime) Make(ctx context.Context, u *unstructured.Unstructured) {
	_, _ = r.client().Create(ctx, u, metav1.CreateOptions{})
}

func (r *Runtime) CRD(ctx context.Context, name string) {
	_, _ = r.dyn.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{})
}
`,
	})
	rows := kubernetesRows(w)
	if _, v, ok := rowWith(rows, kindKubernetes, "create", "agents.x-k8s.io/v1alpha1 Sandbox"); !ok || v.Store != "legion" {
		t.Fatalf("no create of the Sandbox kind in namespace legion:\n%s", dump(rows))
	}
	if _, v, ok := rowWith(rows, kindKubernetes, "read", "apiextensions.k8s.io/v1 resource:customresourcedefinitions"); !ok || !strings.Contains(v.How, "the code names only the resource") {
		t.Fatalf("no read of the CRD resource, named by its resource:\n%s", dump(rows))
	}
}

func agentStreamFiles() map[string]string {
	return map[string]string{
		"shimwire/frames.go": `package shimwire

import (
	"bufio"
	"encoding/json"
	"io"
)

type Frame interface{ FrameType() string }

type Hello2 struct{ Token string }
type HelloAck struct{}
type LauncherHello struct{ Token string }
type LauncherHelloAck struct{}
type Prompt struct{ ID string }
type Response struct{ ID string }
type Stop struct{ ID string }
type StopResult struct{ ID string }

func (Hello2) FrameType() string           { return "hello2" }
func (HelloAck) FrameType() string         { return "hello_ack" }
func (LauncherHello) FrameType() string    { return "launcher_hello" }
func (LauncherHelloAck) FrameType() string { return "launcher_hello_ack" }
func (Prompt) FrameType() string           { return "prompt" }
func (Response) FrameType() string         { return "response" }
func (Stop) FrameType() string             { return "stop" }
func (StopResult) FrameType() string       { return "stop_result" }

type Writer struct{ dst io.Writer }

func NewWriter(dst io.Writer) *Writer { return &Writer{dst} }

func (w *Writer) WriteLine(line []byte) error {
	_, err := w.dst.Write(append(line, '\n'))
	return err
}

func (w *Writer) WriteFrame(f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return w.WriteLine(b)
}

type Reader struct{ s *bufio.Scanner }

func NewReader(src io.Reader) *Reader { return &Reader{bufio.NewScanner(src)} }

func (r *Reader) ReadLine() ([]byte, error) {
	if !r.s.Scan() {
		return nil, io.EOF
	}
	return r.s.Bytes(), nil
}

func Decode(line []byte) (Frame, error) {
	var head struct{ Type string }
	if err := json.Unmarshal(line, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case "hello2":
		var f Hello2
		return f, json.Unmarshal(line, &f)
	case "launcher_hello":
		var f LauncherHello
		return f, json.Unmarshal(line, &f)
	case "prompt":
		var f Prompt
		return f, json.Unmarshal(line, &f)
	case "response":
		var f Response
		return f, json.Unmarshal(line, &f)
	case "stop":
		var f Stop
		return f, json.Unmarshal(line, &f)
	case "stop_result":
		var f StopResult
		return f, json.Unmarshal(line, &f)
	}
	return HelloAck{}, nil
}
`,
		"stream/listener.go": `package stream

import (
	"net"

	"example.org/fixture/shimwire"
)

type Listener struct {
	ln       net.Listener
	sessions *launchers
}

func (l *Listener) Serve() {
	for {
		nc, err := l.ln.Accept()
		if err != nil {
			return
		}
		go l.serve(nc)
	}
}

func (l *Listener) serve(nc net.Conn) {
	src := shimwire.NewReader(nc)
	line, err := src.ReadLine()
	if err != nil {
		return
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return
	}
	if hello, ok := frame.(shimwire.LauncherHello); ok {
		session := l.sessions.accept(hello)
		_ = shimwire.NewWriter(nc).WriteFrame(shimwire.LauncherHelloAck{})
		session.serve(nc, src)
		return
	}
	if hello, ok := frame.(shimwire.Hello2); ok {
		l.register(nc, hello).read(src)
	}
}

func (l *Listener) register(nc net.Conn, hello shimwire.Hello2) *Conn {
	conn := newConn(nc)
	_ = conn.w.WriteFrame(shimwire.HelloAck{})
	return conn
}
`,
		"stream/conn.go": `package stream

import (
	"net"

	"example.org/fixture/shimwire"
)

type Conn struct {
	w       *shimwire.Writer
	answers map[string]chan shimwire.Frame
	last    string
}

func newConn(nc net.Conn) *Conn {
	return &Conn{w: shimwire.NewWriter(nc), answers: map[string]chan shimwire.Frame{}}
}

func (c *Conn) read(src *shimwire.Reader) {
	for {
		line, err := src.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		c.dispatch(frame)
	}
}

func (c *Conn) dispatch(frame shimwire.Frame) {
	switch f := frame.(type) {
	case shimwire.Response:
		if ch := c.answers[f.ID]; ch != nil {
			ch <- f
		}
	}
	if _, again := frame.(shimwire.Response); again {
		c.last = "response"
	}
}

func (c *Conn) Prompt(id string) (string, error) {
	answer := make(chan shimwire.Frame, 1)
	c.answers[id] = answer
	if err := c.w.WriteFrame(shimwire.Prompt{ID: id}); err != nil {
		return "", err
	}
	got := <-answer
	r, ok := got.(shimwire.Response)
	if !ok {
		return "", nil
	}
	return r.ID, nil
}

func (c *Conn) Shutdown() error { return c.w.WriteFrame(shimwire.Stop{ID: "shutdown"}) }
`,
		"stream/launcher.go": `package stream

import (
	"io"
	"net"

	"example.org/fixture/shimwire"
)

type launchers struct{}

type launcherSession struct {
	write   *shimwire.Writer
	waiters map[string]chan shimwire.Frame
}

func (d *launchers) accept(hello shimwire.LauncherHello) *launcherSession {
	return &launcherSession{waiters: map[string]chan shimwire.Frame{}}
}

func (s *launcherSession) serve(nc net.Conn, src *shimwire.Reader) {
	s.write = shimwire.NewWriter(nc)
	for {
		line, err := src.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		switch f := frame.(type) {
		case shimwire.StopResult:
			if ch := s.waiters[f.ID]; ch != nil {
				ch <- f
			}
		}
	}
}

// stopAll calls Stop: SSA builds the methods of an unexported type only where code reaches them.
func stopAll(s *launcherSession) error { return s.Stop("all") }

func (s *launcherSession) Stop(id string) error {
	waiter := make(chan shimwire.Frame, 1)
	s.waiters[id] = waiter
	if err := s.write.WriteFrame(shimwire.Stop{ID: id}); err != nil {
		return err
	}
	answer := <-waiter
	if _, ok := answer.(shimwire.StopResult); !ok {
		return io.EOF
	}
	return nil
}
`,
		"shim/shim.go": `package shim

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net"
	"os/exec"

	"example.org/fixture/shimwire"
)

type shim struct{ w *shimwire.Writer }

// Run holds the connection in a closure, as shim.connect does, and hands each line it reads to
// fromDaemon.
func Run(address string) error {
	conn, err := net.Dial("unix", address)
	if err != nil {
		return err
	}
	defer context.AfterFunc(context.Background(), func() { _ = conn.Close() })()
	w := shimwire.NewWriter(conn)
	if err := w.WriteFrame(shimwire.Hello2{Token: "t"}); err != nil {
		return err
	}
	r := shimwire.NewReader(conn)
	s := &shim{w: w}
	for {
		line, err := r.ReadLine()
		if err != nil {
			return err
		}
		if s.fromDaemon(line) {
			return nil
		}
	}
}

func (s *shim) fromDaemon(line []byte) bool {
	frame, err := shimwire.Decode(line)
	if err != nil {
		return false
	}
	switch f := frame.(type) {
	case shimwire.HelloAck:
		own, _ := json.Marshal(shimwire.Response{ID: "own"})
		_ = s.w.WriteLine(own)
	case shimwire.Prompt:
		_ = s.w.WriteFrame(shimwire.Response{ID: f.ID})
	case shimwire.Stop:
		return true
	}
	return false
}

func Digest() [32]byte {
	b, _ := json.Marshal(shimwire.Prompt{ID: "x"})
	return sha256.Sum256(b)
}

func ToChild(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return shimwire.NewWriter(stdin).WriteFrame(shimwire.Prompt{ID: "child"})
}
`,
		"launcher/launcher.go": `package launcher

import (
	"context"
	"net"

	"example.org/fixture/shimwire"
)

// commandQueue is launcher.go's: read takes each frame from the connection and keeps a count of
// stops; Run takes the frames from the queue and answers them.
type readCommand struct {
	frame shimwire.Frame
	err   error
}

// current is the writer of the live connection, as manager.writer is.
var current *shimwire.Writer

type commandQueue struct {
	frames []readCommand
	stops  int
}

func (q *commandQueue) read(reader *shimwire.Reader) {
	for {
		frame, err := readFrame(reader)
		next := readCommand{frame: frame, err: err}
		switch frame.(type) {
		case shimwire.Stop:
			q.stops++
		}
		q.frames = append(q.frames, next)
		if err != nil {
			return
		}
	}
}

func (q *commandQueue) next() readCommand {
	next := q.frames[0]
	q.frames[0] = readCommand{}
	q.frames = q.frames[1:]
	return next
}

func Run(address string) error {
	conn, err := net.Dial("unix", address)
	if err != nil {
		return err
	}
	stopClose := context.AfterFunc(context.Background(), func() { _ = conn.Close() })
	defer stopClose()
	writer := shimwire.NewWriter(conn)
	current = writer
	defer func() {
		if current == writer {
			current = nil
		}
	}()
	if err := writer.WriteFrame(shimwire.LauncherHello{Token: "t"}); err != nil {
		return err
	}
	reader := shimwire.NewReader(conn)
	frame, err := readFrame(reader)
	if err != nil {
		return err
	}
	if _, ok := frame.(shimwire.LauncherHelloAck); !ok {
		return nil
	}
	commands := &commandQueue{}
	go commands.read(reader)
	for {
		next := commands.next()
		if next.err != nil {
			return next.err
		}
		switch f := next.frame.(type) {
		case shimwire.Stop:
			if err := writer.WriteFrame(shimwire.StopResult{ID: f.ID}); err != nil {
				return err
			}
		case shimwire.Prompt:
			if err := writer.WriteFrame(shimwire.Response{ID: f.ID}); err != nil {
				return err
			}
		}
	}
}

func readFrame(r *shimwire.Reader) (shimwire.Frame, error) {
	line, err := r.ReadLine()
	if err != nil {
		return nil, err
	}
	return shimwire.Decode(line)
}
`,
		"bridge/bridge.go": `package bridge

import (
	"io"
	"os"

	"example.org/fixture/shimwire"
)

type read struct {
	frame shimwire.Frame
	err   error
}

func frames(in io.Reader) <-chan read {
	out := make(chan read)
	go func() {
		r := shimwire.NewReader(in)
		for {
			line, err := r.ReadLine()
			if err != nil {
				close(out)
				return
			}
			f, err := shimwire.Decode(line)
			out <- read{f, err}
		}
	}()
	return out
}

func Run() error {
	w := shimwire.NewWriter(os.Stdout)
	for got := range frames(os.Stdin) {
		if got.err != nil {
			continue
		}
		switch f := got.frame.(type) {
		case shimwire.Prompt:
			if err := w.WriteFrame(shimwire.Response{ID: f.ID}); err != nil {
				return err
			}
		}
	}
	return nil
}
`,
	}
}

func agentCodexFiles() map[string]string {
	files := agentStreamFiles()
	files["cmd/legion/main.go"] = `package main

import (
	"context"
	"io"
	"os"

	"github.com/spf13/cobra"

	"example.org/fixture/codex"
)

func newBridgeCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: "codex-bridge"}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return codex.Run(context.Background(), cmd.InOrStdin(), stdout)
	}
	return cmd
}

func newRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{Use: "legion"}
	root.SetErr(stderr)
	root.AddCommand(newBridgeCommand(stdout))
	return root
}

func runIn(stdout, stderr io.Writer) error { return newRoot(stdout, stderr).Execute() }

func run(stdout, stderr io.Writer) error { return runIn(stdout, stderr) }

func main() { _ = run(os.Stdout, os.Stderr) }
`
	files["codex/codex.go"] = `package codex

import (
	"context"
	"io"

	"example.org/fixture/shimwire"
)

type wireRead[T any] struct {
	value T
	err   error
}

func receive[T any](ctx context.Context, read func() (T, error)) <-chan wireRead[T] {
	messages := make(chan wireRead[T])
	go func() {
		defer close(messages)
		for ctx.Err() == nil {
			value, err := read()
			messages <- wireRead[T]{value, err}
			if err != nil {
				return
			}
		}
	}()
	return messages
}

func shimReader(ctx context.Context, in io.Reader) <-chan wireRead[shimwire.Frame] {
	reader := shimwire.NewReader(in)
	return receive(ctx, func() (shimwire.Frame, error) {
		line, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		return shimwire.Decode(line)
	})
}

type bridge struct{ shim *shimwire.Writer }

func Run(ctx context.Context, in io.Reader, out io.Writer) error { return serve(ctx, in, out) }

func serve(ctx context.Context, in io.Reader, out io.Writer) error {
	b := &bridge{shim: shimwire.NewWriter(out)}
	for read := range shimReader(ctx, in) {
		if read.err != nil {
			return read.err
		}
		if err := b.fromShim(read.value); err != nil {
			return err
		}
	}
	return nil
}

func (b *bridge) reply(id string) error { return b.shim.WriteFrame(shimwire.StopResult{ID: id}) }

func (b *bridge) fromShim(frame shimwire.Frame) error {
	switch f := frame.(type) {
	case shimwire.Stop:
		return b.reply(f.ID)
	}
	return nil
}
`
	return files
}

// A bridge's frames go over its process's standard output when the byte stream comes down
// through parameters from the root's os.Stdout, as cli.go hands it to the codex-bridge command,
// and the bridge keeps its writer in a field. Its frames come from cobra's InOrStdin, which is
// the process's standard input unless the code hands SetIn something else: os.Stdin through
// parameters is still standard input, a reader in memory is not.
func TestStreamBridgeOverStandardIOThroughParameters(t *testing.T) {
	const stdio = "shimwire over a child process's stdin and stdout"
	for _, tc := range []struct {
		name, setIn, imports string
		stdin                bool
	}{
		{name: "no SetIn", stdin: true},
		{name: "SetIn of os.Stdin through parameters", setIn: "root.SetIn(stdin)", stdin: true},
		{name: "SetIn of a reader in memory", setIn: `root.SetIn(strings.NewReader("stop"))`, imports: `"strings"`, stdin: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := agentCodexFiles()
			main := files["cmd/legion/main.go"]
			for _, edit := range [][2]string{
				{`root := &cobra.Command{Use: "legion"}`, `root := &cobra.Command{Use: "legion"}` + "\n\t" + tc.setIn},
				{"func newRoot(stdout, stderr io.Writer)", "func newRoot(stdin io.Reader, stdout, stderr io.Writer)"},
				{"newRoot(stdout, stderr).Execute()", "newRoot(os.Stdin, stdout, stderr).Execute()"},
				{`"os"`, `"os"` + "\n\t" + tc.imports},
			} {
				if strings.Count(main, edit[0]) != 1 {
					t.Fatalf("the fixture has no single %q", edit[0])
				}
				main = strings.Replace(main, edit[0], edit[1], 1)
			}
			files["cmd/legion/main.go"] = main + "\nvar _ = io.Discard\n"
			w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", files)
			rows := streamRows(w)
			if _, v, ok := agentStreamSend(rows, "stop_result", "codex/codex.go", "reply"); !ok || v.Store != stdio {
				t.Fatalf("the bridge's reply is not on its standard output:\n%s", dump(rows))
			}
			store, found := "", false
			for _, r := range rows {
				if r.Kind == kindStream && r.Via[0].Role == "receive" && r.Via[0].Name == "stop" && r.From[0].File == "codex/codex.go" {
					store, found = r.Via[0].Store, true
				}
			}
			if !found {
				t.Fatalf("no receive row for the bridge's stop:\n%s", dump(rows))
			}
			if (store == stdio) != tc.stdin {
				t.Errorf("the bridge's stop is received on %q; on standard input: %v, want %v\n%s", store, store == stdio, tc.stdin, dump(rows))
			}
		})
	}
}

func agentStreamSend(rows []row, name, file, fn string) (row, via, bool) {
	for _, r := range rows {
		if r.Kind == kindStream && r.Via[0].Role == "send" && r.Via[0].Name == name && r.From[0].File == file && strings.Contains(r.From[0].Symbol, fn) {
			return r, r.Via[0], true
		}
	}
	return row{}, via{}, false
}

// A frame joins only across the connection it travels on: the listener tells its two kinds
// apart by the hello it reads, and makes an endpoint for each; the dialing side names the
// connection by the hello it writes first. The stop the daemon writes to a launcher joins the
// launcher's case, not the shim's case for the same frame type, and the stop it writes to a shim
// joins the shim's.
func TestStreamFrameJoinsOnlyAcrossItsConnection(t *testing.T) {
	w := agentFixture(t, "", agentStreamFiles())
	rows := streamRows(w)
	const worker, launcher, stdio = "shimwire connection opened by hello2", "shimwire connection opened by launcher_hello", "shimwire over a child process's stdin and stdout"
	expect := func(name, file, fn, store, caseFile string) {
		t.Helper()
		send, v, ok := agentStreamSend(rows, name, file, fn)
		if !ok || v.Store != store {
			t.Fatalf("no %s send on the %s from %s:\n%s", name, store, fn, dump(rows))
		}
		ends := toEnds(send)
		if caseFile == "" {
			if len(ends) != 0 {
				t.Fatalf("the %s send from %s joins a case:\n%s", name, fn, dump(rows))
			}
			return
		}
		if len(ends) != 1 || ends[0].File != caseFile {
			t.Fatalf("the %s send from %s does not join only the case in %s:\n%s", name, fn, caseFile, dump(rows))
		}
	}
	expect("prompt", "stream/conn.go", "Prompt", worker, "shim/shim.go")
	expect("stop", "stream/launcher.go", "Stop", launcher, "launcher/launcher.go")
	expect("stop", "stream/conn.go", "Shutdown", worker, "shim/shim.go")
	expect("hello2", "shim/shim.go", "Run", worker, "stream/listener.go")
	expect("launcher_hello", "launcher/launcher.go", "Run", launcher, "stream/listener.go")
	expect("launcher_hello_ack", "stream/listener.go", "serve", launcher, "launcher/launcher.go")
	expect("hello_ack", "stream/listener.go", "register", worker, "shim/shim.go")
	expect("stop_result", "launcher/launcher.go", "Run", launcher, "stream/launcher.go")
	expect("prompt", "shim/shim.go", "ToChild", stdio, "bridge/bridge.go")
	expect("response", "bridge/bridge.go", "Run", stdio, "")
}

// A type test is a receive only on a frame that came from the connection: not on a local
// waiter's answer from a channel of frames, and not on a frame a test for the same type already
// took. A frame handed through a channel of another element (a decoded read) is still a receive.
func TestStreamReceiveIsTheDispatchCaseNotALocalWaiter(t *testing.T) {
	w := agentFixture(t, "", agentStreamFiles())
	rows := streamRows(w)
	for _, r := range rows {
		if r.Kind != kindStream || r.Via[0].Role != "receive" {
			continue
		}
		switch {
		case strings.Contains(r.From[0].Symbol, "Conn).Prompt"), strings.Contains(r.From[0].Symbol, "launcherSession).Stop"):
			t.Fatalf("a local waiter's type test is a receive:\n%s", dump(rows))
		case r.From[0].File == "stream/conn.go" && r.From[0].Expr != "case shimwire.Response:":
			t.Fatalf("a second test of a taken frame is a receive:\n%s", dump(rows))
		}
	}
	if receive, v, ok := rowWith(rows, kindStream, "receive", "response"); !ok || receive.From[0].Expr != "case shimwire.Response:" || v.Store != "shimwire connection opened by hello2" {
		t.Fatalf("no receive of response at the worker connection's dispatch case:\n%s", dump(rows))
	}
	found := false
	for _, r := range rows {
		if r.Kind == kindStream && r.Via[0].Role == "receive" && r.From[0].File == "bridge/bridge.go" && r.Via[0].Store == "shimwire over a child process's stdin and stdout" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the bridge's case on a frame handed through a channel of reads is not a receive on its standard input:\n%s", dump(rows))
	}
}

// The receive is the first type test on a frame after it leaves the connection: the launcher's
// command queue tests a stop as it reads it, so the dispatch switch that later takes the frame
// from the queue is a second look; a frame the queue does not test is received at the dispatch.
func TestStreamReceiveIsTheFirstTestAfterTheConnection(t *testing.T) {
	w := agentFixture(t, "", agentStreamFiles())
	rows := streamRows(w)
	var stops, prompts []string
	for _, r := range rows {
		if r.Kind != kindStream || r.Via[0].Role != "receive" || r.From[0].File != "launcher/launcher.go" {
			continue
		}
		if r.Via[0].Store != "shimwire connection opened by launcher_hello" {
			t.Fatalf("a launcher receive is not on its connection:\n%s", dump(rows))
		}
		switch r.Via[0].Name {
		case "stop":
			stops = append(stops, r.From[0].Symbol)
		case "prompt":
			prompts = append(prompts, r.From[0].Symbol)
		}
	}
	if len(stops) != 1 || !strings.HasSuffix(stops[0], "commandQueue).read") || len(prompts) != 1 || !strings.HasSuffix(prompts[0], "launcher.Run") {
		t.Fatalf("stop receives at %v, prompt receives at %v; want the queue's read and Run:\n%s", stops, prompts, dump(rows))
	}
}

// A frame encoded for a frame writer is a send; one encoded for a digest is not. A sender that
// blocks for the answer on a channel of frames waits, as does a hello that reads its
// acknowledgement; an answer written in a read loop does not.
func TestStreamSendsAndWaits(t *testing.T) {
	w := agentFixture(t, "", agentStreamFiles())
	rows := streamRows(w)
	for _, r := range rows {
		if r.Kind == kindStream && r.Via[0].Role == "send" && strings.Contains(r.From[0].Symbol, "Digest") {
			t.Fatalf("a frame encoded for a digest is a send:\n%s", dump(rows))
		}
	}
	own := false
	for _, r := range rows {
		if r.Kind == kindStream && r.Via[0].Role == "send" && r.Via[0].Name == "response" && strings.Contains(r.From[0].Expr, "json.Marshal") {
			own = true
		}
	}
	if !own {
		t.Fatalf("a frame encoded and written as a line is not a send:\n%s", dump(rows))
	}
	waits := map[string]bool{"Prompt": true, "Stop": true, "Run hello2": true, "Run launcher_hello": true, "fromDaemon response": false, "Run stop_result": false, "Shutdown": false}
	for key, want := range waits {
		fn, name, _ := strings.Cut(key, " ")
		found := false
		for _, r := range rows {
			if r.Kind != kindStream || r.Via[0].Role != "send" || !strings.HasSuffix(r.From[0].Symbol, fn) || (name != "" && r.Via[0].Name != name) {
				continue
			}
			if strings.Contains(r.From[0].Expr, "json.Marshal") {
				continue
			}
			found = true
			if r.Via[0].Waits != want {
				t.Errorf("send %s from %s waits = %v, want %v", r.Via[0].Name, r.From[0].Symbol, r.Via[0].Waits, want)
			}
		}
		if !found {
			t.Errorf("no send from %s %s", fn, name)
		}
	}
	if t.Failed() {
		t.Log(dump(rows))
	}
}

// A frame read from a child's standard output, or from the program's own standard input, comes
// over the child's stdin and stdout: read with any of the reader's line methods, copied, or handed
// through a channel by a generic reader goroutine. The sends on that connection join those
// receives.
func TestStreamStdioReceivesTakeTheirConnection(t *testing.T) {
	files := agentStreamFiles()
	files["shimwire/original.go"] = `package shimwire

import "io"

func (r *Reader) ReadLineWithOriginal() ([]byte, []byte, error) {
	if !r.s.Scan() {
		return nil, nil, io.EOF
	}
	line := r.s.Bytes()
	return line, line, nil
}
`
	files["bridge/bridge.go"] = `package bridge

import (
	"context"
	"errors"
	"io"
	"os"

	"example.org/fixture/shimwire"
)

type wireRead[T any] struct {
	value T
	err   error
}

func receive[T any](ctx context.Context, read func() (T, error)) <-chan wireRead[T] {
	messages := make(chan wireRead[T])
	go func() {
		defer close(messages)
		for ctx.Err() == nil {
			value, err := read()
			if err != nil {
				messages <- wireRead[T]{err: errors.New("read failed")}
				return
			}
			select {
			case messages <- wireRead[T]{value: value}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return messages
}

func shimReader(ctx context.Context, in io.Reader) <-chan wireRead[shimwire.Frame] {
	reader := shimwire.NewReader(in)
	return receive(ctx, func() (shimwire.Frame, error) {
		line, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		return shimwire.Decode(line)
	})
}

func numbers(ctx context.Context) <-chan wireRead[int] {
	return receive(ctx, func() (int, error) { return 1, nil })
}

type bridge struct{ shim *shimwire.Writer }

func Run(ctx context.Context) error {
	b := &bridge{shim: shimwire.NewWriter(os.Stdout)}
	shim := shimReader(ctx, os.Stdin)
	counts := numbers(ctx)
	for {
		select {
		case read := <-shim:
			if read.err != nil {
				return read.err
			}
			b.fromShim(read.value)
		case <-counts:
		}
	}
}

func (b *bridge) fromShim(frame shimwire.Frame) {
	switch f := frame.(type) {
	case shimwire.Prompt:
		_ = b.shim.WriteFrame(shimwire.Response{ID: f.ID})
	}
}
`
	files["harness/harness.go"] = `package harness

import (
	"bytes"
	"os/exec"

	"example.org/fixture/shimwire"
)

type harness struct{ in *shimwire.Writer }

func Run(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	h := &harness{in: shimwire.NewWriter(stdin)}
	_ = h.in.WriteFrame(shimwire.Prompt{ID: "p"})
	r := shimwire.NewReader(stdout)
	for {
		line, original, err := r.ReadLineWithOriginal()
		if err != nil {
			return err
		}
		h.line(bytes.Clone(line), original)
	}
}

func (h *harness) line(line, original []byte) {
	frame, err := shimwire.Decode(line)
	if err != nil {
		return
	}
	switch frame.(type) {
	case shimwire.Response:
		_ = original
	}
}
`
	files["relay/relay.go"] = `package relay

import (
	"os"

	"example.org/fixture/shimwire"
)

type frameRead struct {
	frame shimwire.Frame
	err   error
}

func Run(done <-chan struct{}) {
	reads := make(chan frameRead)
	go func() {
		r := shimwire.NewReader(os.Stdin)
		for {
			line, err := r.ReadLine()
			if err != nil {
				close(reads)
				return
			}
			frame, err := shimwire.Decode(line)
			reads <- frameRead{frame: frame, err: err}
		}
	}()
	for {
		select {
		case read := <-reads:
			switch read.frame.(type) {
			case shimwire.Prompt:
			}
		case <-done:
			return
		}
	}
}
`
	w := agentFixture(t, "", files)
	rows := streamRows(w)
	stores := map[string]string{}
	joined := map[string]bool{}
	for _, r := range rows {
		if r.Kind != kindStream {
			continue
		}
		v := r.Via[0]
		pkg, _, _ := strings.Cut(r.From[0].File, "/")
		switch {
		case v.Role == "receive" && (pkg == "bridge" || pkg == "harness" || pkg == "relay"):
			stores[pkg+" "+v.Name] = v.Store
		case v.Role == "send" && (pkg == "bridge" || pkg == "harness"):
			for _, e := range toEnds(r) {
				other, _, _ := strings.Cut(e.File, "/")
				if other != pkg {
					joined[pkg+" "+v.Name] = true
				}
			}
		}
	}
	for _, k := range []string{"bridge prompt", "harness response", "relay prompt"} {
		if stores[k] != agentStoreStdio {
			t.Errorf("receive %s is on %q, want %q", k, stores[k], agentStoreStdio)
		}
	}
	for _, k := range []string{"bridge response", "harness prompt"} {
		if !joined[k] {
			t.Errorf("send %s joins no receive in another package", k)
		}
	}
	if t.Failed() {
		t.Log(dump(rows))
	}
}

// A bridge that writes its frames into a buffer in memory, takes each line out, and hands it to
// an output that writes it on the process's standard output sends those frames on standard
// output, as claudebridge does. When the output writes to memory, the frames go to no process.
func TestStreamFramesWrittenIntoABufferGoWhereTheBufferIsWritten(t *testing.T) {
	const stdio = "shimwire over a child process's stdin and stdout"
	for _, tc := range []struct {
		name, out string
		stdio     bool
	}{
		{name: "standard output", out: "os.Stdout", stdio: true},
		{name: "memory", out: "&bytes.Buffer{}", stdio: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := agentStreamFiles()
			files["relayout/relayout.go"] = `package relayout

import (
	"bytes"
	"io"
	"os"

	"example.org/fixture/shimwire"
)

var _ = os.Stdout

type lineCopy struct{ line []byte }

func (c *lineCopy) Write(p []byte) (int, error) {
	c.line = bytes.Clone(p)
	return len(p), nil
}

func (c *lineCopy) take() []byte {
	line := c.line
	c.line = nil
	return line
}

func (c *lineCopy) reset() { c.line = nil }

type line struct{ data []byte }

type output struct{ next chan line }

func newOutput(w io.Writer) *output {
	o := &output{next: make(chan line, 1)}
	go func() {
		for l := range o.next {
			_, _ = w.Write(l.data)
		}
	}()
	return o
}

func (o *output) put(data []byte) { o.next <- line{data: data} }

type bridge struct {
	encoded lineCopy
	frames  *shimwire.Writer
	toShim  *output
}

func Run() {
	b := &bridge{}
	b.frames = shimwire.NewWriter(&b.encoded)
	b.encoded.reset()
	b.toShim = newOutput(` + tc.out + `)
	b.emit(shimwire.Response{ID: "r"})
}

func (b *bridge) emit(f shimwire.Frame) {
	if err := b.frames.WriteFrame(f); err != nil {
		return
	}
	b.toShim.put(b.encoded.take())
}
`
			w := agentFixture(t, "", files)
			rows := streamRows(w)
			_, v, ok := agentStreamSend(rows, "response", "relayout/relayout.go", "Run")
			if !ok {
				t.Fatalf("no send row for the bridge's response:\n%s", dump(rows))
			}
			if (v.Store == stdio) != tc.stdio {
				t.Errorf("the bridge's response is sent on %q (%s); on standard output: %v, want %v\n%s", v.Store, v.How, v.Store == stdio, tc.stdio, dump(rows))
			}
			if said := v.How + " " + v.Open; !strings.Contains(said, "takes them with take") || strings.Contains(said, "reset") {
				t.Errorf("the bridge's response does not say take, and only take, takes the bytes out: %s", said)
			}
		})
	}
}

// A bridge that listens on a Unix socket, reads JSON lines from each connection it accepts, and
// tells them apart by a string field takes each kind at the case whose whole condition compares
// that field: claudebridge's inbox. The connection is named by each environment variable that
// hands the socket's path to the child, a row for each. The same switch over standard input is no
// inbox.
func TestSocketInboxReceivesEachKind(t *testing.T) {
	files := map[string]string{"inbox/inbox.go": `package inbox

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
)

const Variable = "LEGION_X_INBOX"

const StopVariable = "LEGION_X_INBOX_STOP"

type inbox struct {
	path     string
	listener net.Listener
}

func listen(dir string) (*inbox, error) {
	path := filepath.Join(dir, "inbox.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	in := &inbox{path: path, listener: listener}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				serve(conn)
			}()
		}
	}()
	return in, nil
}

type Delivery struct {
	ID string ` + "`json:\"id\"`" + `
}

func serve(conn net.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := bufio.NewReaderSize(conn, 64<<10)
		var last struct{ Kind string }
		for {
			raw, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var d struct {
				Delivery
				Kind string ` + "`json:\"kind\"`" + `
			}
			refusal := ""
			switch err := json.Unmarshal(raw, &d); {
			case err != nil:
				refusal = "malformed"
			case last.Kind == "stop":
				refusal = "stopped"
			case d.Kind == last.Kind:
				refusal = "repeated"
			case d.Kind == "" && d.ID == "":
				refusal = "no id"
			case d.Kind == "":
				deliver(d.ID)
			case d.Kind == "capabilities":
				deliver(d.ID)
			case d.Kind == "stop" && d.ID == "":
				refusal = "no id"
			case d.Kind == "stop":
				deliver(d.ID)
			case d.Kind != "ping":
				refusal = "unknown"
			default:
				deliver(d.ID)
			}
			last.Kind = d.Kind
			_ = refusal
		}
	}()
	<-done
}

func deliver(string) {}

func stdin() {
	reader := bufio.NewReader(os.Stdin)
	raw, _ := reader.ReadBytes('\n')
	var d struct {
		Kind string ` + "`json:\"kind\"`" + `
	}
	switch err := json.Unmarshal(raw, &d); {
	case err != nil:
	case d.Kind == "turns":
		deliver(d.Kind)
	}
}

func inherit(f *os.File) {
	listener, err := net.FileListener(f)
	if err != nil {
		return
	}
	conn, _ := listener.Accept()
	reader := bufio.NewReader(conn)
	raw, _ := reader.ReadBytes('\n')
	var d struct {
		Kind string ` + "`json:\"kind\"`" + `
	}
	switch err := json.Unmarshal(raw, &d); {
	case err != nil:
	case d.Kind == "inherited":
		deliver(d.Kind)
	}
}

func Run(argv []string) error {
	in, err := listen(os.TempDir())
	if err != nil {
		return err
	}
	stdin()
	inherit(os.Stdin)
	println("the inbox listens at " + in.path)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), Variable+"="+in.path, StopVariable+"="+in.path)
	return cmd.Run()
}
`}
	w := agentFixture(t, "", files)
	rows := agentSocketRows(w)
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%s %s %s %s:%d", r.Kind, r.Via[0].Role, r.Via[0].Name, r.From[0].File, r.From[0].Line)+" "+r.Via[0].Store)
	}
	want := []string{
		"stream receive (no kind) inbox/inbox.go:71 LEGION_X_INBOX",
		"stream receive (no kind) inbox/inbox.go:71 LEGION_X_INBOX_STOP",
		"stream receive capabilities inbox/inbox.go:73 LEGION_X_INBOX",
		"stream receive capabilities inbox/inbox.go:73 LEGION_X_INBOX_STOP",
		"stream receive stop inbox/inbox.go:77 LEGION_X_INBOX",
		"stream receive stop inbox/inbox.go:77 LEGION_X_INBOX_STOP",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("inbox receives:\n got %q\nwant %q\n%s", got, want, dump(rows))
	}
	for _, r := range rows {
		if !strings.Contains(r.Via[0].How, "; the socket's path is handed to the child as LEGION_X_INBOX (inbox/inbox.go:133) and as LEGION_X_INBOX_STOP (inbox/inbox.go:133);") {
			t.Errorf("the %s receive does not name each environment entry that hands the path on, and only those: %s", r.Via[0].Name, r.Via[0].How)
		}
	}
}

// A dial connects to the program that a start hands the dialed address: the address itself, as a
// word or a part of one (codex app-server's --listen unix://<socket>), or a constant directory the
// address is joined under, as a word (vwsd's --run /vws/run, with the client's run directory chosen
// by cmp.Or). A start handed only the socket's file name is not handed where the socket is, and a
// dial whose address no start is handed connects to nothing the code shows.
func TestDialConnectsToTheProgramHandedItsAddress(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"codex/server.go": `package codex

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

func Run(ctx context.Context, argv []string) error {
	dir, err := os.MkdirTemp("", "codex-")
	if err != nil {
		return err
	}
	socket := filepath.Join(dir, "queue.sock")
	args := append(append(slices.Clone(argv), "--listen", "unix://"+socket), "--color", "never")
	if len(argv) > 2 {
		args = append(args, argv[2:]...)
	}
	cmd := exec.CommandContext(ctx, "codex", args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	conn, err := connect(ctx, socket)
	if err != nil {
		return err
	}
	return conn.Close()
}

func connect(ctx context.Context, path string) (net.Conn, error) {
	var network net.Dialer
	dial := func(ctx context.Context) (net.Conn, error) {
		return network.DialContext(ctx, "unix", path)
	}
	return dial(ctx)
}

func Helper(ctx context.Context) error {
	sock := filepath.Join(os.TempDir(), "helper.sock")
	if err := exec.CommandContext(ctx, os.Getenv("HELPER"), "--socket", sock).Start(); err != nil {
		return err
	}
	_, err := connect(ctx, sock)
	return err
}

func Probe(ctx context.Context) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", filepath.Join(os.TempDir(), "other.sock"))
	if err != nil {
		return err
	}
	return conn.Close()
}
`,
		"vws/client.go": `package vws

import (
	"cmp"
	"context"
	"net"
	"os"
	"path/filepath"
)

const RunDir = "/vws/run"

type Client struct{ run string }

func New(run string) *Client { return &Client{run: run} }

func (c *Client) adminSocket() string { return filepath.Join(c.run, "admin", "admin.sock") }

func (c *Client) Status(ctx context.Context) error {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", c.adminSocket())
	if err != nil {
		return err
	}
	return conn.Close()
}

func Default() *Client { return New(cmp.Or(os.Getenv("VWS_RUN"), RunDir)) }
`,
		"sandbox/sandbox.go": `package sandbox

import corev1 "k8s.io/api/core/v1"

const vwsRunDir = "/vws" + "/run"

func Spec(owner string) corev1.PodSpec {
	c := corev1.Container{Name: "vws", Command: []string{"/opt/lattice/bin/vwsd", "pod", "--run", vwsRunDir, "--owner", owner}}
	probe := corev1.Container{Name: "probe", Command: []string{"/opt/lattice/bin/vwsprobe", "--socket-name", "admin.sock"}}
	return corev1.PodSpec{InitContainers: []corev1.Container{c}, Containers: []corev1.Container{probe}}
}
`,
	})
	procs, sites := agentProcess(w)
	rows := agentDialRows(procs, sites, w)
	var got []string
	for _, r := range rows {
		to := fmt.Sprint(r.To)
		if _, open := r.To.(openEnd); open {
			to = "open"
		}
		got = append(got, fmt.Sprintf("%s %s %s:%d %s %q %s %q", r.Kind, r.Via[0].Role, r.From[0].File, r.From[0].Line, to, r.Via[0].Name, r.Join.By, r.Via[0].Store))
	}
	sort.Strings(got)
	want := []string{
		`stream call codex/server.go:36 open "" start "socket of the program the start at codex/server.go:43 runs"`,
		`stream call codex/server.go:36 {outside|codex} "codex" start "socket of codex"`,
		`stream call vws/client.go:21 {outside|vwsd} "vwsd" start "socket of vwsd"`,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("dials:\n got %q\nwant %q\n%s", got, want, dump(rows))
	}
}

// Two rows that are equal but for what crosses or how it was read stay two rows, in one order
// whatever order they come in: compared equal, the unstable sort and the compaction kept one of
// them chosen by where the rows sat, so a row added anywhere changed other rows.
func TestRowsThatDifferInTheirViaStayTwoRowsInOneOrder(t *testing.T) {
	at := end{File: "a.go", Line: 1, Col: 1, Symbol: "a.F", Expr: "exec.Command()"}
	make := func(how string, waits bool) row {
		return row{Kind: kindProcess, Name: "gh", From: []end{at}, To: agentOutsideEnd{Thing: "outside|gh"}, Join: join{"name", "argument 1 of exec.Command"},
			Via: []via{{Medium: "process", Store: agentChildProcess, Name: "gh", Role: "start", Waits: waits, How: how}}}
	}
	rows := []row{make("the words gh api start gh", true), make("the words gh start gh", true), make("the words gh start gh", false), make("the words gh start gh", true)}
	var orders []string
	for _, order := range [][]int{{0, 1, 2, 3}, {3, 2, 1, 0}, {1, 3, 0, 2}} {
		var in []row
		for _, i := range order {
			in = append(in, rows[i])
		}
		slices.SortFunc(in, compareRows)
		in = slices.CompactFunc(in, func(a, b row) bool { return compareRows(a, b) == 0 })
		var got []string
		for _, r := range in {
			got = append(got, fmt.Sprintf("%s waits=%t", r.Via[0].How, r.Via[0].Waits))
		}
		orders = append(orders, strings.Join(got, " | "))
	}
	want := "the words gh start gh waits=false | the words gh api start gh waits=true | the words gh start gh waits=true"
	for _, got := range orders {
		if got != want {
			t.Errorf("sorted and compacted rows:\n got %s\nwant %s", got, want)
		}
	}
}

// A key-value via names its bucket's opener through a pointer (via.Opened). Two rows equal in
// every value are one row, and rows whose openers differ come in the openers' order: compared as
// Go values (%#v), the pointer was its address, so equal rows stayed two and the order of rows
// followed memory.
func TestRowsEqualButForWhereTheirOpenerSitsInMemoryAreOneRow(t *testing.T) {
	kv := func(line int) row {
		return row{Kind: "nats", Name: "KeyValue.Get", From: []end{{File: "bus/kv.go", Line: 9, Col: 2, Symbol: "bus.Get"}}, To: openEnd{Reason: "a read"},
			Via: []via{{Medium: "nats-kv", Store: "issues", Name: "*", Role: "read", How: "the bucket", Opened: &natsOpener{File: "a/open.go", Line: line, Col: 3, Symbol: "a.Open"}}}}
	}
	if got := sortRows([]row{kv(7), kv(7)}); len(got) != 1 {
		t.Errorf("two rows with equal openers: %d rows, want 1", len(got))
	}
	for _, rows := range [][]row{{kv(8), kv(7)}, {kv(7), kv(8)}} {
		got := sortRows(rows)
		if len(got) != 2 || got[0].Via[0].Opened.Line != 7 || got[1].Via[0].Opened.Line != 8 {
			t.Errorf("rows with openers at lines 7 and 8: %s", dump(got))
		}
	}
}

// The generator command in an output names each local path by its base name: the folders above
// it say where one machine keeps the files, and the facts' export bans them.
func TestGeneratorCommandNamesNoLocalPath(t *testing.T) {
	got := commandWords([]string{"go", "run", "./cmd/arch-connect"}, []string{"--repo", "/srv/x/checkout", "--out=/srv/x/data/go.generated.json",
		"--revision", "9cacb143182b", "--placement", "join/placement.json"})
	want := []string{"go", "run", "./cmd/arch-connect", "--repo", "checkout", "--out=go.generated.json", "--revision", "9cacb143182b", "--placement", "join/placement.json"}
	if !slices.Equal(got, want) {
		t.Errorf("command %q, want %q", got, want)
	}
}

// Two readings of one start that find the same program by different paths are one row, whose how
// gives each reading in one order; rows that differ in anything but the how stay apart.
func TestReadingsOfOneCrossingAreOneRow(t *testing.T) {
	at := end{File: "a.go", Line: 1, Col: 1, Symbol: "a.F", Expr: "exec.Command()"}
	make := func(how, store string) row {
		return row{Kind: kindProcess, Name: "gh", From: []end{at}, To: agentOutsideEnd{Thing: "outside|gh"}, Join: join{"name", "argument 1 of exec.Command"},
			Via: []via{{Medium: "process", Store: store, Name: "gh", Role: "start", How: how}}}
	}
	rows := agentMergeReadings([]row{make("the words gh start gh", agentChildProcess), make("the words gh api start gh", agentChildProcess),
		make("the words gh start gh", agentChildProcess), make("the words gh start gh", "tmux pane")})
	var got []string
	for _, r := range rows {
		got = append(got, r.Via[0].Store+": "+r.Via[0].How)
	}
	want := []string{
		"child process: the words gh api start gh; another reading: the words gh start gh",
		"tmux pane: the words gh start gh",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("merged rows:\n got %q\nwant %q", got, want)
	}
}

// A relay passes on the frame types whose path from its decode reaches a write of the same line:
// the worker shim takes frames from the daemon and writes the lines it does not handle itself to
// the child's standard input, and writes the child's lines to the daemon, but not the ones it keeps.
// Each frame type passed on is a receive on the connection it came from, which the senders join, and
// a send on the connection it goes to, which joins the takers there. A frame type that a case of
// the relay's switch returns on, or a line that does not decode, is not passed on.
func TestStreamRelayPassesOnTheFramesItWritesUnchanged(t *testing.T) {
	const worker, stdio = "shimwire connection opened by hello2", "shimwire over a child process's stdin and stdout"
	files := agentStreamFiles()
	files["shim/shim.go"] = agentRelayShim
	files["child/child.go"] = `package child

import (
	"os"

	"example.org/fixture/shimwire"
)

func Run() error { return shimwire.NewWriter(os.Stdout).WriteFrame(shimwire.StopResult{ID: "done"}) }
`
	w := agentFixture(t, "", files)
	rows := streamRows(w)
	var got []string
	for _, r := range rows {
		if !strings.Contains(r.Via[0].How, "passes the same line on") {
			continue
		}
		to := "open"
		if ends, ok := r.To.([]end); ok {
			to = ""
			for _, e := range ends {
				to += fmt.Sprintf(" %s:%d", e.File, e.Line)
			}
		}
		got = append(got, fmt.Sprintf("%s %s :%d %s ->%s", r.Via[0].Role, r.Name, r.From[0].Line, r.Via[0].Store, to))
	}
	sort.Strings(got)
	want := []string{
		"receive prompt :58 " + worker + " -> shim/shim.go:57",
		"receive response :89 " + stdio + " -> shim/shim.go:88",
		"send prompt :71 " + stdio + " -> bridge/bridge.go:39",
		"send response :108 " + worker + " -> stream/conn.go:35",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("relay rows:\n got %q\nwant %q\n%s", got, want, dump(rows))
	}
	for _, r := range rows {
		if r.Via[0].Role == "send" && r.Name == "prompt" && r.From[0].File == "stream/conn.go" && !strings.Contains(fmt.Sprint(r.To), "shim/shim.go") {
			t.Errorf("the daemon's prompt does not join the relay's receive: %v", r.To)
		}
		if ends, ok := r.To.([]end); ok && r.Via[0].Role == "send" {
			for _, e := range ends {
				if filepath.Dir(e.File) == filepath.Dir(r.From[0].File) {
					t.Errorf("a %s send at %s:%d joins a receive in its own package at %s:%d", r.Name, r.From[0].File, r.From[0].Line, e.File, e.Line)
				}
			}
		}
	}
}

// The world's calls, and the call graph built with them, come in one order on every run: a walk
// that stops at a limit then stops at the same place, and two runs make the same rows.
func TestWorldCallsComeInOneOrder(t *testing.T) {
	w := agentFixture(t, "", agentStreamFiles())
	var prog *ssa.Program
	for _, fn := range w.functions {
		prog = fn.Prog
		break
	}
	rank := map[*ssa.Function]int{}
	for i, fn := range natsSortedFunctions(prog) {
		rank[fn] = i
	}
	if len(w.calls) < 20 {
		t.Fatalf("the fixture has only %d calls; the order test needs many", len(w.calls))
	}
	for i := 1; i < len(w.calls); i++ {
		if a, b := w.calls[i-1].Parent(), w.calls[i].Parent(); rank[a] > rank[b] {
			t.Fatalf("call %d is in %s and call %d in %s, out of order", i-1, a, i, b)
		}
	}
}

// A frame decoded from a line read with bufio's ReadBytes or ReadSlice comes over the stream the
// bufio reader wraps: claudebridge trims each line of its standard input and hands it through a
// callback and an event field to its decoder; a reader over a string in memory is no stream.
func TestStreamFramesReadWithBufioTakeTheirStream(t *testing.T) {
	const stdio = "shimwire over a child process's stdin and stdout"
	files := agentStreamFiles()
	files["lines/lines.go"] = `package lines

import (
	"bufio"
	"bytes"
	"io"
	"os"

	"example.org/fixture/shimwire"
)

type Config struct{ Stdin io.Reader }

type event struct{ daemon []byte }

func Main() {
	var cfg Config
	cfg.Stdin = os.Stdin
	Run(cfg)
}

func Run(cfg Config) {
	events := make(chan event)
	go readLines(cfg.Stdin, func(line []byte) bool {
		events <- event{daemon: line}
		return true
	})
	for ev := range events {
		fromDaemon(ev.daemon)
	}
}

func readLines(r io.Reader, line func([]byte) bool) {
	reader := bufio.NewReaderSize(r, 64<<10)
	for {
		raw, err := reader.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !line(trimmed) {
			return
		}
		if err != nil {
			return
		}
	}
}

func fromDaemon(line []byte) {
	frame, err := shimwire.Decode(line)
	if err != nil {
		return
	}
	switch frame.(type) {
	case shimwire.Prompt:
	}
}
`
	files["slice/slice.go"] = `package slice

import (
	"bufio"
	"os"
	"strings"

	"example.org/fixture/shimwire"
)

func first(src *bufio.Reader) {
	line, err := src.ReadSlice('\n')
	if err != nil {
		return
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return
	}
	switch frame.(type) {
	case shimwire.Stop:
	}
}

func memory(src *bufio.Reader) {
	line, err := src.ReadSlice('\n')
	if err != nil {
		return
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return
	}
	switch frame.(type) {
	case shimwire.StopResult:
	}
}

func Run() {
	first(bufio.NewReader(os.Stdin))
	memory(bufio.NewReader(strings.NewReader("{}\n")))
}
`
	w := agentFixture(t, "", files)
	rows := streamRows(w)
	stores := map[string]string{}
	for _, r := range rows {
		if r.Kind == kindStream && r.Via[0].Role == "receive" {
			pkg, _, _ := strings.Cut(r.From[0].File, "/")
			stores[pkg+" "+r.Via[0].Name] = r.Via[0].Store
		}
	}
	for k, want := range map[string]bool{"lines prompt": true, "slice stop": true, "slice stop_result": false} {
		if got, ok := stores[k]; !ok || (got == stdio) != want {
			t.Errorf("receive %s: row %v, store %q; on standard input: want %v", k, ok, got, want)
		}
	}
	if t.Failed() {
		t.Log(dump(rows))
	}
}

// A concatenation whose left side already has the most alternatives the reader keeps must still
// keep every alternative of a short right side: the program word of a pane command comes after a
// prefix with many forms.
func TestProductKeepsTheRightOperandsAlternatives(t *testing.T) {
	r := &reader{}
	var left []phrase
	for i := range alternativeLimit {
		left = append(left, phrase{{text: fmt.Sprintf("prefix%d ", i)}})
	}
	right := []phrase{{{text: ""}}, {{text: "/bin/legion"}}}
	got := r.product(left, right)
	if len(got) > alternativeLimit {
		t.Fatalf("product kept %d alternatives, over the limit %d", len(got), alternativeLimit)
	}
	for _, want := range []string{"", "/bin/legion"} {
		found := false
		for _, p := range got {
			if strings.HasSuffix(p.key(), " "+want) {
				found = true
			}
		}
		if !found {
			t.Errorf("product lost the right alternative %q", want)
		}
	}
}

// A long concatenation keeps the forms of its early operands: the program word of a pane command
// comes before paths that each have many forms.
func TestProductKeepsTheLeftOperandsForms(t *testing.T) {
	r := &reader{}
	many := func(name string, n int) []phrase {
		var out []phrase
		for i := range n {
			out = append(out, phrase{{text: fmt.Sprintf(" %s%d", name, i)}})
		}
		return out
	}
	got := []phrase{{{text: "exec ''"}}, {{text: "exec /bin/legion"}}}
	for _, operand := range [][]phrase{many("dir", 16), many("connect", 16), many("token", 200)} {
		got = r.product(got, operand)
	}
	for _, want := range []string{"exec ''", "exec /bin/legion"} {
		found := false
		for _, p := range got {
			if strings.HasPrefix(p.key(), want+" ") {
				found = true
			}
		}
		if !found {
			t.Errorf("product lost the left form %q", want)
		}
	}
}

// Forms that alternate in a fixed period through the left list all survive a product over the
// limit: an even stride would keep every second entry and drop half of them.
func TestProductKeepsFormsThatAlternateWithAPeriod(t *testing.T) {
	r := &reader{}
	words := []string{"''", "'x'", "", "/bin/legion"}
	var left []phrase
	for i := range alternativeLimit {
		left = append(left, phrase{{text: fmt.Sprintf("prefix%d exec %s", i/4, words[i%4])}})
	}
	got := r.product(left, []phrase{{{text: ""}}, {{text: " --path /p"}}})
	for _, want := range words {
		found := false
		for _, p := range got {
			k := strings.TrimSuffix(p.key(), " --path /p")
			if strings.HasSuffix(k, "exec "+want) {
				found = true
			}
		}
		if !found {
			t.Errorf("product lost the form %q", want)
		}
	}
}

// A command whose run closure uses the command itself lives in a heap cell: its run function is
// stored through the cell, and the command still receives its starts.
func TestProcessReceiveAtACommandItsRunClosureCaptures(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": `package main

import (
	"os"

	"github.com/spf13/cobra"
)

func newShim() *cobra.Command {
	cmd := &cobra.Command{Use: "worker-shim"}
	dir := cmd.Flags().String("dir", "", "")
	cmd.RunE = func(c *cobra.Command, args []string) error { return runShim(cmd, *dir) }
	return cmd
}

func runShim(*cobra.Command, string) error { return nil }

func main() {
	root := &cobra.Command{Use: "legion"}
	root.AddCommand(newShim())
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}
`,
	})
	rows := processRows(w)
	receive, _, ok := rowWith(rows, kindProcess, "receive", "legion worker-shim")
	if !ok || len(toEnds(receive)) != 1 || !strings.Contains(toEnds(receive)[0].Symbol, "newShim$1") {
		t.Fatalf("no receiving row at the worker-shim command:\n%s", dump(rows))
	}
}

// Past the limit, a union of word lists keeps a whole form for each front of the longest length
// that stays under the limit, not only the front all lists share: the program and subcommand
// survive tails with many forms, and so do the tails' words (a command line after "--").
func TestUnionWordsKeepsTheFrontsOfManyLists(t *testing.T) {
	r := &reader{}
	var in []words
	for i := range alternativeLimit + 50 {
		program := "/opt/legion/bin/legion"
		if i%2 == 1 {
			program = "legion"
		}
		in = append(in, words{{word: textPhrase(program)}, {word: textPhrase("worker-shim")}, {word: textPhrase(fmt.Sprintf("--flag%d", i))},
			{word: textPhrase("--")}, {word: textPhrase("/opt/omp/bin/omp")}})
	}
	got := r.unionWords(in)
	if len(got) != alternativeLimit {
		t.Fatalf("union kept %d lists, not the limit %d", len(got), alternativeLimit)
	}
	if r.elided != len(in)-len(got) {
		t.Fatalf("union left out %d lists and counted %d", len(in)-len(got), r.elided)
	}
	for _, program := range []string{"/opt/legion/bin/legion", "legion"} {
		found := false
		for _, ws := range got {
			if len(ws) == 5 && ws[0].word.key() == program && ws[1].word.key() == "worker-shim" && ws[4].word.key() == "/opt/omp/bin/omp" {
				found = true
			}
		}
		if !found {
			t.Errorf("union lost the whole form of the front %q worker-shim:\n%v", program, got)
		}
	}
}

// A list of flags followed by a command line after "--" (the launcher's worker-shim flags, then
// the agent's command line) keeps every command line past the limit: the flag forms name nothing.
func TestConcatWordsKeepsEachCommandLineAfterDash(t *testing.T) {
	r := &reader{}
	var shim, child []words
	for i := range 64 {
		shim = append(shim, words{{word: textPhrase("/opt/legion/bin/legion")}, {word: textPhrase("worker-shim")}, {word: textPhrase(fmt.Sprintf("--flag%d", i))}})
	}
	for i := range 40 {
		child = append(child, words{{word: textPhrase("--")}, {word: textPhrase(fmt.Sprintf("/opt/agent%d", i))}, {word: textPhrase("--mode")}})
	}
	got := r.concatWords(shim, child)
	kept := map[string]bool{}
	for _, ws := range got {
		if len(ws) == 6 && ws[1].word.key() == "worker-shim" {
			kept[ws[4].word.key()] = true
		}
	}
	if len(kept) != 40 {
		t.Fatalf("the product kept %d of the 40 command lines after --", len(kept))
	}
	if r.elided != 64*40-len(got) {
		t.Fatalf("the product left out %d forms and counted %d", 64*40-len(got), r.elided)
	}
}

// A field the code fills through a pointer names what fills it: a configuration reader that pairs
// each setting's name with a pointer to its field, or a flag, whose default is the program the
// code starts unless the flag is given.
func TestProcessFieldSetThroughAPointerNamesItsSetting(t *testing.T) {
	w := agentFixture(t, "", map[string]string{
		"config/config.go": `package config

type App struct {
	ID           string
	TokenCommand string
}

func Read(fields map[string]string) App {
	var app App
	for _, f := range []struct {
		name   string
		target *string
	}{{"app_id", &app.ID}, {"token_command", &app.TokenCommand}} {
		*f.target = fields[f.name]
	}
	return app
}
`,
		"cmd/daemon/main.go": `package main

import (
	"flag"
	"os/exec"

	"example.org/fixture/config"
)

type options struct{ helper string }

type launch struct{ binary string }

func mint(app config.App) error { return exec.Command("sh", "-c", app.TokenCommand).Run() }

func help(opts *options) error { return exec.Command(opts.helper, "token").Run() }

func resolve(env map[string]string) launch {
	var l launch
	for tool, into := range map[string]*string{"claude": &l.binary} {
		*into = env[tool]
	}
	return l
}

func run(l launch) error { return exec.Command(l.binary, "-p").Run() }

func main() {
	opts := &options{}
	flag.StringVar(&opts.helper, "helper", "/usr/local/bin/agent-secrets", "the helper")
	flag.Parse()
	_ = mint(config.Read(map[string]string{}))
	_ = help(opts)
	_ = run(resolve(map[string]string{}))
}
`,
	})
	rows := processRows(w)
	setting, helper, mapped := false, false, false
	for _, r := range rows {
		if r.Kind != kindProcess || r.From[0].File != "cmd/daemon/main.go" {
			continue
		}
		if strings.Contains(r.Via[0].Open, `field launch.binary, which daemon.resolve sets through a pointer it puts in a map under the key "claude"`) {
			mapped = true
		}
		if strings.Contains(r.Via[0].Open, `field App.TokenCommand, which config.Read sets from the setting it names "token_command", through a pointer (config/config.go:13)`) {
			setting = true
		}
		if o, ok := r.To.(agentOutsideEnd); ok && o.Thing == "outside|agent-secrets" && strings.Contains(r.Via[0].How, `the flag "helper"'s value`) {
			helper = true
		}
	}
	if !setting || !helper || !mapped {
		t.Fatalf("setting %v, helper %v, map %v: a field filled through a pointer does not name what fills it:\n%s", setting, helper, mapped, dump(rows))
	}
}

// A shell string whose program word can be empty (an unset sudo before its options) starts no
// program named by an option: the reading joined forms the code never builds together.
func TestProcessNamesNoProgramAfterAnEmptyWord(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": cobraLegion,
		"cmd/daemon/main.go": `package main

import (
	"os"
	"os/exec"
)

func main() {
	sudo := ""
	if len(os.Args) > 2 {
		sudo = "/usr/bin/sudo"
	}
	_ = exec.Command("/bin/sh", "-c", "exec "+sudo+" -n -u agent -- /opt/legion/bin/legion worker-shim").Run()
}
`,
	})
	rows := processRows(w)
	if _, _, ok := rowWith(rows, kindProcess, "start", "-n"); ok {
		t.Fatalf("an option is named as a program:\n%s", dump(rows))
	}
	if _, _, ok := rowWith(rows, kindProcess, "start", "legion worker-shim"); !ok {
		t.Fatalf("no start of legion worker-shim through sudo:\n%s", dump(rows))
	}
}

// paneuser's helper: the argv is the legion binary's worker-shim host command, put after sudo
// and its options when a sudo is set. The legion path is a run-time value; the start names the
// legion command, never a word of the command as an outside program.
func TestProcessSudoHelperNamesTheLegionCommandNotItsWord(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": `package main

import (
	"os"

	"github.com/spf13/cobra"
)

func runHost(cmd *cobra.Command, args []string) error { return nil }

func main() {
	root := &cobra.Command{Use: "legion"}
	shim := &cobra.Command{Use: "worker-shim"}
	shim.AddCommand(&cobra.Command{Use: "host", RunE: runHost})
	root.AddCommand(shim)
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}
`,
		"cmd/daemon/main.go": `package main

import (
	"os"
	"os/exec"
)

type commandSwitch struct {
	sudo, legion, name string
}

func (s *commandSwitch) argv(op string) []string {
	helper := []string{s.legion, "worker-shim", "host", op}
	if s.sudo == "" {
		return helper
	}
	return append([]string{s.sudo, "-n", "-E", "-H", "-u", s.name, "--"}, helper...)
}

func (s *commandSwitch) Host(op string) error {
	argv := s.argv(op)
	cmd := exec.Command(argv[0], argv[1:]...)
	return cmd.Run()
}

func main() {
	// The legion path is empty unless the runtime is tmux, as app/start.go's paneLegion.
	legion := ""
	if os.Getenv("RUNTIME") == "tmux" {
		legion = os.Getenv("LEGION")
	}
	s := &commandSwitch{legion: legion, name: os.Getenv("USER")}
	if len(os.Args) > 2 {
		s.sudo = "/usr/bin/sudo"
	}
	_ = s.Host(os.Args[1])
}
`,
	})
	rows := processRows(w)
	for _, r := range rows {
		if r.Kind == kindProcess && r.Via[0].Role == "start" && r.Via[0].Name == "worker-shim" {
			t.Fatalf("a word of the legion command is named as a program:\n%s", dump(rows))
		}
	}
	if _, _, ok := rowWith(rows, kindProcess, "start", "legion worker-shim host"); !ok {
		t.Fatalf("no start of legion worker-shim host:\n%s", dump(rows))
	}
}

// tmux's prompt.go: the pane's shell string joins the tmux path and the legion path, each of
// which is empty in one form the reading finds (a field that holds its zero value), and an empty
// word joined into a shell string leaves no word. In that form the next words (tmux's set-option,
// legion's worker-shim) look like programs; the forms with the run-time paths show they are the
// first arguments of those paths.
func TestProcessEmptiedPathNamesNoArgumentAsAProgram(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": cobraLegion,
		"cmd/daemon/main.go": `package main

import (
	"os"
	"os/exec"
)

type paneRuntime struct{ tmux, legion, sudo, user string }

func (r *paneRuntime) command() string {
	switchUser := ""
	if r.sudo != "" {
		switchUser = r.sudo + " -n -E -H -u " + r.user + " -- "
	}
	return r.tmux + " set-option -w -t x @owner sock && exec " + switchUser + r.legion + " worker-shim --dir /w"
}

func main() {
	// Each path is empty unless the runtime is tmux, as app/start.go's paneLegion.
	tmux, legion := "", ""
	if os.Getenv("RUNTIME") == "tmux" {
		tmux, legion = os.Getenv("TMUX_PATH"), os.Getenv("LEGION")
	}
	r := &paneRuntime{tmux: tmux, legion: legion, user: os.Getenv("USER")}
	if len(os.Args) > 2 {
		r.sudo = "/usr/bin/sudo"
	}
	_ = exec.Command("tmux", "new-window", "-d", "/bin/sh", "-c", r.command()).Run()
}
`,
	})
	rows := processRows(w)
	for _, r := range rows {
		if r.Kind == kindProcess && r.Via[0].Role == "start" && (r.Via[0].Name == "set-option" || r.Via[0].Name == "worker-shim") {
			t.Fatalf("an argument after an empty path is named as a program:\n%s", dump(rows))
		}
	}
	if _, v, ok := rowWith(rows, kindProcess, "start", "legion worker-shim"); !ok || v.Store != "tmux pane" {
		t.Fatalf("no start of legion worker-shim in the pane:\n%s", dump(rows))
	}
}

// A typed client of a group the code never imports the API package of still names the group: the
// type data of a package known only through client-go can lack its GroupName constant.
func TestKubernetesTypedClientNamesTheGroupOfAPackageNotImported(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"install/install.go": `package install

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

func Ready(ctx context.Context, c kubernetes.Interface) bool {
	d, err := c.AppsV1().Deployments("agent-sandbox-system").Get(ctx, "controller", metav1.GetOptions{})
	return err == nil && d.Status.AvailableReplicas > 0
}
`,
	})
	rows := kubernetesRows(w)
	if _, v, ok := rowWith(rows, kindKubernetes, "read", "apps/v1 Deployment"); !ok || v.Store != "agent-sandbox-system" {
		t.Fatalf("no read of apps/v1 Deployment:\n%s", dump(rows))
	}
}

// A REST request whose resource is the Resource field of a GroupVersionResource package variable
// takes the variable's group and version. With no kind in the code (no TypeMeta, and no typed
// client of the build serves the resource), the thing is the resource, labelled as one.
func TestKubernetesRESTRequestNamesTheResourceOfAPackageVariable(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"marks/marks.go": `package marks

import (
	"context"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

var sandboxGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1alpha1", Resource: "sandboxes"}

func Mark(ctx context.Context, c rest.Interface, name string, body []byte) error {
	return c.Patch("application/json-patch+json").Namespace("legion").Resource(sandboxGVR.Resource).Name(name).Body(body).Do(ctx).Error()
}
`,
	})
	rows := kubernetesRows(w)
	if _, v, ok := rowWith(rows, kindKubernetes, "update", "agents.x-k8s.io/v1alpha1 resource:sandboxes"); !ok || v.Store != "legion" || !strings.Contains(v.How, "the code names only the resource") {
		t.Fatalf("no update of the sandboxes resource of agents.x-k8s.io/v1alpha1:\n%s", dump(rows))
	}
}

// A REST client made by rest.RESTClientFor takes the group/version of the rest.Config it is made
// from: the GroupVersion the code sets in that config. The how names where, and names no field
// the request's target does not come from (the config's UserAgent).
func TestKubernetesRESTClientTakesTheGroupVersionOfItsConfig(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"marks/clients.go": `package marks

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

var sandboxGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}

type clientSet struct{ marks rest.Interface }

func clients(rc *rest.Config) (clientSet, error) {
	marks, err := markClient(rc)
	if err != nil {
		return clientSet{}, err
	}
	return clientSet{marks: marks}, nil
}

func markClient(rc *rest.Config) (rest.Interface, error) {
	config := rest.CopyConfig(rc)
	config.GroupVersion = &schema.GroupVersion{Group: sandboxGVR.Group, Version: sandboxGVR.Version}
	config.APIPath = "/apis"
	if config.UserAgent == "" {
		config.UserAgent = rest.DefaultKubernetesUserAgent()
	}
	return rest.RESTClientFor(config)
}

func jobClient(rc *rest.Config) (rest.Interface, error) {
	config := rest.CopyConfig(rc)
	config.GroupVersion = &schema.GroupVersion{Group: "batch", Version: "v1"}
	return rest.RESTClientFor(config)
}
`,
		"marks/marks.go": `package marks

import (
	"context"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
)

type Options struct{ MarkClient rest.Interface }

type Runtime struct {
	marks     rest.Interface
	namespace string
}

func New(rc *rest.Config, opts Options) (*Runtime, error) {
	r := &Runtime{marks: opts.MarkClient, namespace: "legion"}
	c, err := clients(rc)
	if err != nil {
		return nil, err
	}
	if r.marks == nil {
		r.marks = c.marks
	}
	return r, nil
}

func (r *Runtime) Mark(ctx context.Context, name string, body []byte) error {
	return r.marks.Patch(types.JSONPatchType).Namespace(r.namespace).Resource(sandboxGVR.Resource).Name(name).Body(body).Do(ctx).Error()
}

func Reap(ctx context.Context, rc *rest.Config, name string) error {
	c, err := jobClient(rc)
	if err != nil {
		return err
	}
	return c.Delete().Namespace("legion").Resource("jobs").Name(name).Do(ctx).Error()
}
`,
	})
	rows := kubernetesRows(w)
	_, v, ok := rowWith(rows, kindKubernetes, "update", "agents.x-k8s.io/v1beta1 resource:sandboxes")
	if !ok {
		t.Fatalf("no update of the sandboxes resource of agents.x-k8s.io/v1beta1:\n%s", dump(rows))
	}
	want := "group/version agents.x-k8s.io/v1beta1 from the GroupVersion of the rest.Config that rest.RESTClientFor makes the client from, set at marks/clients.go:22 from the Group and Version of package variable sandboxGVR"
	if !strings.Contains(v.How, want) || strings.Contains(v.How, "UserAgent") {
		t.Fatalf("the how does not say where the REST client's group/version comes from, or names the config's UserAgent:\n%s", v.How)
	}
	_, v, ok = rowWith(rows, kindKubernetes, "delete", "batch/v1 resource:jobs")
	if !ok || !strings.Contains(v.How, "group/version batch/v1 from the GroupVersion of the rest.Config that rest.RESTClientFor makes the client from, set at marks/clients.go:32;") {
		t.Fatalf("no delete of the batch/v1 jobs resource whose how says where its constant group/version is set:\n%s", dump(rows))
	}
}

// A field of a struct whose package's code is not loaded can be set in that code too: the how
// counts only the stores this repository's code makes, and says so.
func TestKubernetesFieldOfAnOutsideStructCountsOnlyTheRepositorysStores(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"pods/pods.go": `package pods

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type Runtime struct{ namespace string }

func Place(meta *metav1.ObjectMeta) { meta.Namespace = "agents" }

func New() *Runtime { return &Runtime{namespace: "agents"} }

func Get(ctx context.Context, c kubernetes.Interface, meta *metav1.ObjectMeta) (*corev1.Pod, error) {
	return c.CoreV1().Pods(meta.Namespace).Get(ctx, meta.Name, metav1.GetOptions{})
}

func (r *Runtime) Running(ctx context.Context, c kubernetes.Interface) (*corev1.PodList, error) {
	return c.CoreV1().Pods(r.namespace).List(ctx, metav1.ListOptions{})
}
`,
	})
	rows := kubernetesRows(w)
	hows := map[string]string{}
	for _, r := range rows {
		hows[r.From[0].Symbol[strings.LastIndex(r.From[0].Symbol, ".")+1:]] = r.Via[0].How
	}
	if !strings.Contains(hows["Get"], "field ObjectMeta.Namespace of k8s.io/apimachinery/pkg/apis/meta/v1 read at the 1 stores this repository's code makes (the package's own code can also set it)") {
		t.Errorf("the outside struct's field is not counted as the repository's stores only:\n%s", hows["Get"])
	}
	if !strings.Contains(hows["Running"], "field Runtime.namespace read at its 1 stores") {
		t.Errorf("the repository's own field is not counted at its stores:\n%s", hows["Running"])
	}
}

// What the reading reads to decide a branch it cannot decide is not where a value comes from: the
// how leaves its notes out. A value read for the branch and again for the result is read again,
// and its notes stay: a string and a list alike.
func TestReadingLeavesOutTheNotesOfBranchesItCannotDecide(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"pods/pods.go": `package pods

import (
	"context"
	"errors"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type Options struct {
	Namespace string
	Parts     []string
	Verbose   string
	Mode      string
}

func Load() *Options {
	return &Options{Namespace: os.Getenv("LEGION_NAMESPACE"), Parts: []string{os.Getenv("LEGION_PART")}, Verbose: os.Getenv("LEGION_VERBOSE"), Mode: "fixed"}
}

func fixed(o *Options) (string, error) {
	if o.Mode == "fixed" {
		if o.Mode+o.Namespace == "fixedagents" {
			return "", errors.New("the agents namespace is taken")
		}
		return "agents", nil
	}
	return "", errors.New("no fixed namespace")
}

func Events(ctx context.Context, c kubernetes.Interface, o *Options) (*corev1.EventList, error) {
	ns, err := fixed(o)
	if err != nil {
		return nil, err
	}
	return c.CoreV1().Events(ns).List(ctx, metav1.ListOptions{})
}

func scope(o *Options) (string, error) {
	ns := o.Namespace
	if ns == "" {
		return "", errors.New("no namespace")
	}
	return ns, nil
}

func label(o *Options) string {
	if o.Verbose == "" {
		return "agents"
	}
	return "agents-" + "verbose"
}

func joined(o *Options) (string, error) {
	parts := o.Parts
	if strings.Join(parts, "-") == "" {
		return "", errors.New("no namespace")
	}
	return strings.Join(parts, "-"), nil
}

func Get(ctx context.Context, c kubernetes.Interface, o *Options) (*corev1.Pod, error) {
	ns, err := scope(o)
	if err != nil {
		return nil, err
	}
	return c.CoreV1().Pods(ns).Get(ctx, "controller", metav1.GetOptions{})
}

func Config(ctx context.Context, c kubernetes.Interface, o *Options) (*corev1.ConfigMap, error) {
	return c.CoreV1().ConfigMaps(label(o)).Get(ctx, "settings", metav1.GetOptions{})
}

func Secret(ctx context.Context, c kubernetes.Interface, o *Options) (*corev1.Secret, error) {
	ns, err := joined(o)
	if err != nil {
		return nil, err
	}
	return c.CoreV1().Secrets(ns).Get(ctx, "boot", metav1.GetOptions{})
}
`,
	})
	rows := kubernetesRows(w)
	hows := map[string]string{}
	for _, r := range rows {
		hows[r.From[0].Symbol[strings.LastIndex(r.From[0].Symbol, ".")+1:]] = r.Via[0].How
	}
	if strings.Contains(hows["Config"], "Options.Verbose") {
		t.Errorf("the ConfigMap read's how names the field only a branch read:\n%s", hows["Config"])
	}
	if !strings.Contains(hows["Get"], "field Options.Namespace read at its 1 stores") {
		t.Errorf("the Pod read's how lacks the field its namespace comes from:\n%s", hows["Get"])
	}
	if !strings.Contains(hows["Secret"], "field Options.Parts read at its 1 stores") {
		t.Errorf("the Secret read's how lacks the field its namespace comes from:\n%s", hows["Secret"])
	}
	if !strings.Contains(hows["Events"], "field Options.Mode read at its 1 stores") {
		t.Errorf("the Event list's how lacks the field that decides its namespace:\n%s", hows["Events"])
	}
}

// A resource takes the kind that a typed client of the build serves it as (apps/v1 deployments
// is a Deployment); a resource that no typed client, registered type or TypeMeta of the build
// gives a kind for is named as the resource it is.
func TestKubernetesResourceNamesTheKindItsTypedClientServes(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"install/install.go": `package install

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

var deploymentGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}

func Check(ctx context.Context, d dynamic.Interface, _ kubernetes.Interface) error {
	if _, err := d.Resource(crdGVR).Get(ctx, "sandboxes.agents.x-k8s.io", metav1.GetOptions{}); err != nil {
		return err
	}
	_, err := d.Resource(deploymentGVR).Namespace("agent-sandbox-system").Get(ctx, "controller", metav1.GetOptions{})
	return err
}
`,
	})
	rows := kubernetesRows(w)
	if _, v, ok := rowWith(rows, kindKubernetes, "read", "apps/v1 Deployment"); !ok || !strings.Contains(v.How, "from the typed client that serves apps/v1 deployments (k8s.io/client-go/kubernetes/typed/apps/v1/") {
		t.Fatalf("the deployments resource is not the Deployment kind its typed client serves:\n%s", dump(rows))
	}
	if _, v, ok := rowWith(rows, kindKubernetes, "read", "apiextensions.k8s.io/v1 resource:customresourcedefinitions"); !ok || !strings.Contains(v.How, "the code names only the resource") {
		t.Fatalf("the customresourcedefinitions resource is not named as a resource:\n%s", dump(rows))
	}
}

// A request waits for the API server's answer, and so does the setup of a log stream or a Watch:
// the call returns once the server answers (the events a Watch delivers later are not part of that
// wait). A subresource is a thing of its own: a typed client's GetLogs builds a request for pods/log that
// its Stream sends, UpdateStatus sends to pods/status, and a dynamic call's subresources argument
// names one.
func TestKubernetesSubresourcesAndWaits(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"pods/pods.go": `package pods

import (
	"context"
	"io"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

var sandboxGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1alpha1", Resource: "sandboxes"}

func Logs(ctx context.Context, c kubernetes.Interface, name string) ([]byte, error) {
	s, err := c.CoreV1().Pods("agents").GetLogs(name, &corev1.PodLogOptions{}).Stream(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return io.ReadAll(s)
}

func Get(ctx context.Context, c kubernetes.Interface, name string) (*corev1.Pod, error) {
	return c.CoreV1().Pods("agents").Get(ctx, name, metav1.GetOptions{})
}

func Watch(ctx context.Context, c kubernetes.Interface) error {
	w, err := c.CoreV1().Pods("agents").Watch(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	w.Stop()
	return nil
}

func MarkReady(ctx context.Context, c kubernetes.Interface, pod *corev1.Pod) error {
	_, err := c.CoreV1().Pods("agents").UpdateStatus(ctx, pod, metav1.UpdateOptions{})
	return err
}

func Mark(ctx context.Context, d dynamic.Interface, name string, body []byte) (*unstructured.Unstructured, error) {
	return d.Resource(sandboxGVR).Namespace("legion").Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{}, "status")
}
`,
	})
	rows := kubernetesRows(w)
	want := map[string]string{
		"Logs":      "read v1 subresource:pods/log waits",
		"Get":       "read v1 Pod waits",
		"Watch":     "watch v1 Pod waits",
		"MarkReady": "update v1 subresource:pods/status waits",
		"Mark":      "update agents.x-k8s.io/v1alpha1 subresource:sandboxes/status waits",
	}
	got := map[string][]string{}
	for _, r := range rows {
		if r.Kind != kindKubernetes {
			continue
		}
		fn := r.From[0].Symbol[strings.LastIndex(r.From[0].Symbol, ".")+1:]
		for _, v := range r.Via {
			s := v.Role + " " + v.Name
			if v.Waits {
				s += " waits"
			}
			got[fn] = append(got[fn], s)
		}
	}
	for fn, s := range want {
		if len(got[fn]) != 1 || got[fn][0] != s {
			t.Errorf("%s: got %q, want [%q]", fn, got[fn], s)
		}
	}
	if t.Failed() {
		t.Logf("%s", dump(rows))
	}
}

// An exec is a call to the pods/exec subresource, sent where the executor opens its stream, not
// where the request's URL is built; it waits for the stream.
func TestKubernetesExecIsACallToThePodsExecSubresource(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"execs/execs.go": `package execs

import (
	"context"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	kubev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
)

func Exec(ctx context.Context, config *rest.Config, pod string, argv []string, streams remotecommand.StreamOptions) error {
	client, err := kubev1.NewForConfig(config)
	if err != nil {
		return err
	}
	request := client.RESTClient().Post().Namespace("agents").Resource("pods").Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Command: argv}, scheme.ParameterCodec)
	endpoint := request.URL()
	websocket, err := remotecommand.NewWebSocketExecutor(config, http.MethodGet, endpoint.String())
	if err != nil {
		return err
	}
	transport, upgrader, err := spdy.RoundTripperFor(config)
	if err != nil {
		return err
	}
	fallback, err := remotecommand.NewSPDYExecutorRejectRedirects(transport, upgrader, http.MethodPost, endpoint)
	if err != nil {
		return err
	}
	executor, err := remotecommand.NewFallbackExecutor(websocket, fallback, func(error) bool { return true })
	if err != nil {
		return err
	}
	return executor.StreamWithContext(ctx, streams)
}
`,
	})
	rows := kubernetesRows(w)
	var kube []row
	for _, r := range rows {
		if r.Kind == kindKubernetes {
			kube = append(kube, r)
		}
	}
	if len(kube) != 1 || len(kube[0].Via) != 1 {
		t.Fatalf("not one row with one via for the exec:\n%s", dump(rows))
	}
	r, v := kube[0], kube[0].Via[0]
	if !strings.HasPrefix(r.From[0].Expr, "executor.StreamWithContext(") || v.Name != "v1 subresource:pods/exec" || v.Role != "call" || !v.Waits || v.Store != "agents" {
		t.Fatalf("the exec is not a call that waits on v1 pods/exec at the executor's stream:\n%s", dump(rows))
	}
	for _, part := range []string{
		"built with the REST client's Post(), whose method the executor does not send",
		"the first connection is a WebSocket GET to that URL, which remotecommand.NewWebSocketExecutor (execs/execs.go:23) makes; the fallback is an SPDY POST to that URL, which remotecommand.NewSPDYExecutorRejectRedirects (execs/execs.go:31) makes",
	} {
		if !strings.Contains(v.How, part) {
			t.Errorf("the exec's how lacks %q:\n%s", part, v.How)
		}
	}
	if strings.Contains(v.How, "started by the REST client's Post()") {
		t.Errorf("the exec's how says the request's Post() starts it:\n%s", v.How)
	}
}

// A request whose options set DryRun is a dry run, which changes nothing: the how says where the
// options set it and when, following the condition's value back to where the code sets it (an
// environment variable a parameter's function reads).
func TestKubernetesDryRunOptionsSayWhenTheRequestChangesNothing(t *testing.T) {
	w := agentFixture(t, k8sDeps, map[string]string{
		"retire/retire.go": `package retire

import (
	"context"
	"os"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

var sandboxGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}

type Options struct{ Apply, Strict bool }

type Runtime struct {
	d       dynamic.Interface
	apply   bool
	preview bool
	strict  bool
	never   bool
}

func strictOptions(lookup func(string) (string, bool), opts *Options) {
	value, _ := lookup("LEGION_STRICT")
	opts.Strict, _ = strconv.ParseBool(value)
}

func fixedLookup(string) (string, bool) { return "true", true }

func Strict(d dynamic.Interface) *Runtime {
	var fixed, opts Options
	strictOptions(fixedLookup, &fixed)
	strictOptions(os.LookupEnv, &opts)
	return &Runtime{d: d, strict: opts.Strict}
}

func options(lookup func(string) (string, bool)) (Options, error) {
	var opts Options
	if value, ok := lookup("LEGION_RETIRE_PROJECT_RULES_APPLY"); ok {
		var err error
		if opts.Apply, err = strconv.ParseBool(value); err != nil {
			return Options{}, err
		}
	}
	return opts, nil
}

func configure(d dynamic.Interface, opts Options) *Runtime {
	return &Runtime{d: d, apply: opts.Apply, preview: len(os.Args) > 2}
}

func New(d dynamic.Interface) (*Runtime, error) {
	opts, err := options(os.LookupEnv)
	if err != nil {
		return nil, err
	}
	return configure(d, opts), nil
}

func Quiet(d dynamic.Interface) *Runtime { return &Runtime{d: d, apply: false} }

func (r *Runtime) Retire(ctx context.Context, name string, body []byte) error {
	options := metav1.PatchOptions{}
	options.FieldManager = "legion"
	if !r.apply {
		options.DryRun = []string{metav1.DryRunAll}
	}
	_, err := r.d.Resource(sandboxGVR).Namespace("legion").Patch(ctx, name, types.JSONPatchType, body, options)
	return err
}

func (r *Runtime) Preview(ctx context.Context, name string) error {
	options := metav1.DeleteOptions{}
	if r.preview {
		options.DryRun = []string{metav1.DryRunAll}
	}
	return r.d.Resource(sandboxGVR).Namespace("legion").Delete(ctx, name, options)
}

func (r *Runtime) Check(ctx context.Context, name string) error {
	options := metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}}
	return r.d.Resource(sandboxGVR).Namespace("legion").Delete(ctx, name, options)
}

func (r *Runtime) Prune(ctx context.Context, name string) error {
	options := metav1.DeleteOptions{}
	if r.strict {
		options.DryRun = []string{metav1.DryRunAll}
	}
	return r.d.Resource(sandboxGVR).Namespace("legion").Delete(ctx, name, options)
}

func (r *Runtime) Drain(ctx context.Context, name string) error {
	options := metav1.DeleteOptions{}
	if r.never {
		options.DryRun = []string{metav1.DryRunAll}
	}
	return r.d.Resource(sandboxGVR).Namespace("legion").Delete(ctx, name, options)
}

func (r *Runtime) Remove(ctx context.Context, name string) error {
	return r.d.Resource(sandboxGVR).Namespace("legion").Delete(ctx, name, metav1.DeleteOptions{})
}
`,
	})
	rows := kubernetesRows(w)
	hows := map[string]string{}
	for _, r := range rows {
		hows[r.From[0].Symbol[strings.LastIndex(r.From[0].Symbol, ".")+1:]] = r.Via[0].How
	}
	want := map[string]string{
		"Retire":  "the request is a dry run, which changes nothing, unless field Runtime.apply (set at retire/retire.go:63 to false; set at retire/retire.go:52 to field Options.Apply (set at retire/retire.go:44 to strconv.ParseBool of {environment variable LEGION_RETIRE_PROJECT_RULES_APPLY}, and false where no store runs), and false where no store runs) is true: the options set DryRun at retire/retire.go:69 when it is false",
		"Preview": "the request is a dry run, which changes nothing, when field Runtime.preview (set at retire/retire.go:52 to a run-time value, and false where no store runs) is true: the options set DryRun at retire/retire.go:78",
		"Check":   "the request is a dry run, which changes nothing: the options set DryRun at retire/retire.go:84",
		"Prune":   "when field Runtime.strict (set at retire/retire.go:37 to field Options.Strict (set at retire/retire.go:28 to strconv.ParseBool of true, and false where no store runs), and false where no store runs) is true: the options set DryRun at retire/retire.go:91",
		"Drain":   "when field Runtime.never is true: the options set DryRun at retire/retire.go:99",
	}
	for fn, part := range want {
		if !strings.Contains(hows[fn], part) {
			t.Errorf("%s: the how lacks %q:\n%s", fn, part, hows[fn])
		}
	}
	if n := strings.Count(hows["Retire"], "dry run"); n != 1 {
		t.Errorf("Retire: %d dry runs in the how:\n%s", n, hows["Retire"])
	}
	if strings.Contains(hows["Remove"], "dry run") {
		t.Errorf("a request whose options set no DryRun is called a dry run:\n%s", hows["Remove"])
	}
}

// A program read from configuration, with no fixed value, names no program: the via is open and
// no pattern a joiner could match against a binary's name, even with a binary of one word loaded.
// A fixed program name followed by words joins a binary without cobra commands only when nothing
// follows: the words are commands the generator cannot see that binary take.
func TestProcessRunTimeProgramStaysOpenAndMatchesNoMainByName(t *testing.T) {
	w := agentFixture(t, "", map[string]string{
		"cmd/dispatch/main.go": `package main

import "os"

func main() { _ = os.Args }
`,
		"cmd/shim/main.go": `package main

import (
	"os"
	"os/exec"
)

type config struct{ argv []string }

func main() {
	cfg := config{argv: os.Args[2:]}
	_ = exec.Command(cfg.argv[0], cfg.argv[1:]...).Run()
	_ = exec.Command("dispatch", "api", "--path", "/api/v1/issues").Run()
}
`,
	})
	rows := processRows(w)
	for _, r := range rows {
		for _, v := range r.Via {
			if v.Role == "start" && v.Pattern && len(toEnds(r)) == 0 {
				t.Fatalf("an open start is a pattern a joiner can match:\n%s", dump(rows))
			}
			if v.Role == "start" && (v.Name == "*" || strings.HasPrefix(v.Name, "* ")) && v.Open != "" {
				t.Fatalf("an open start names a run-time program as a pattern word:\n%s", dump(rows))
			}
		}
		if r.From[0].File == "cmd/shim/main.go" && r.Via[0].Role == "start" && len(toEnds(r)) > 0 {
			t.Fatalf("a start joins the dispatch main by its name alone:\n%s", dump(rows))
		}
	}
	if _, v, ok := rowWith(rows, kindProcess, "start", "dispatch api"); !ok || v.Open == "" {
		t.Fatalf("no open start of dispatch api:\n%s", dump(rows))
	}
}

// A run-time program joins a command by its constant words only when they name a command of one
// binary: "version" names a command of several, so a tool's version check joins none of them.
func TestProcessRunTimeProgramJoinsNoCommandSeveralBinariesHave(t *testing.T) {
	version := func(binary string) string {
		return `package main

import (
	"os"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{Use: "` + binary + `"}
	root.AddCommand(&cobra.Command{Use: "version", RunE: printVersion})
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}

func printVersion(*cobra.Command, []string) error { return nil }
`
	}
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go":  version("legion"),
		"cmd/legiond/main.go": version("legiond"),
		"cmd/probe/main.go": `package main

import (
	"os"
	"os/exec"
)

func main() { _ = exec.Command(os.Getenv("TOOL"), "version").Run() }
`,
	})
	rows := processRows(w)
	for _, r := range rows {
		if r.From[0].File == "cmd/probe/main.go" && r.Via[0].Role == "start" && len(toEnds(r)) > 0 {
			t.Fatalf("a run-time program joins a version command:\n%s", dump(rows))
		}
	}
}

const agentPodLegion = `package main

import (
	"os"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{Use: "legion"}
	init := &cobra.Command{Use: "workspace-init"}
	init.AddCommand(&cobra.Command{Use: "provision", RunE: runProvision})
	root.AddCommand(init, &cobra.Command{Use: "launcher", RunE: runLauncher})
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}

func runProvision(*cobra.Command, []string) error { return nil }
func runLauncher(*cobra.Command, []string) error  { return nil }
`

// A container's program runs where its pod spec puts it: the store names the container and
// whether it is an init container, with the name a pod kind's method gives at each caller. The
// row stays at the container literal, and each container is a separate program from the others.
func TestProcessContainerStoreNamesThePodSlotAndContainer(t *testing.T) {
	w := agentFixture(t, k8sDeps+"require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": agentPodLegion,
		"sandbox/sandbox.go": `package sandbox

import corev1 "k8s.io/api/core/v1"

const initContainer = "workspace-init"

type podKind interface {
	container() string
	launcherContainer(r *Runtime) corev1.Container
	initContainers(r *Runtime) []corev1.Container
}

type issuePod struct{}

func (issuePod) container() string { return "roles" }

func (k issuePod) launcherContainer(r *Runtime) corev1.Container { return r.rolesDirLauncher(k) }

func (issuePod) initContainers(r *Runtime) []corev1.Container {
	c := corev1.Container{Name: initContainer, Command: []string{r.legion, "workspace-init", "provision"}}
	return append([]corev1.Container(nil), c)
}

type controllerPod struct{}

func (controllerPod) container() string { return "controller" }

func (k controllerPod) launcherContainer(r *Runtime) corev1.Container { return r.rolesDirLauncher(k) }

func (controllerPod) initContainers(*Runtime) []corev1.Container { return nil }

type Runtime struct{ legion string }

func (r *Runtime) rolesDirLauncher(k podKind) corev1.Container {
	return corev1.Container{Name: k.container(), Command: []string{r.legion, "launcher", "--roles-dir", "/roles"}}
}

func (r *Runtime) Spec(issue bool) corev1.PodSpec {
	var kind podKind = controllerPod{}
	if issue {
		kind = issuePod{}
	}
	return corev1.PodSpec{
		InitContainers: kind.initContainers(r),
		Containers:     []corev1.Container{kind.launcherContainer(r)},
	}
}

func New() *Runtime { return &Runtime{legion: "/opt/legion/bin/legion"} }
`,
	})
	rows := processRows(w)
	stores := map[string]bool{}
	for _, r := range rows {
		for _, v := range r.Via {
			if v.Role != "start" {
				continue
			}
			stores[v.Name+" @ "+v.Store] = true
			if v.Name == "legion launcher" && (r.From[0].File != "sandbox/sandbox.go" || !strings.Contains(r.From[0].Expr, "corev1.Container{") || v.Waits) {
				t.Fatalf("the launcher's start is not at its container literal, or waits:\n%s", dump(rows))
			}
		}
	}
	for _, want := range []string{
		"legion launcher @ Kubernetes container roles",
		"legion launcher @ Kubernetes container controller",
		"legion workspace-init provision @ Kubernetes init container workspace-init",
	} {
		if !stores[want] {
			t.Errorf("no start %s; starts: %v\n%s", want, stores, dump(rows))
		}
	}
}

// The code waits for a program when the command reaches Wait, also in a goroutine of a helper
// that the command is handed to; a command only started is not waited for.
func TestProcessWaitsWhenTheCommandReachesWait(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": cobraLegion,
		"cmd/daemon/main.go": `package main

import "os/exec"

const legion = "/opt/legion/bin/legion"

func watch(cmd *exec.Cmd) <-chan error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return done
}

func host() error {
	cmd := exec.Command(legion, "worker-shim", "host")
	if err := cmd.Start(); err != nil {
		return err
	}
	return <-watch(cmd)
}

func fire() { _ = exec.Command(legion, "worker-shim", "fire").Start() }

type process struct{ cmd *exec.Cmd }

func newProcess() *process { return &process{cmd: exec.Command(legion, "worker-shim", "kept")} }

func kept() error {
	p := newProcess()
	if err := p.cmd.Start(); err != nil {
		return err
	}
	return p.cmd.Wait()
}

func main() {
	_ = host()
	fire()
	_ = kept()
}
`,
	})
	rows := processRows(w)
	var waited, fired, keptWaits bool
	for _, r := range rows {
		if r.Kind != kindProcess || r.Via[0].Role != "start" || r.Via[0].Name != "legion worker-shim" {
			continue
		}
		switch {
		case strings.Contains(r.From[0].Symbol, "host"):
			waited = r.Via[0].Waits
		case strings.Contains(r.From[0].Symbol, "newProcess"):
			keptWaits = r.Via[0].Waits
		case strings.Contains(r.From[0].Symbol, "fire"):
			fired = true
			if r.Via[0].Waits {
				t.Fatalf("a command only started is waited for:\n%s", dump(rows))
			}
		}
	}
	if !waited || !fired {
		t.Fatalf("the start whose command a goroutine waits for does not wait:\n%s", dump(rows))
	}
	if !keptWaits {
		t.Fatalf("the start whose command a struct keeps and waits for does not wait:\n%s", dump(rows))
	}
}

// A program other than the legion binary is named by its main package's directory, the program
// id's words, on the start and on the receive row.
func TestProcessNamesAMainByItsDirectory(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legiond/main.go": `package main

import (
	"os"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{Use: "legiond"}
	root.AddCommand(&cobra.Command{Use: "start", RunE: start})
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}

func start(*cobra.Command, []string) error { return nil }
`,
		"cmd/legion/main.go": `package main

import "os/exec"

import "os"

func main() {
	_ = exec.Command("legiond", "start").Run()
	_ = exec.Command("legiond", os.Args[1:]...).Run()
}
`,
	})
	rows := processRows(w)
	start, v, ok := rowWith(rows, kindProcess, "start", "cmd/legiond")
	if !ok || !v.Waits || len(toEnds(start)) != 1 || !strings.Contains(toEnds(start)[0].Symbol, "start") {
		t.Fatalf("no start of the legiond program by its directory:\n%s", dump(rows))
	}
	if _, _, ok := rowWith(rows, kindProcess, "receive", "cmd/legiond"); !ok {
		t.Fatalf("no receive row of the legiond program by its directory:\n%s", dump(rows))
	}
	if _, v, ok := rowWith(rows, kindProcess, "start", "legiond"); !ok || !strings.Contains(v.Open, "no constant command words") {
		t.Fatalf("a start of the loaded legiond with run-time words does not say why it is open:\n%s", dump(rows))
	}
}

// A program read from a field of a frame is the value the sending program puts in the field
// where it builds the frame: the launcher's start joins the command the daemon names.
func TestProcessFrameFieldReadsTheSendersValue(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": cobraLegion,
		"wire/wire.go": `package wire

type Frame interface{ FrameType() string }

type Adopt struct{ InitArgv []string }

func (Adopt) FrameType() string { return "adopt" }
`,
		"launcher/launcher.go": `package launcher

import (
	"os/exec"

	"example.org/fixture/wire"
)

func Run(frames <-chan wire.Frame) error {
	f := (<-frames).(wire.Adopt)
	f.InitArgv = append(f.InitArgv, "--resumed")
	return exec.Command(f.InitArgv[0], f.InitArgv[1:]...).Start()
}
`,
		"daemon/daemon.go": `package daemon

import "example.org/fixture/wire"

func Adopt(send func(wire.Frame)) {
	adopt(send, "worker-shim")
}

func adopt(send func(wire.Frame), command string) {
	send(wire.Adopt{InitArgv: []string{"/opt/legion/bin/legion", command}})
}
`,
	})
	rows := processRows(w)
	rewritten := false
	for _, r := range rows {
		if r.Kind == kindProcess && r.From[0].File == "launcher/launcher.go" && strings.Contains(r.Via[0].Open, "run-time value: field InitArgv") {
			t.Fatalf("the launcher's rewrite of the received field is read as a program of its own:\n%s", dump(rows))
		}
		if r.Kind == kindProcess && r.From[0].File == "launcher/launcher.go" && r.Via[0].Name == "legion worker-shim" && strings.Contains(r.Via[0].How, "as it rewrites it") {
			rewritten = true
		}
	}
	if !rewritten {
		t.Fatalf("the launcher's rewrite of the received field does not take the sender's words:\n%s", dump(rows))
	}
	for _, r := range rows {
		if r.Kind != kindProcess || r.From[0].File != "launcher/launcher.go" || r.Via[0].Name != "legion worker-shim" {
			continue
		}
		if len(toEnds(r)) == 1 && strings.Contains(r.Via[0].How, "the program is word 0 of field InitArgv of the wire.Adopt frame, which the sending program builds: at daemon/daemon.go:") {
			return
		}
	}
	t.Fatalf("the launcher's start of the frame's program does not join the command the sender names:\n%s", dump(rows))
}

// "This executable" is the binary that read its own path: a tool that hands its own path to a
// launcher shared with legion starts the tool, not legion.
func TestProcessSelfIsTheBinaryThatReadItsPath(t *testing.T) {
	w := agentFixture(t, "", map[string]string{
		"launcher/launcher.go": `package launcher

import "os/exec"

type Config struct{ Argv []string }

func Run(cfg Config) error {
	return exec.Command(cfg.Argv[0], cfg.Argv[1:]...).Run()
}
`,
		"cmd/legion/main.go": `package main

import "example.org/fixture/launcher"

func main() { _ = launcher.Run(launcher.Config{Argv: []string{"/usr/bin/git", "status"}}) }
`,
		"cmd/replay/main.go": `package main

import (
	"os"

	"example.org/fixture/launcher"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "shim" {
		return
	}
	self, _ := os.Executable()
	_ = launcher.Run(launcher.Config{Argv: []string{self, "shim"}})
}
`,
	})
	rows := processRows(w)
	replay := false
	for _, r := range rows {
		if r.Kind != kindProcess || r.From[0].File == "" || r.Via[0].Role == "receive" {
			continue
		}
		if strings.HasPrefix(r.Via[0].Name, "legion") {
			t.Fatalf("the replay tool's own path is read as legion's:\n%s", dump(rows))
		}
		if strings.HasPrefix(r.Via[0].Name, "replay") && strings.Contains(r.Via[0].How, "runs in replay") {
			replay = true
		}
		if r.Via[0].Name == "replay status" {
			t.Fatalf("one sender's program is read with another sender's words:\n%s", dump(rows))
		}
	}
	if !replay {
		t.Fatalf("the replay tool's start of its own path does not name the tool:\n%s", dump(rows))
	}
}

// An interface value read from a map (tmux's r.launchers[backend]) is one of the values the code
// puts in maps of that type: its method's result is what that value's method builds.
func TestProcessInterfaceFromAMapRunsTheMethodsOfItsValues(t *testing.T) {
	w := agentFixture(t, "", map[string]string{
		"tmux/tmux.go": `package tmux

import "os/exec"

type Launcher interface{ Launch(prompt string) string }

type ompLauncher struct{ invocation string }

func NewOmp(invocation string) Launcher { return ompLauncher{invocation: invocation} }

func (l ompLauncher) Launch(prompt string) string { return l.invocation + " --prompt " + prompt }

type claudeLauncher struct{}

func NewClaude() Launcher { return claudeLauncher{} }

func (claudeLauncher) Launch(prompt string) string { return "/usr/local/bin/claude --append " + prompt }

type Runtime struct{ launchers map[string]Launcher }

func New(l map[string]Launcher) *Runtime { return &Runtime{launchers: l} }

func (r *Runtime) Spawn(backend string) error {
	launcher, ok := r.launchers[backend]
	if !ok {
		return nil
	}
	inner := launcher.Launch("/p.md")
	return exec.Command("/bin/sh", "-c", inner).Run()
}
`,
		"cmd/daemon/main.go": `package main

import (
	"os"

	"example.org/fixture/tmux"
)

type reads struct{ launcher tmux.Launcher }

func main() {
	rs := map[string]reads{}
	rs["omp"] = reads{launcher: tmux.NewOmp("/opt/omp/bin/omp")}
	rs["claude"] = reads{launcher: tmux.NewClaude()}
	ls := map[string]tmux.Launcher{}
	for k, v := range rs {
		ls[k] = v.launcher
	}
	_ = tmux.New(ls).Spawn(os.Args[1])
}
`,
	})
	rows := processRows(w)
	found := map[string]bool{}
	for _, r := range rows {
		if o, ok := r.To.(agentOutsideEnd); ok && r.From[0].File == "tmux/tmux.go" && strings.Contains(r.Via[0].How, "a value of a map[string]tmux.Launcher map, read at the 1 places") {
			found[o.Thing] = true
		}
	}
	if !found["outside|omp"] || !found["outside|claude"] {
		t.Fatalf("the launchers put in the map do not start their programs (%v):\n%s", found, dump(rows))
	}
}

// A start that gives a command the command's own arguments after "--" (it starts itself again with
// them) names no program of those arguments: the other starts of the command do.
func TestProcessCommandGivenItsOwnArgumentsNamesNoProgram(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": `package main

import (
	"os"
	"os/exec"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{Use: "legion"}
	root.AddCommand(&cobra.Command{Use: "wrap -- <argv>", RunE: func(cmd *cobra.Command, args []string) error {
		if os.Getenv("WRAPPED") == "" {
			self, _ := os.Executable()
			return exec.Command(self, append([]string{"wrap", "--"}, args...)...).Run()
		}
		return exec.Command(args[0], args[1:]...).Run()
	}})
	root.AddCommand(&cobra.Command{Use: "gc", RunE: func(cmd *cobra.Command, args []string) error {
		self, _ := os.Executable()
		return exec.Command(self, "wrap", "--", "/usr/bin/git", "gc").Run()
	}})
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}
`,
	})
	rows := processRows(w)
	git := false
	for _, r := range rows {
		if r.Kind != kindProcess || r.From[0].Line != 17 {
			continue
		}
		if strings.Contains(r.Via[0].Open, "run-time value: the arguments of the command legion wrap") {
			t.Fatalf("the start that gives wrap its own arguments is read as naming a program:\n%s", dump(rows))
		}
		if o, ok := r.To.(agentOutsideEnd); ok && o.Thing == "outside|git" {
			git = true
		}
	}
	if !git {
		t.Fatalf("wrap's start of the words gc gives it does not start git:\n%s", dump(rows))
	}
}

// A value the code tested against "" is not empty where the test said so: a relative path joined
// to a directory never names the directory alone.
func TestProcessTestedNonEmptyPathIsNotEmpty(t *testing.T) {
	w := agentFixture(t, "", map[string]string{
		"cmd/probe/main.go": `package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func value(env []string, name string) string {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, name+"="); ok {
			return v
		}
	}
	return ""
}

func browser(env []string, dir string) error {
	path := value(env, "BROWSER")
	switch {
	case path == "":
		path = "/usr/bin/chromium"
	case !filepath.IsAbs(path):
		path = filepath.Join(dir, path)
	}
	return exec.Command(path, "--version").Run()
}

func main() { _ = browser(os.Environ(), "/srv/panes") }
`,
	})
	rows := processRows(w)
	chromium := false
	for _, r := range rows {
		o, ok := r.To.(agentOutsideEnd)
		if !ok {
			continue
		}
		if o.Thing == "outside|panes" {
			t.Fatalf("the directory a tested non-empty path is joined to is read as a program:\n%s", dump(rows))
		}
		chromium = chromium || o.Thing == "outside|chromium"
	}
	if !chromium {
		t.Fatalf("the default browser is not started:\n%s", dump(rows))
	}
}

// An environment variable's values are the entries the code sets, not the text of a message that
// begins with the variable's name.
func TestProcessEnvironmentValuesAreNotFormats(t *testing.T) {
	w := agentFixture(t, "", map[string]string{
		"cmd/runner/main.go": `package main

import (
	"fmt"
	"os"
	"os/exec"
)

func main() {
	tool := os.Getenv("TOOL")
	if tool == "TOOL=bad" {
		fmt.Printf("TOOL=%s is a runfiles path\n", tool)
	}
	cmd := exec.Command(tool, "run")
	cmd.Env = append(os.Environ(), "TOOL=/opt/tool/bin/tool")
	_ = cmd.Run()
}
`,
	})
	rows := processRows(w)
	tool := false
	for _, r := range rows {
		o, ok := r.To.(agentOutsideEnd)
		if !ok {
			continue
		}
		if strings.Contains(o.Thing, "%s") || strings.Contains(o.Thing, "bad") {
			t.Fatalf("a message or a test of the variable is read as its value:\n%s", dump(rows))
		}
		tool = tool || o.Thing == "outside|tool"
	}
	if !tool {
		t.Fatalf("the value the code sets for TOOL is not started:\n%s", dump(rows))
	}
}

// A command that starts the words after its "--" (worker-shim, claude-bridge) starts the program
// that its starters name there: the daemon's default agent path, which a setting can replace, and
// through worker-shim, claude-bridge, which starts claude. The shape is legion's: cobra hands the
// run function the words after --, afterDash returns them (or nothing), and the shim reads them
// from its config.
func TestProcessCommandStartsTheWordsItsStartersGiveAfterDash(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legion/main.go": `package main

import (
	"errors"
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"example.org/fixture/shim"
)

func main() {
	root := &cobra.Command{Use: "legion"}
	root.AddCommand(&cobra.Command{Use: "worker-shim [flags] -- <argv>", RunE: func(cmd *cobra.Command, args []string) error {
		return runWorkerShim(cmd, args)
	}})
	root.AddCommand(&cobra.Command{Use: "claude-bridge -- <argv>", RunE: runClaudeBridge})
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}

func afterDash(cmd *cobra.Command, args []string) ([]string, error) {
	switch dash := cmd.ArgsLenAtDash(); {
	case dash < 0 && len(args) == 0:
		return nil, nil
	case dash != 0:
		return nil, errors.New("the command to run follows --")
	}
	return args, nil
}

func runWorkerShim(cmd *cobra.Command, args []string) error {
	argv, err := afterDash(cmd, args)
	if err != nil {
		return err
	}
	return shim.Run(config(argv))
}

func config(argv []string) shim.Config { return shim.Config{Argv: argv} }

func runClaudeBridge(cmd *cobra.Command, args []string) error {
	argv, err := afterDash(cmd, args)
	if err != nil {
		return err
	}
	return exec.Command(argv[0], argv[1:]...).Run()
}
`,
		"shim/shim.go": `package shim

import (
	"os/exec"
	"slices"
)

type Config struct{ Argv []string }

type shim struct{ cfg Config }

func Run(cfg Config) error {
	s := &shim{cfg: cfg}
	return s.spawn()
}

func (s *shim) spawn() error {
	argv := withSession(s.cfg.Argv)
	return exec.Command(argv[0], argv[1:]...).Run()
}

func withSession(argv []string) []string { return append(slices.Clip(argv), "--session-id", "x") }
`,
		"cmd/legiond/main.go": `package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
)

const (
	legion       = "/opt/legion/bin/legion"
	defaultAgent = "/opt/omp/bin/omp"
)

type runtime struct{ agent []string }

func main() {
	r := &runtime{agent: agentSetting(os.Getenv("AGENT"))}
	if len(r.agent) == 0 {
		r.agent = []string{defaultAgent}
	}
	r.launch()
	_ = exec.Command(legion, "worker-shim", "--", legion, "claude-bridge", "--", "claude", "--print").Start()
}

func agentSetting(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Fields(s)
}

func (r *runtime) launch() {
	shim := []string{legion, "worker-shim", "--connect", os.Getenv("URL")}
	argv := reaping(append(shim, append([]string{"--"}, append(slices.Clone(r.agent), "--mode", "rpc")...)...))
	_ = exec.Command(argv[0], argv[1:]...).Start()
}

func reaping(argv []string) []string { return slices.Concat(argv[:2], []string{"--reap-orphans"}, argv[2:]) }
`,
	})
	rows := processRows(w)
	var bridge, claude, setting bool
	omp := 0
	for _, r := range rows {
		if r.Kind != kindProcess || len(r.Via) != 1 {
			continue
		}
		v := r.Via[0]
		if strings.Contains(v.Open, "a list that is shorter") {
			t.Fatalf("the form of a list that has no word 0 names a program:\n%s", dump(rows))
		}
		switch r.From[0].File {
		case "shim/shim.go":
			if o, ok := r.To.(agentOutsideEnd); ok && o.Thing == "outside|omp" && v.Name == "omp" && v.Store == "child process" && v.Waits &&
				strings.Contains(v.How, "word 0 of the arguments of the command legion worker-shim") && strings.Contains(v.How, "cmd/legiond/main.go:") {
				omp++
			}
			if v.Name == "legion claude-bridge" && len(toEnds(r)) == 1 && strings.Contains(toEnds(r)[0].Symbol, "runClaudeBridge") {
				bridge = true
			}
			if strings.Contains(v.Open, "words split from text at run time") && strings.Contains(v.Open, "legion worker-shim") {
				setting = true
			}
		case "cmd/legion/main.go":
			if o, ok := r.To.(agentOutsideEnd); ok && o.Thing == "outside|claude" && strings.Contains(v.How, "the arguments of the command legion claude-bridge") && strings.Contains(v.How, "shim/shim.go:") {
				claude = true
			}
		}
	}
	if omp != 1 || !bridge || !claude || !setting {
		t.Fatalf("omp rows %d, claude-bridge %v, claude %v, agent setting %v: the starts of the words after -- are not each read once:\n%s", omp, bridge, claude, setting, dump(rows))
	}
}

// Legion's Codex launch, copied in shape: the daemon starts sh -c with a startup script that
// shifts its first three words and execs "$@" (legion codex-bridge -- codex app-server), and
// sets LEGION_CODEX_BUN and LEGION_CODEX_ROLE_ENTRY in the environment it builds for the start.
// codex-bridge reads them from its environment list (strings.CutPrefix with "NAME=") and runs
// bun with the role server bundle, whose path the code declares as a constant.
func TestProcessCodexLaunchReadsTheShellTheEnvironmentAndTheBundle(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"runtime/runtime.go": `package runtime

const (
	CodexRoleEntry         = "legion/codex-role-server.js"
	CodexBunVariable       = "LEGION_CODEX_BUN"
	CodexRoleEntryVariable = "LEGION_CODEX_ROLE_ENTRY"
)

const CodexStartup = ` + "`" + `set -eu
fail() { printf '%s\n' "$1" >&2; exit 1; }
[ -f "$3" ] || fail 'Codex worker needs a readable gateway credential file'
printf '%s\n' "$1" > "$CODEX_HOME/config.toml"
shift 3
exec "$@"
` + "`" + `

func RoleArgs(entry string, args ...string) []string {
	return append([]string{"--no-env-file", "--config=/dev/null", entry}, args...)
}

func EnvValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := cutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}
`,
		"runtime/cut.go": `package runtime

import "strings"

func cutPrefix(s, prefix string) (string, bool) { return strings.CutPrefix(s, prefix) }
`,
		"cmd/legiond/main.go": `package main

import (
	"os"
	"os/exec"
	"path/filepath"

	"example.org/fixture/runtime"
)

const legion = "/opt/legion/bin/legion"

type install struct{ RoleEntry string }

var codexInstall = install{RoleEntry: "/opt/legion/claude-envoy/" + runtime.CodexRoleEntry}

func main() {
	cmd := exec.Command("/bin/sh", "-c", runtime.CodexStartup, "legion-codex", "model = x", "", os.Getenv("TOKEN"),
		legion, "codex-bridge", "--", "/opt/legion/codex/bin/codex", "app-server")
	cmd.Env = environment(codexInstall)
	_ = cmd.Run()
}

func environment(i install) []string {
	return []string{
		runtime.CodexBunVariable + "=" + "/usr/local/bin/bun",
		runtime.CodexRoleEntryVariable + "=" + i.RoleEntry,
		"HOME=" + filepath.Join(os.Getenv("STATE"), "panes"),
	}
}
`,
		"cmd/legion/main.go": `package main

import (
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"example.org/fixture/runtime"
)

func main() {
	root := &cobra.Command{Use: "legion"}
	root.AddCommand(&cobra.Command{Use: "codex-bridge -- <codex> app-server", RunE: runCodexBridge})
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}

func runCodexBridge(cmd *cobra.Command, args []string) error {
	env := os.Environ()
	bun, entry := runtime.EnvValue(env, runtime.CodexBunVariable), runtime.EnvValue(env, runtime.CodexRoleEntryVariable)
	if err := exec.Command(bun, runtime.RoleArgs(entry, "register")...).Run(); err != nil {
		return err
	}
	if err := exec.Command(runtime.EnvValue(env, "PUPPETEER_EXECUTABLE_PATH"), "--version").Run(); err != nil {
		return err
	}
	return exec.Command(args[0], args[1:]...).Run()
}
`,
	})
	rows := processRows(w)
	var bridge, codex, bundle, browser bool
	for _, r := range rows {
		if r.Kind != kindProcess || len(r.Via) != 1 {
			continue
		}
		v := r.Via[0]
		if o, ok := r.To.(agentOutsideEnd); ok && (o.Thing == "outside|fail" || o.Thing == "outside|panes") {
			t.Fatalf("%s is a shell function or a word of another variable, not a program:\n%s", o.Thing, dump(rows))
		}
		switch r.From[0].File {
		case "cmd/legiond/main.go":
			if v.Name == "legion codex-bridge" && len(toEnds(r)) == 1 && strings.Contains(v.How, `"$@" is the words after the shell string's name, less the 3`) {
				bridge = true
			}
		case "cmd/legion/main.go":
			if o, ok := r.To.(agentOutsideEnd); ok && o.Thing == "outside|codex" && strings.Contains(v.How, "cmd/legiond/main.go:") {
				codex = true
			}
			if ends := toEnds(r); len(ends) == 1 && ends[0].File == "legion/codex-role-server.js" && ends[0].Line == 0 && v.Name == "legion/codex-role-server.js" &&
				strings.Contains(v.How, "environment variable LEGION_CODEX_ROLE_ENTRY read at the 1 places") {
				bundle = true
			}
			if strings.Contains(v.Open, "environment variable PUPPETEER_EXECUTABLE_PATH") {
				browser = true
			}
		}
	}
	if !bridge || !codex || !bundle || !browser {
		t.Fatalf("codex-bridge %v, codex %v, role server bundle %v, unset browser variable %v:\n%s", bridge, codex, bundle, browser, dump(rows))
	}
}

// A shell string that picks one of two command lines handed after it (keep the first $n words,
// or drop them) runs each branch's "$@": the loop that keeps the first words starts the
// program the first word names; the shift by a run-time count leaves "$@" unknown; a branch that
// exits through a function runs nothing.
func TestProcessShellBranchesGiveEachValueOfTheArguments(t *testing.T) {
	w := agentFixture(t, "require github.com/spf13/cobra v1.10.2\n", map[string]string{
		"cmd/legiond/main.go": `package main

import (
	"os/exec"
	"strconv"
)

const selector = ` + "`" + `set -eu
root=$1
n=$2
shift 2
fail() {
  printf '%s\n' "selector: $1" >&2
  exit 1
}
if [ -d "$root/current" ]; then
  i=0
  for word do
    if [ "$i" -eq 0 ]; then set --; fi
    [ "$i" -lt "$n" ] || break
    set -- "$@" "$word"
    i=$((i + 1))
  done
elif [ -d "$root/legacy" ]; then
  shift "$n"
else
  fail "no plugins"
fi
exec "$@"
` + "`" + `

func main() {
	current := []string{"/usr/local/bin/legion", "claude-bridge", "--", "/opt/claude/bin/claude", "-p"}
	legacy := []string{"/usr/local/bin/legion", "claude-bridge", "--", "/opt/claude/bin/claude", "--plugin-dir", "/plugins/legion"}
	argv := append([]string{"/bin/sh", "-c", selector, "selector", "/plugins", strconv.Itoa(len(current))}, current...)
	argv = append(argv, legacy...)
	_ = exec.Command(argv[0], argv[1:]...).Run()
}
`,
		"cmd/legion/main.go": `package main

import (
	"os"
	"os/exec"

	"github.com/spf13/cobra"
)

func main() {
	root := &cobra.Command{Use: "legion"}
	root.AddCommand(&cobra.Command{Use: "claude-bridge -- <claude argv>", RunE: func(cmd *cobra.Command, args []string) error {
		return exec.Command(args[0], args[1:]...).Run()
	}})
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}
`,
	})
	rows := processRows(w)
	var bridge, unknown, claude bool
	for _, r := range rows {
		if r.Kind != kindProcess || len(r.Via) != 1 {
			continue
		}
		v := r.Via[0]
		if o, ok := r.To.(agentOutsideEnd); ok && o.Thing == "outside|fail" {
			t.Fatalf("the shell function fail is not a program:\n%s", dump(rows))
		}
		switch r.From[0].File {
		case "cmd/legiond/main.go":
			if v.Name == "legion claude-bridge" && len(toEnds(r)) == 1 && strings.Contains(v.How, `"$@" is the first words after the shell string's name, less the 2 that the shifts before drop, as many as the for loop at line 11 of the shell string keeps`) {
				bridge = true
			}
			if strings.Contains(v.Open, "$@") {
				unknown = true
			}
			if strings.Contains(v.How, `"$@" is the words after the shell string's name`) {
				t.Fatalf("the branch that exits through fail gives a value of \"$@\":\n%s", dump(rows))
			}
		case "cmd/legion/main.go":
			if o, ok := r.To.(agentOutsideEnd); ok && o.Thing == "outside|claude" && strings.Contains(v.How, "cmd/legiond/main.go:") {
				claude = true
			}
		}
	}
	if !bridge || !unknown || !claude {
		t.Fatalf("claude-bridge from the kept words %v, unknown words after the run-time shift %v, claude from the bridge %v:\n%s", bridge, unknown, claude, dump(rows))
	}
}

const agentRelayShim = `package shim

import (
	"bytes"
	"net"
	"os/exec"

	"example.org/fixture/shimwire"
)

type relay struct {
	child    *shimwire.Writer
	out      *outbox
	stopping bool
	ready    bool
	held     shimwire.Frame
	queue    [][][]byte
	record   *shimwire.Writer
}

func Run(address string, argv []string) error {
	conn, err := net.Dial("unix", address)
	if err != nil {
		return err
	}
	w := shimwire.NewWriter(conn)
	if err := w.WriteFrame(shimwire.Hello2{Token: "t"}); err != nil {
		return err
	}
	if err := w.WriteFrame(shimwire.Response{ID: "ready"}); err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	s := &relay{child: shimwire.NewWriter(stdin), out: &outbox{w: w}, record: shimwire.NewWriter(&bytes.Buffer{})}
	go s.fromChild(shimwire.NewReader(stdout))
	r := shimwire.NewReader(conn)
	for {
		line, err := r.ReadLine()
		if err != nil {
			return err
		}
		s.fromDaemon(line)
	}
}

func (s *relay) fromDaemon(line []byte) {
	frame, err := shimwire.Decode(line)
	if err != nil {
		s.toChild(line)
		return
	}
	switch frame.(type) {
	case shimwire.HelloAck, shimwire.Response:
		return
	case shimwire.Stop:
		s.stopping = true
		return
	}
	if s.ready {
		s.toChild(line)
	}
	_ = s.record.WriteLine(line)
}

func (s *relay) toChild(line []byte) { _ = s.child.WriteLine(line) }

func (s *relay) fromChild(r *shimwire.Reader) {
	for {
		line, err := r.ReadLine()
		if err != nil {
			return
		}
		s.harnessLine(line)
	}
}

func (s *relay) harnessLine(line []byte) {
	frame, err := shimwire.Decode(line)
	if err == nil {
		if _, hello := frame.(shimwire.Hello2); !hello {
			s.harness(frame, [][]byte{line})
		}
		return
	}
	s.out.send([][]byte{line})
}

func (s *relay) harness(frame shimwire.Frame, lines [][]byte) {
	if _, held := s.held.(shimwire.Response); held {
		s.queue = append(s.queue, lines)
		return
	}
	var written [][][]byte
	if _, kept := frame.(shimwire.StopResult); !kept {
		written = append(written, lines)
	}
	s.out.send(written...)
}

type outbox struct{ w *shimwire.Writer }

type queued struct{ lines [][]byte }

func (o *outbox) send(frames ...[][]byte) {
	for _, frame := range frames {
		o.write(queued{lines: frame})
	}
}

func (o *outbox) write(q queued) { _ = writeLines(o.w, q.lines) }

func writeLines(w *shimwire.Writer, lines [][]byte) error {
	for _, line := range lines {
		if err := w.WriteLine(line); err != nil {
			return err
		}
	}
	return nil
}
`

func agentBackendFiles(keep string) map[string]string {
	files := agentStreamFiles()
	files["shimwire/frames.go"] = strings.Replace(strings.Replace(files["shimwire/frames.go"],
		"type Stop struct{ ID string }\n", "type Stop struct{ ID string }\ntype Handoff struct{ ID string }\n", 1),
		"func (Stop) FrameType() string             { return \"stop\" }\n",
		"func (Stop) FrameType() string             { return \"stop\" }\nfunc (Handoff) FrameType() string          { return \"handoff\" }\n", 1)
	files["shimwire/frames.go"] = strings.Replace(files["shimwire/frames.go"], "\tcase \"stop\":\n",
		"\tcase \"handoff\":\n\t\tvar f Handoff\n\t\treturn f, json.Unmarshal(line, &f)\n\tcase \"stop\":\n", 1)
	files["stream/listener.go"] = strings.Replace(files["stream/listener.go"], "\tconn := newConn(nc)\n", "\tconn := newConn(nc)\n\tConns[hello.Token] = conn\n", 1)
	files["stream/compact.go"] = `package stream

import "example.org/fixture/shimwire"

// Conns is the daemon's shim connections, by token.
var Conns = map[string]*Conn{}

func (c *Conn) Compact(id string) error { return c.w.WriteFrame(shimwire.Handoff{ID: id}) }
`
	files["supervise/supervise.go"] = `package supervise

// Conn is runtime.Conn: the machine asks its session through the interface.
type Conn interface{ Compact(id string) error }

type Machine struct{ conn Conn }

func New(c Conn) *Machine { return &Machine{conn: c} }

func (m *Machine) Compact() error { return m.conn.Compact("handoff") }
`
	files["api/api.go"] = `package api

import (
	"errors"

	"example.org/fixture/runtime"
	"example.org/fixture/stream"
	"example.org/fixture/supervise"
)

func Compact(backend runtime.Backend, m *supervise.Machine) error {
	if runtime.Of(backend) != runtime.` + keep + ` {
		return errors.New("this backend does not compact")
	}
	return m.Compact()
}

// Unused reaches the machine without the test, but no main calls it.
func Unused(m *supervise.Machine) error { return m.Compact() }

// Ask notes a Codex session, and asks every session for a prompt.
func Ask(backend runtime.Backend, c *stream.Conn) (string, error) {
	kind := "other"
	if runtime.Of(backend) == runtime.BackendCodex {
		kind = "codex"
	}
	return c.Prompt(kind)
}
`
	files["runtime/backend.go"] = `package runtime

type Backend string

const (
	BackendOmp    Backend = "omp"
	BackendClaude Backend = "claude"
	BackendCodex  Backend = "codex"
)

func Of(b Backend) Backend {
	if b == "" {
		return BackendOmp
	}
	return b
}

type resolver func(legion string) []string

var resolvers = map[Backend]resolver{
	BackendCodex: codexWords,
}

func codexWords(legion string) []string { return []string{legion, "codex-bridge", "--", "codex"} }

type launch struct{ backend Backend }

func (l launch) runsOmp() bool { return Of(l.backend) == BackendOmp }

// Words is the words after worker-shim's "--" for a backend: what is not Oh My Pi or Codex is
// Claude.
func Words(backend Backend, legion string) []string {
	l := launch{backend}
	if l.runsOmp() {
		return []string{"omp"}
	}
	if Of(backend) == BackendCodex {
		return resolvers[backend](legion)
	}
	return claudeWords(legion)
}

func claudeWords(legion string) []string { return []string{legion, "claude-bridge", "--", "claude"} }

// Launcher is the tmux runtime's: each backend's launcher writes its words.
type Launcher interface{ Words(legion string) []string }

type codexLauncher struct{}

func (codexLauncher) Words(legion string) []string { return []string{legion, "codex-bridge", "--", "app-server"} }

func newCodexLauncher() Launcher { return codexLauncher{} }

var launchers = map[Backend]func() Launcher{BackendCodex: newCodexLauncher}

// PaneWords is the words of the launcher the backend's map entry makes.
func PaneWords(backend Backend, legion string) []string {
	make, ok := launchers[backend]
	if !ok {
		return nil
	}
	return make().Words(legion)
}
`
	files["cmd/legiond/main.go"] = `package main

import (
	"os"
	"os/exec"

	"example.org/fixture/api"
	"example.org/fixture/runtime"
	"example.org/fixture/stream"
	"example.org/fixture/supervise"
)

func main() {
	backend := runtime.Backend(os.Getenv("BACKEND"))
	args := append([]string{"worker-shim", "--"}, runtime.Words(backend, "/opt/legion")...)
	_ = exec.Command("/opt/legion", args...).Start()
	pane := append([]string{"worker-shim", "--"}, runtime.PaneWords(backend, "/opt/legion")...)
	_ = exec.Command("/opt/legion", pane...).Start()
	l := &stream.Listener{}
	go l.Serve()
	_ = api.Compact(backend, supervise.New(stream.Conns["t"]))
	_, _ = api.Ask(backend, stream.Conns["t"])
	_ = protected(os.Args)
}

const claudeBridge = "claude-bridge"

// protected is the memory guard's: it knows each bridge by its words, for every backend.
func protected(argv []string) bool {
	return len(argv) > 1 && (argv[1] == "codex-bridge" || argv[1] == claudeBridge)
}
`
	files["cmd/legion/main.go"] = `package main

import (
	"os"

	"github.com/spf13/cobra"

	"example.org/fixture/claudebridge"
	"example.org/fixture/codexbridge"
	"example.org/fixture/shim"
)

func main() {
	root := &cobra.Command{Use: "legion"}
	workerShim := &cobra.Command{Use: "worker-shim -- <argv>", RunE: runShim}
	codex := &cobra.Command{Use: "codex-bridge -- <argv>", RunE: runCodex}
	claude := &cobra.Command{Use: "claude-bridge", RunE: runClaude}
	root.AddCommand(workerShim)
	root.AddCommand(codex)
	root.AddCommand(claude)
	root.SetArgs(os.Args[1:])
	_ = root.Execute()
}

func runShim(_ *cobra.Command, args []string) error { return shim.Run("/run/legion.sock", args) }

func runCodex(*cobra.Command, []string) error { return codexbridge.Run() }

func runClaude(*cobra.Command, []string) error { return claudebridge.Run() }
`
	for _, name := range []string{"codexbridge", "claudebridge"} {
		files[name+"/bridge.go"] = "package " + name + `

import (
	"os"

	"example.org/fixture/shimwire"
)

func Run() error {
	r := shimwire.NewReader(os.Stdin)
	w := shimwire.NewWriter(os.Stdout)
	for {
		line, err := r.ReadLine()
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.Prompt:
			_ = w.WriteFrame(shimwire.Response{ID: f.ID})
		case shimwire.Handoff:
			_ = w.WriteFrame(shimwire.Response{ID: f.ID})
		}
	}
}
`
	}
	return files
}

func agentRelayTakers(rows []row) (map[string]string, map[string]string) {
	takers, hows := map[string]string{}, map[string]string{}
	for _, r := range rows {
		if r.Via[0].Role != "send" || r.From[0].File != "shim/shim.go" || !strings.Contains(r.Via[0].Store, "stdin") {
			continue
		}
		to := "open"
		if ends, ok := r.To.([]end); ok {
			var files []string
			for _, e := range ends {
				files = append(files, e.File)
			}
			sort.Strings(files)
			to = strings.Join(files, " ")
		}
		takers[r.Name], hows[r.Name] = to, r.Via[0].How
	}
	return takers, hows
}

// A frame the daemon sends only when the claim's backend is Oh My Pi reaches no bridge program
// that the daemon starts only for another backend: the worker shim passes the handoff on to its
// child, but neither the Codex bridge (whose word only the map entry of runtime.BackendCodex
// writes) nor the Claude bridge (whose word only a test for runtime.BackendClaude writes) is that
// child when the handoff is sent. A prompt, which the daemon sends for every backend, reaches
// both, and the bridge no command runs keeps its prompt. When api.Compact keeps runtime.BackendCodex
// instead, the handoff reaches the Codex bridge only.
func TestStreamFrameSentUnderABackendTestSkipsOtherBackendsPrograms(t *testing.T) {
	const cobraDeps = "require github.com/spf13/cobra v1.10.2\n"
	files := agentBackendFiles("BackendOmp")
	files["shim/shim.go"] = agentRelayShim
	rows := streamRows(agentFixture(t, cobraDeps, files))
	takers, hows := agentRelayTakers(rows)
	if takers["handoff"] != "open" || takers["prompt"] != "bridge/bridge.go claudebridge/bridge.go codexbridge/bridge.go" {
		t.Fatalf("the relay's takers: %v\n%s", takers, dump(rows))
	}
	for _, part := range []string{
		"the case at codexbridge/bridge.go:24 does not take it: the frame is sent only when runtime.Backend is runtime.BackendOmp (api/api.go:12), and legion codex-bridge starts only when runtime.Backend is runtime.BackendCodex (runtime/backend.go:54, runtime/backend.go:21)",
		"the case at claudebridge/bridge.go:24 does not take it: the frame is sent only when runtime.Backend is runtime.BackendOmp (api/api.go:12), and legion claude-bridge starts only when runtime.Backend is runtime.BackendClaude (runtime/backend.go:37, runtime/backend.go:34)",
	} {
		if !strings.Contains(hows["handoff"], part) {
			t.Errorf("the handoff's how lacks %q:\n%s", part, hows["handoff"])
		}
	}
	for _, r := range rows {
		if r.Name == "handoff" && r.From[0].File == "shim/shim.go" && r.Via[0].Role == "send" && !strings.Contains(fmt.Sprint(r.To), "no taker of the handoff frame on the shimwire over a child process's stdin and stdout runs where it is sent: the case at") {
			t.Errorf("the handoff's open end does not say why no taker runs: %v", r.To)
		}
	}
	if strings.Contains(hows["prompt"], "does not take it") {
		t.Errorf("the prompt's how drops a taker:\n%s", hows["prompt"])
	}
	for _, r := range rows {
		if r.Name == "handoff" && r.Via[0].Role == "send" && r.From[0].File == "stream/compact.go" && !strings.Contains(fmt.Sprint(r.To), "shim/shim.go") {
			t.Errorf("the daemon's handoff does not reach the shim: %v", r.To)
		}
	}

	files = agentBackendFiles("BackendCodex")
	files["shim/shim.go"] = agentRelayShim
	takers, hows = agentRelayTakers(streamRows(agentFixture(t, cobraDeps, files)))
	if takers["handoff"] != "codexbridge/bridge.go" || !strings.Contains(hows["handoff"], "legion claude-bridge starts only when runtime.Backend is runtime.BackendClaude") {
		t.Errorf("with api.Compact keeping the Codex backend, the handoff's takers are %q:\n%s", takers["handoff"], hows["handoff"])
	}
}

// Tests of two values of one enumeration that no run passes (the code tested two variables) say
// nothing of that enumeration; tests of one value keep the constants both allow.
func TestGuardsThatNoRunPassesSayNothing(t *testing.T) {
	pkg := types.NewPackage("example.org/fixture/runtime", "runtime")
	tn := types.NewTypeName(token.NoPos, pkg, "Backend", nil)
	named := types.NewNamed(tn, types.Typ[types.String], nil)
	omp := types.NewConst(token.NoPos, pkg, "BackendOmp", named, constant.MakeString("omp"))
	codex := types.NewConst(token.NoPos, pkg, "BackendCodex", named, constant.MakeString("codex"))
	onlyCodex := agentGuard{tn: {[]*types.Const{codex}, []string{"a.go:1"}}}
	if got := agentAnd(onlyCodex, agentGuard{tn: {[]*types.Const{omp}, []string{"b.go:2"}}}); len(got) != 0 {
		t.Errorf("codex and omp at once: %v", got)
	}
	got := agentAnd(onlyCodex, agentGuard{tn: {[]*types.Const{codex, omp}, []string{"b.go:2"}}})
	if x := got[tn]; len(x.consts) != 1 || x.consts[0] != codex || fmt.Sprint(x.where) != "[a.go:1 b.go:2]" {
		t.Errorf("codex and one of codex, omp: %v", got)
	}
	either := agentOr(onlyCodex, agentGuard{tn: {[]*types.Const{omp}, []string{"b.go:2", "c.go:3", "d.go:4"}}})
	if x := either[tn]; len(x.consts) != 2 || fmt.Sprint(x.where) != "[a.go:1 b.go:2 c.go:3]" {
		t.Errorf("codex or omp: %v", either)
	}
	if got := agentOr(onlyCodex, agentGuard{}); len(got) != 0 {
		t.Errorf("codex or anything: %v", got)
	}
}
