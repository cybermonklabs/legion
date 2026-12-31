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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type Backfill struct {
	Project string
	Store   Store
	Now     func() time.Time
	Log     *slog.Logger
}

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
	if err != nil {
		return err
	}
	if !found {
		return b.unread(ctx, session.Path, nil)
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
	source, _ := seanceSource(bytes.NewReader(content))
	if source != "" {
		b.skip(session.Path, seanceConsult(source))
		return nil
	}
	d.RoleClaim = ompsessions.Describe(content).RoleClaim
	return b.recordOMP(ctx, session.Path, d, role, issue)
}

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

func enclosingSession(path string) string { return filepath.Dir(path) + ".jsonl" }

func subagentSession(parent string) string {
	return "it is a subagent's session: it lies in the directory of the session " + parent
}

func seanceConsult(source string) string {
	return "it is a subagent's session: its header names the seance source " + source
}

const headerBytes = 1 << 20

func fileSeanceSource(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return seanceSource(file)
}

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
			return "", nil
		}
		var record struct {
			Type         string `json:"type"`
			SeanceSource string `json:"seanceSource"`
		}
		var syntax *json.SyntaxError
		switch err := json.Unmarshal(line, &record); {
		case errors.As(err, &syntax), err == nil && record.Type == "title":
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

func (b Backfill) qualify(d ompsessions.Description) (role claim.Role, issue, why string) {
	role, issue, why = parseTitle(d.Title)
	switch {
	case why != "":
	case d.ID == "":
		why = "it has no session header naming its id"
	}
	return role, issue, why
}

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
	n, err := b.Store.ScanConversations(ctx, []store.AgentConversation{c})
	if err != nil {
		return err
	}
	if recorded := n == 1; recorded {
		b.Log.Info("legion daemon recorded a conversation found by its title", "session", c.Session, "claim", c.Token, "path", c.Location)
	}
	return nil
}

func (b Backfill) skip(path, why string) {
	b.Log.Info("legion daemon's conversation backfill skipped a session: "+why, "path", path)
}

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
