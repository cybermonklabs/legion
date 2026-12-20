//go:build linux && e2e

package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

// crashKeeperVariable runs this test binary as the launcher side of
// scripts/e2e/claude-crash-recovery/fixture.ts, which names the act in it: keep, read or put.
// TestMain runs a mainHelpers helper before its guard, which starts git and jj, so the fixture's
// frequent reads do not wait on them.
const crashKeeperVariable = "CRASH_FIXTURE_KEEPER"

func init() {
	mainHelpers[crashKeeperVariable] = crashKeeperMain
}

// crashKeeperMain is the launcher's keeping of a Claude Code session in Oh My Pi's session table,
// by its own code in a start's order (manager.start): for a resume, the lookup of the transcript's
// row (resumable), then the restore of the session's files and the bridge's journal from their
// rows (claudeKeeper.open), then the periodic saves (claudeKeeper.run) until the fixture kills this
// process with SIGKILL, as a pod's loss ends its launcher. It writes ready in CF_KEEPER_DIR once the
// restore is done, since the bridge may start only then. read and put copy one row out of the table
// and into it, the latter as a save that held those bytes would leave the row. The fixture names the
// session, its configuration directory and the session database's URL file; this helper decides
// nothing of recovery.
func crashKeeperMain() {
	if err := crashKeeper(context.Background(), os.Getenv(crashKeeperVariable)); err != nil {
		fmt.Fprintln(os.Stderr, "crash fixture keeper:", err)
		os.Exit(1)
	}
}

func crashKeeper(ctx context.Context, mode string) error {
	env := []string{
		claudelaunch.SessionVariable + "=" + os.Getenv("CF_KEEPER_SESSION"),
		ompsessions.StorageVariable + "=" + ompsessions.SQLStorage,
		ompsessions.DSNFileVariable + "=" + os.Getenv("CF_KEEPER_DSN_FILE"),
		"CLAUDE_CONFIG_DIR=" + os.Getenv("CF_KEEPER_CONFIG"),
	}
	switch mode {
	case "keep":
		return crashKeep(ctx, env)
	case "read", "put":
		sessions, err := newSessionDial(env, "")
		if err != nil {
			return err
		}
		conn, err := sessions.dial(ctx, ompsessions.CreateTables)
		if err != nil {
			return err
		}
		defer closeSessions(conn)
		path := os.Getenv("CF_KEEPER_PATH")
		row, ok, err := ompsessions.Read(ctx, conn, path)
		if err != nil {
			return err
		}
		if mode == "read" {
			if !ok {
				return nil
			}
			return crashWriteFile(os.Getenv("CF_KEEPER_OUT"), row)
		}
		content, err := os.ReadFile(os.Getenv("CF_KEEPER_IN"))
		if err != nil {
			return err
		}
		saved := ompsessions.Absent
		if ok {
			saved = int64(len(row))
		}
		return ompsessions.Replace(ctx, conn, path, saved, content, time.Now())
	}
	return fmt.Errorf("%s=%q names no act: keep, read or put", crashKeeperVariable, mode)
}

func crashKeep(ctx context.Context, env []string) error {
	dir := os.Getenv("CF_KEEPER_DIR")
	log, err := os.OpenFile(filepath.Join(dir, "keeper.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	resume := os.Getenv("CF_KEEPER_RESUME")
	keeper, err := newClaudeKeeper(env, resume, "", log)
	if err != nil {
		return err
	}
	if keeper == nil {
		return fmt.Errorf("the environment keeps no Claude Code session")
	}
	var conn *ompsessions.Conn
	if resume != "" {
		if _, conn, err = resumable(ctx, env, resume, "", log); err != nil {
			return err
		}
	}
	if err := keeper.open(ctx, conn); err != nil {
		return err
	}
	if err := crashWriteFile(filepath.Join(dir, "ready"), []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n")); err != nil {
		return err
	}
	keeper.run()
	return nil
}

func crashWriteFile(path string, data []byte) error {
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}
