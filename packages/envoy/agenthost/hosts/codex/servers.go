package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/slackpost"
)

const (
	envoyInstructions    = "Use Envoy tools to message sessions, subscribe to events or manage role claims."
	dispatchInstructions = " For Dispatch work, including asks, use the `dispatch` tool. Load the `using-dispatch` skill for the workflow."
	noThreadEnvoy        = "Codex did not identify the calling thread in _meta.threadId, so no Envoy tool ran: a tool acts only as the thread Codex names there"
	noThreadDispatch     = "dispatch: this call names no Codex thread in _meta.threadId, so the dispatch tool ran nothing: it acts only as the thread Codex names there, never as a session a record or an argument names\n[exit 2]"
	socketPathMax        = 100
)

var threadShape = regexp.MustCompile(`^[0-9A-Za-z-]+$`)

// ServerOptions is what the MCP server of one Codex connection needs. Poster is the Slack poster
// command. DispatchTool and Dispatch come together: Dispatch makes the handler that runs the
// dispatch tool as one thread.
type ServerOptions struct {
	Version      string
	Lookup       agentsession.Lookup
	Poster       []string
	DispatchTool *mcp.Tool
	Dispatch     func(thread string) mcp.ToolHandler
}

// Server is the MCP server of one Codex connection. Every Codex thread that calls it gets its own
// Envoy tool server, whose agent socket is that thread's, so each tool acts as the calling thread.
type Server struct {
	options ServerOptions
	front   *mcp.Server
	ctx     context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	threads map[string]*threadTools
}

type threadTools struct {
	envoyOnce sync.Once
	envoy     *mcp.ClientSession
	envoyErr  error

	dispatchOnce sync.Once
	dispatch     mcp.ToolHandler
}

// NewServer makes the server of one Codex connection.
func NewServer(o ServerOptions) (*Server, error) {
	if (o.DispatchTool == nil) != (o.Dispatch == nil) {
		return nil, errors.New("the Codex dispatch tool needs both its definition and its runner")
	}
	if o.Lookup == nil {
		o.Lookup = func(string) (string, bool) { return "", false }
	}
	instructions := envoyInstructions
	if o.Dispatch != nil {
		instructions += dispatchInstructions
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		options: o,
		front: mcp.NewServer(&mcp.Implementation{Name: "envoy", Version: o.Version}, &mcp.ServerOptions{
			Instructions: instructions,
			Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		}),
		ctx:     ctx,
		cancel:  cancel,
		threads: map[string]*threadTools{},
	}
	for _, tool := range envoytools.Tools() {
		s.front.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Input}, s.callEnvoy)
	}
	if o.Dispatch != nil {
		s.front.AddTool(o.DispatchTool, s.callDispatch)
	}
	return s, nil
}

// Run serves the connection on t until it ends, then stops every thread's server.
func (s *Server) Run(ctx context.Context, t mcp.Transport) error {
	defer s.close()
	err := s.front.Run(ctx, t)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (s *Server) close() {
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, tools := range s.threads {
		if tools.envoy != nil {
			_ = tools.envoy.Close()
		}
	}
}

func callingThread(meta mcp.Meta) (string, bool) {
	thread, ok := meta["threadId"].(string)
	return thread, ok && threadShape.MatchString(thread)
}

func refusal(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func (s *Server) tools(thread string) *threadTools {
	s.mu.Lock()
	defer s.mu.Unlock()
	tools := s.threads[thread]
	if tools == nil {
		tools = &threadTools{}
		s.threads[thread] = tools
	}
	return tools
}

func (s *Server) callDispatch(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	thread, ok := callingThread(req.Params.Meta)
	if !ok {
		return refusal(noThreadDispatch), nil
	}
	tools := s.tools(thread)
	tools.dispatchOnce.Do(func() { tools.dispatch = s.options.Dispatch(thread) })
	return tools.dispatch(ctx, req)
}

func (s *Server) callEnvoy(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	thread, ok := callingThread(req.Params.Meta)
	if !ok {
		return refusal(noThreadEnvoy), nil
	}
	tools := s.tools("one-server-for-every-thread")
	tools.envoyOnce.Do(func() { tools.envoy, tools.envoyErr = s.connectThread(thread) })
	if tools.envoyErr != nil {
		return refusal("the Envoy tools of Codex thread " + thread + " cannot start: " + tools.envoyErr.Error()), nil
	}
	params := &mcp.CallToolParams{Meta: req.Params.Meta, Name: req.Params.Name}
	if len(req.Params.Arguments) > 0 {
		params.Arguments = req.Params.Arguments
	}
	return tools.envoy.CallTool(ctx, params)
}

func (s *Server) connectThread(thread string) (*mcp.ClientSession, error) {
	socket, err := ThreadSocket(thread, func(key string) string { value, _ := s.options.Lookup(key); return value })
	if err != nil {
		return nil, err
	}
	lookup := func(key string) (string, bool) {
		switch key {
		case agentsession.SocketVar:
			return socket, true
		case agentsession.SocketKindVar:
			return "terminal", true
		default:
			return s.options.Lookup(key)
		}
	}
	userAgent := "agent-host"
	if fields := strings.Fields(s.options.Version); len(fields) > 0 {
		userAgent += "/" + fields[0]
	}
	server, err := envoytools.NewServer(envoytools.Options{
		Config:  envoyops.Config{Lookup: lookup, Ancestry: agentsession.ProcessAncestry, UserAgent: userAgent},
		Slack:   slackpost.Environment{Lookup: lookup, Poster: s.options.Poster},
		Version: s.options.Version,
	})
	if err != nil {
		return nil, err
	}
	clientSide, serverSide := mcp.NewInMemoryTransports()
	go func() { _ = server.Run(s.ctx, serverSide) }()
	return mcp.NewClient(&mcp.Implementation{Name: "codex-thread", Version: s.options.Version}, nil).Connect(s.ctx, clientSide, nil)
}

// ThreadSocket is the agent socket of one Codex thread: the same path for every agent-host of
// the Codex process, in the first private base whose path fits a Unix socket address.
func ThreadSocket(thread string, getenv func(string) string) (string, error) {
	if !threadShape.MatchString(thread) {
		return "", fmt.Errorf("%q is not a Codex thread id, so it names no socket", thread)
	}
	sum := sha256.Sum256([]byte(thread))
	file := "/codex-envoy/cx-" + hex.EncodeToString(sum[:8]) + ".sock"
	var passedOver []string
	for _, base := range socketBases(getenv) {
		path := base + file
		if len(path) <= socketPathMax {
			return path, nil
		}
		passedOver = append(passedOver, path)
	}
	if len(passedOver) == 0 {
		return "", errors.New("none of XDG_RUNTIME_DIR, CODEX_HOME and HOME names an absolute directory only this user can create in, and a thread's socket never goes in a base other users share")
	}
	return "", fmt.Errorf("every private base makes a socket path longer than %d bytes (%s); name a shorter directory only this user can write in XDG_RUNTIME_DIR", socketPathMax, strings.Join(passedOver, ", "))
}

func socketBases(getenv func(string) string) []string {
	var bases []string
	add := func(base string) {
		if strings.HasPrefix(base, "/") && !slices.Contains(bases, strings.TrimRight(base, "/")) {
			bases = append(bases, strings.TrimRight(base, "/"))
		}
	}
	add(getenv("XDG_RUNTIME_DIR"))
	add(getenv("CODEX_HOME"))
	if home := getenv("HOME"); strings.HasPrefix(home, "/") {
		add(strings.TrimRight(home, "/") + "/.codex")
	}
	return bases
}
