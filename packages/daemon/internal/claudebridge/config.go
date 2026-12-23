package claudebridge

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
)

type Config struct {
	Argv          []string
	Env           []string
	SessionID     string
	Seed          bool
	Title         string
	DaemonURL     string
	BootTokenFile string
	Generation    uint64
	Stdin         io.Reader
	Stdout        io.Writer
	Log           io.Writer
	Clock         Clock
	TempDir       string
	JournalSink   JournalSink
	SaveGate      bool
	Held          HeldReporter

	journalFile          func(name string, flag int, perm os.FileMode) (journalFile, error)
	pipeRead             func(syscall.RawConn) syscall.RawConn
	outputLines          *nativeLines
	readProc             func(path string) ([]byte, error)
	rewriteEvery         int
	journalReady         func(*Journal)
	syncTranscript       func(*os.File) error
	recordingSyncFailure func()
	answeringStop        func()
}

type Clock interface {
	After(d time.Duration) <-chan time.Time
	Now() time.Time
}

type wallClock struct{}

func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (wallClock) Now() time.Time { return time.Now() }

func (cfg Config) clock() Clock {
	if cfg.Clock == nil {
		return wallClock{}
	}
	return cfg.Clock
}

func Configure(argv, env []string) (Config, error) {
	if len(argv) == 0 {
		return Config{}, errors.New("no claude command to run after --")
	}
	session, fresh, err := sessionOf(argv[1:])
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Argv:          argv,
		Env:           env,
		SessionID:     session,
		Seed:          fresh,
		DaemonURL:     envValue(env, "LEGION_DAEMON_URL"),
		BootTokenFile: envValue(env, "LEGION_BOOT_TOKEN_FILE"),
		Generation:    generationOf(envValue(env, "LEGION_GENERATION")),
		SaveGate:      envValue(env, claudelaunch.SaveGateVariable) == "1",
	}
	if fresh {
		role, issue := envValue(env, "LEGION_ROLE"), envValue(env, "LEGION_ISSUE")
		if role == "" || issue == "" {
			return Config{}, errors.New("LEGION_ROLE and LEGION_ISSUE are required to title a fresh session")
		}
		cfg.Title = "Legion " + role + " · " + issue
	}
	return cfg, nil
}

func generationOf(value string) uint64 {
	generation, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0
	}
	return generation
}

func sessionOf(args []string) (id string, fresh bool, err error) {
	found := 0
	for i := 0; i < len(args); i++ {
		for _, flag := range []string{"--session-id", "--resume"} {
			value, ok := "", false
			if args[i] == flag && i+1 < len(args) {
				value, ok = args[i+1], true
				i++
			} else if v, cut := strings.CutPrefix(args[i], flag+"="); cut {
				value, ok = v, true
			}
			if !ok {
				continue
			}
			if value == "" {
				return "", false, fmt.Errorf("%s names no session", flag)
			}
			found++
			id, fresh = value, flag == "--session-id"
			break
		}
	}
	if found != 1 {
		return "", false, errors.New("the claude command must name its session with exactly one --session-id or --resume")
	}
	return id, fresh, nil
}

func envValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}
