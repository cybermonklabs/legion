package agenthistory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Backfill records the conversations the daemon's agents had before their registrations were
// recorded, each found by the title its session gave itself (Title). A conversation is
// recorded, as a scanned one, only when neither of two marks tells its session a subagent's (where
// it lies: inside a session's directory; or a header that names a seanceSource), its title names
// an issue role and issue (never the controller's), and its last envoy-role-claim entry names an
// agent of that role on that issue and project. Every other conversation is skipped with one log
// line naming its path and why, including a subagent identified by either mark regardless of its
// title and role claim. A conversation already recorded is never rewritten
// (store.Store.ScanConversation). Both marks are read under session files (Files) and in Oh My
// Pi's session table (Table) alike.
//
// One mark is where a session lies: Oh My Pi lays out a subagent's session inside a directory
// named after its parent session's file minus `.jsonl`, so the path of the directory it lies in
// plus `.jsonl` is its parent's session (oh-my-pi
// packages/coding-agent/src/session/session-manager.ts, resolveBreadcrumbToInteractiveRoot;
// Legion's own reader of that layout is transcriptSaysSubagent in
// packages/pi-shared/src/subagent-session.ts). Only a subagent's session lies there. The other is
// a header that names a seanceSource, which Oh My Pi's forkFrom sets only on a seance fork
// (session-manager.ts at v18.18.6-sami.20261127-055727). Neither a subagent's title nor its role
// claim tells it from an agent's own session: a seance consult is a subagent's session forked from
// the session it consults, and copies that session's title and entries, its envoy-role-claim among
// them. Nor does its parentSession header, which Oh My Pi also sets on a fork, on a branch into a
// new file and on a move to a sibling file of an agent's own session. A /tan clone
// (packages/coding-agent/src/modes/controllers/tan-command-controller.ts) is a subagent's session
// too: /tan forks the agent's session with forkFrom and no seance flag into that session's own
// directory, as `Tan-<id>.jsonl`, and runs the clone as a task, so its header names no
// seanceSource and only where it lies marks it.
//
// An agent's own fork, moveTo move and lost-lease move lie in no session's directory and name no
// seanceSource, so their titles and role claims decide them, as they decide any agent's own
// session: a fork (SessionManager.fork) is written to the sessions directory, beside the session it
// came from; a move to another working directory (moveTo) to that directory's sessions folder,
// under the same id; and a move off a lost lease (#moveOffSessionFile) to a sibling file beside the
// one it left, under a new id.
//
// Under the session table, a seance consult or /tan clone whose parent session lost its lease
// follows the parent (#runParentMoveFollow); under session files no subagent's session follows its
// parent. The consult or clone waits up to one second for a move-off of its parent recorded in this
// process (sessionMoveOffs, the move-offs this process made, each with the sibling the session went
// on in; no record names another process's move). Where it finds one, it moves under the directory
// of that sibling, or of the last sibling the parent went on in after it, at the same relative
// path, keeping its id, so it still lies in a session's directory and is skipped there by where it
// lies. Where it finds none, since another process holds or moved the parent, the parent's move
// came after the wait, or the parent's manager has left that sibling since (closed it, or opened or
// started another session) and so forgotten its move-off (#forgetMoveOffs), it forks to a session
// of its own beside the parent's file (#moveOffSessionFile), its header naming the parent as
// parentSession. A forked seance consult keeps its seanceSource and is skipped by it. A forked /tan
// clone names no seanceSource, so it escapes both marks and is recorded as a scanned conversation
// of the role whose claim it copied, which store.Store.RoleConversations ranks below every
// registered conversation of that role.
type Backfill struct {
	// Project is the Legion project token (claim.ProjectToken) every token is built with.
	Project string
	Store   Store
	Now     func() time.Time
	Log     *slog.Logger
}

// Table backfills from Oh My Pi's session table (omp_session_files) under a database store. It
// lists every row by its path and title columns alone (ompsessions.List). A row whose path's
// directory plus `.jsonl` is another row's path is a subagent's session (Backfill), skipped before
// its title is weighed, and a row whose title column rules it out is skipped with nothing more
// read. Each other session's head, read by its path (ompsessions.DescribeHead), gives its header
// and, where its title column is NULL (a row Import wrote), its title; its role claim comes from
// its whole content, read only for a session whose title and header qualify it. A content whose
// header names a seanceSource is a subagent's session too (Backfill), skipped before its role
// claim is weighed: a seance consult forked beside its parent session's file after the parent lost
// its lease lies in no session's directory.
func (b Backfill) Table(ctx context.Context, conn *ompsessions.Conn) error {
	listed, err := ompsessions.List(ctx, conn)
	if err != nil {
		return err
	}
	sessions := make(map[string]struct{}, len(listed))
	for _, session := range listed {
		sessions[session.Path] = struct{}{}
	}
	for _, session := range listed {
		if err := b.tableSession(ctx, conn, session, sessions); err != nil {
			return err
		}
	}
	return nil
}

// tableSession backfills the session the table holds at session.Path (Table), sessions holding the
// path of every session listed.
func (b Backfill) tableSession(ctx context.Context, conn *ompsessions.Conn, session ompsessions.Listed, sessions map[string]struct{}) error {
	parent := enclosingSession(session.Path)
	if _, subagent := sessions[parent]; subagent {
		b.skip(session.Path, subagentSession(parent))
		return nil
	}
	if session.Titled {
		if _, _, why := parseTitle(session.Title); why != "" {
			b.skip(session.Path, why)
			return nil
		}
	}
	d, found, err := ompsessions.DescribeHead(ctx, conn, session.Path)
	if err != nil || !found {
		return b.unread(ctx, session.Path, err)
	}
	if session.Titled {
		d.Title, d.TitleSource = session.Title, session.TitleSource
	}
	role, issue, why := b.qualify(d)
	if why != "" {
		b.skip(session.Path, why)
		return nil
	}
	content, found, err := ompsessions.Read(ctx, conn, session.Path)
	if err != nil || !found {
		return b.unread(ctx, session.Path, err)
	}
	source, _ := seanceSource(bytes.NewReader(content)) // A bytes.Reader fails never.
	if source != "" {
		b.skip(session.Path, seanceConsult(source))
		return nil
	}
	d.RoleClaim = ompsessions.Describe(content).RoleClaim
	return b.recordOMP(ctx, session.Path, d, role, issue)
}

// unread skips the session at path that a read of the table by its path did not answer, err being
// the read's error and nil where the table no longer holds the session. Where ctx ended it skips
// nothing and answers ctx's error, which ends the backfill.
func (b Backfill) unread(ctx context.Context, path string, err error) error {
	switch {
	case err == nil:
		b.skip(path, "the session table no longer holds it")
	case ctx.Err() != nil:
		return ctx.Err()
	default:
		b.skip(path, fmt.Sprintf("its content could not be read: %v", err))
	}
	return nil
}

// Files backfills from the Oh My Pi session files under dir, the pane home's sessions directory, at
// any depth. A file whose directory's path plus `.jsonl` is a regular file lies in that session's
// directory, where Oh My Pi lays out a subagent's session (resolveBreadcrumbToInteractiveRoot;
// pi-shared's transcriptSaysSubagent reads the same layout), so it is a subagent's session
// (Backfill) and is skipped before its title is read, whatever its title and role claim would say;
// a file for which that could not be checked is skipped too. A /tan clone lies in its parent's
// directory, and this skips it (Backfill). A file whose title qualifies and whose header names
// a seanceSource is a subagent's session too (Backfill), skipped before its role claim is read,
// and so is one whose header could not be read. A fork of an agent's session lies in the sessions
// directory beside it, a move to another working directory in that directory's sessions folder,
// and a move off a lost lease beside the file it left (Backfill): none of them lies in a session's
// directory, and their headers name no seanceSource, so their titles and role claims decide them as
// they decide any agent's own session. A dir that does not exist holds nothing.
func (b Backfill) Files(ctx context.Context, dir string) error {
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == dir {
				return filepath.SkipDir
			}
			b.skip(path, fmt.Sprintf("it could not be listed: %v", err))
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			return nil
		}
		parent := enclosingSession(path)
		switch info, err := os.Stat(parent); {
		case err == nil && info.Mode().IsRegular():
			b.skip(path, subagentSession(parent))
			return nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			b.skip(path, fmt.Sprintf("whether it is a subagent's session could not be checked: %v", err))
			return nil
		}
		head, err := ompsessions.DescribeFile(path, false)
		if err != nil {
			b.skip(path, fmt.Sprintf("it could not be read: %v", err))
			return nil
		}
		role, issue, why := b.qualify(head)
		if why != "" {
			b.skip(path, why)
			return nil
		}
		switch source, err := fileSeanceSource(path); {
		case err != nil:
			b.skip(path, fmt.Sprintf("it could not be read: %v", err))
			return nil
		case source != "":
			b.skip(path, seanceConsult(source))
			return nil
		}
		whole, err := ompsessions.DescribeFile(path, true)
		if err != nil {
			b.skip(path, fmt.Sprintf("it could not be read: %v", err))
			return nil
		}
		return b.recordOMP(ctx, path, whole, role, issue)
	})
	if err != nil {
		return fmt.Errorf("backfill the Oh My Pi sessions under %s: %w", dir, err)
	}
	return nil
}

// enclosingSession is the session file in whose directory a session at path lies, if that file
// exists: path's directory plus `.jsonl`, Oh My Pi's layout for a subagent's session (Backfill).
func enclosingSession(path string) string { return filepath.Dir(path) + ".jsonl" }

// subagentSession is why a session lying in the directory of the session parent is skipped.
func subagentSession(parent string) string {
	return "it is a subagent's session: it lies in the directory of the session " + parent
}

// seanceConsult is why a session whose header names the seance source source is skipped.
func seanceConsult(source string) string {
	return "it is a subagent's session: its header names the seance source " + source
}

// headerBytes bounds what seanceSource reads of a session for its header, which is far smaller:
// Oh My Pi's title slot is 256 bytes and its header one short record.
const headerBytes = 1 << 20

// fileSeanceSource is the seanceSource of the header of the session file at path (seanceSource).
func fileSeanceSource(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return seanceSource(file)
}

// seanceSource is the seanceSource an Oh My Pi session's header names: the path of the session it
// is a seance consult of, which Oh My Pi's forkFrom sets only on a seance fork (Backfill). It reads
// r's lines, headerBytes of r at most, and passes over each blank line, each line that is not JSON
// and each title slot (a record of type title, which Oh My Pi may keep before the header). The
// first other line decides: a session header answers its seanceSource ("" when it names none), and
// any other record "". It answers "" too when r ends, or the bound cuts r's line short, before
// such a line; its error is r's.
func seanceSource(r io.Reader) (string, error) {
	limited := &io.LimitedReader{R: r, N: headerBytes}
	lines := bufio.NewReader(limited)
	for {
		line, err := lines.ReadBytes('\n')
		ended := errors.Is(err, io.EOF)
		switch {
		case err != nil && !ended:
			return "", err
		case ended && limited.N == 0:
			// The bound cut r short, so its last line is no whole record.
			return "", nil
		}
		var record struct {
			Type         string `json:"type"`
			SeanceSource string `json:"seanceSource"`
		}
		var syntax *json.SyntaxError
		switch err := json.Unmarshal(line, &record); {
		case errors.As(err, &syntax), err == nil && record.Type == "title":
			// A blank line, a line that is not JSON, or the title slot: the header is further on.
		case err == nil && record.Type == "session":
			return record.SeanceSource, nil
		default:
			return "", nil
		}
		if ended {
			return "", nil
		}
	}
}

// qualify is what an Oh My Pi session's title and header say before its role claim is read: the
// role and issue its title names, or why it is skipped.
func (b Backfill) qualify(d ompsessions.Description) (role claim.Role, issue, why string) {
	role, issue, why = parseTitle(d.Title)
	switch {
	case why != "":
	case d.ID == "":
		why = "it has no session header naming its id"
	}
	return role, issue, why
}

// recordOMP records the qualified Oh My Pi session at path, whose whole content d describes, once
// its role claim names an agent of the role and issue its title names, on this project.
func (b Backfill) recordOMP(ctx context.Context, path string, d ompsessions.Description, role claim.Role, issue string) error {
	if !agentTokenOfRole(claim.Token(d.RoleClaim), b.Project, issue, role) {
		claimed := "no role"
		if d.RoleClaim != "" {
			claimed = d.RoleClaim
		}
		b.skip(path, fmt.Sprintf("its envoy-role-claim %s names no agent of role %s on project %s and issue %s", claimed, role, b.Project, issue))
		return nil
	}
	started, err := time.Parse(time.RFC3339Nano, d.Timestamp)
	if err != nil {
		b.skip(path, fmt.Sprintf("its header's timestamp %q is not a time", d.Timestamp))
		return nil
	}
	return b.record(ctx, store.AgentConversation{
		Session: d.ID, Project: b.Project, Issue: issue, Role: role, Token: claim.Token(d.RoleClaim),
		Harness: runtime.BackendOmp, Location: path, StartedAt: started,
	})
}

func (b Backfill) record(ctx context.Context, c store.AgentConversation) error {
	c.StartedAt, c.RecordedAt = c.StartedAt.UTC(), b.Now().UTC()
	recorded, err := b.Store.ScanConversation(ctx, c)
	if err != nil {
		return err
	}
	if recorded {
		b.Log.Info("legion daemon recorded a conversation found by its title", "session", c.Session, "claim", c.Token, "path", c.Location)
	}
	return nil
}

func (b Backfill) skip(path, why string) {
	b.Log.Info("legion daemon's conversation backfill skipped a session: "+why, "path", path)
}

// parseTitle is the issue role and issue a Legion agent's title names (Title), or why the title
// names none: an untitled session, a title of no Legion agent, and the controller's own.
func parseTitle(title string) (role claim.Role, issue, why string) {
	if title == "" {
		return "", "", "it has no title"
	}
	rest, legion := strings.CutPrefix(title, "Legion ")
	named, key, cut := strings.Cut(rest, " · ")
	switch {
	case legion && cut && claim.Role(named) == claim.RoleController:
		return "", "", fmt.Sprintf("it is a controller's session (title %q)", title)
	case !legion || !cut || !claim.IsRole(claim.Role(named)) || !claim.IsIssueKey(key):
		return "", "", fmt.Sprintf("its title %q names no Legion role and issue", title)
	}
	return claim.Role(named), key, ""
}
