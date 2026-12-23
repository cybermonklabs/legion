package tmux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	thePanesOwnSessions = "the pane's sessions directory"
	theOlderSessions    = "the sessions directory under <state_dir>/home/.local/share/omp"
)

func sessionFileOf(recorded string, dirsOnly bool, launch []paneuser.SearchedDir) (found string, searched []paneuser.SearchedDir, skipped []string, err error) {
	own := ""
	if !dirsOnly {
		switch _, err := os.Stat(recorded); {
		case err == nil:
			return recorded, nil, nil, nil
		case errors.Is(err, os.ErrPermission):
			skipped = append(skipped, skippedFor(recorded, err))
		case !errors.Is(err, os.ErrNotExist):
			return "", nil, nil, err
		}
		own = filepath.Dir(filepath.Dir(recorded))
		searched = []paneuser.SearchedDir{{Dir: own}}
	}
	for _, sessions := range launch {
		if sessions.Dir != "" && sessions.Dir != own {
			searched = append(searched, sessions)
		}
	}
	name := filepath.Base(recorded)
	for _, sessions := range searched {
		var unread []string
		found, unread, err = newestSession(sessions.Dir, name)
		skipped = append(skipped, unread...)
		if err != nil || found != "" {
			return found, searched, skipped, err
		}
	}
	return "", searched, skipped, nil
}

func legacySessionsDir(env map[string]string, stateDir, workDir string) (string, error) {
	legacy := maps.Clone(env)
	legacy["XDG_DATA_HOME"] = filepath.Join(stateDir, "home", ".local", "share")
	return ompdirs.SessionsDir(legacy, workDir)
}

func newestSession(sessions, name string) (found string, skipped []string, err error) {
	names := []wantedName{exactly(name)}
	if stem, ok := strings.CutSuffix(name, ".jsonl"); ok {
		if _, id, ok := strings.Cut(stem, "_"); ok && id != "" {
			names = append(names, endingIn("_"+id+".jsonl"))
		}
	}
	return newestOneFolderDown(sessions, names...)
}

func sessionFileByID(sessions []paneuser.SearchedDir, id string) (found string, skipped []string, err error) {
	if id == "" {
		return "", nil, nil
	}
	for _, dir := range sessions {
		var unread []string
		found, unread, err = newestOneFolderDown(dir.Dir, endingIn("_"+id+".jsonl"))
		skipped = append(skipped, unread...)
		if err != nil || found != "" {
			return found, skipped, err
		}
	}
	return "", skipped, nil
}

type wantedName struct {
	name   string
	suffix bool
}

func exactly(name string) wantedName { return wantedName{name: name} }

func endingIn(suffix string) wantedName { return wantedName{name: suffix, suffix: true} }

func (w wantedName) matches(file string) bool {
	if w.suffix {
		return strings.HasSuffix(file, w.name)
	}
	return file == w.name
}

func newestOneFolderDown(sessions string, names ...wantedName) (newest string, skipped []string, err error) {
	folders, err := os.ReadDir(sessions)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	} else if err != nil {
		return "", nil, err
	}
	matched := make([][]string, len(names))
	for _, folder := range folders {
		if !folder.IsDir() && folder.Type()&os.ModeSymlink == 0 {
			continue
		}
		dir := filepath.Join(sessions, folder.Name())
		files, err := os.ReadDir(dir)
		switch {
		case errors.Is(err, syscall.ENOTDIR), errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			skipped = append(skipped, skippedFor(dir, err))
			continue
		}
		for _, file := range files {
			for i, name := range names {
				if name.matches(file.Name()) {
					matched[i] = append(matched[i], filepath.Join(dir, file.Name()))
					break
				}
			}
		}
	}
	var newestAt time.Time
	for _, candidates := range matched {
		for _, candidate := range candidates {
			info, err := os.Stat(candidate)
			switch {
			case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
				continue
			case err != nil:
				skipped = append(skipped, skippedFor(candidate, err))
				continue
			case !info.Mode().IsRegular():
				continue
			}
			if newest == "" || info.ModTime().After(newestAt) {
				newest, newestAt = candidate, info.ModTime()
			}
		}
	}
	return newest, skipped, nil
}

func skippedFor(path string, err error) string {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && pathErr.Path == path {
		err = pathErr.Err
	}
	return path + ": " + err.Error()
}

func searchedIn(searched []paneuser.SearchedDir) string {
	named := make([]string, len(searched))
	for i, dir := range searched {
		named[i] = "of " + dir.Dir
		if dir.What != "" {
			named[i] = "of " + dir.What + " " + dir.Dir
		}
	}
	return paneuser.CutText(claim.NamedDirs(named))
}

type resumeDirs struct {
	searched []paneuser.SearchedDir
	pane     string
	older    string
	daemons  []paneuser.SearchedDir
}

func (r *Runtime) resumeDirsOf(spec runtime.SpawnSpec, launcher Launcher, workDir string) (resumeDirs, error) {
	backend := runtime.Of(spec.Backend)
	harness := runtime.Backends[backend].Name
	env := r.paneEnvironment()
	pane, err := launcher.SessionsDir(spec, Host{StateDir: r.stateDir, Legion: r.legion}, env, workDir)
	if err != nil {
		return resumeDirs{}, fmt.Errorf("the pane's %s sessions directory: %w", harness, err)
	}
	dirs := resumeDirs{searched: []paneuser.SearchedDir{{Dir: pane, What: thePanesOwnSessions}}, pane: pane}
	if backend != runtime.BackendOmp {
		return dirs, nil
	}
	if r.pane != nil {
		daemons, err := r.sessionsOfTheDaemonsOwnPanes(spec.Claim, workDir)
		if err != nil {
			return resumeDirs{}, err
		}
		dirs.daemons = daemons
		return dirs, nil
	}
	older, err := legacySessionsDir(env, r.stateDir, workDir)
	if err != nil {
		return resumeDirs{}, fmt.Errorf("the %s sessions directory under <state_dir>/home/.local/share/omp: %w", harness, err)
	}
	if older != pane {
		dirs.older = older
		dirs.searched = append(dirs.searched, paneuser.SearchedDir{Dir: older, What: theOlderSessions})
	}
	return dirs, nil
}

func (r *Runtime) resumedSession(ctx context.Context, spec runtime.SpawnSpec, launcher Launcher, workDir string) (string, error) {
	if r.pane != nil && runtime.Of(spec.Backend) == runtime.BackendClaude {
		if err := shareClaudeSessions(r.stateDir, spec.Claim, r.pane.Modes()); err != nil {
			return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
	}
	if spec.ResumeSessionFile != "" {
		return r.resumeByRecordedFile(ctx, spec, launcher, workDir)
	}
	dirs, err := r.resumeDirsOf(spec, launcher, workDir)
	if err != nil {
		return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	return r.resumeByID(ctx, spec, dirs)
}

func (r *Runtime) resumeByRecordedFile(ctx context.Context, spec runtime.SpawnSpec, launcher Launcher, workDir string) (string, error) {
	backend := runtime.Of(spec.Backend)
	harness := runtime.Backends[backend].Name
	recorded := spec.ResumeSessionFile
	resumed := func(found string) (string, error) {
		r.log.Info("tmux runtime: resuming a recorded "+harness+" session", append([]any{"claim", spec.Claim, "backend", backend}, paneuser.CutAttrs("session", found)...)...)
		return found, nil
	}
	if r.pane == nil {
		if _, err := os.Stat(recorded); err == nil {
			return resumed(recorded)
		}
	}
	dirs, err := r.resumeDirsOf(spec, launcher, workDir)
	if err != nil {
		return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	older := r.recordedBeforeThePaneUser(spec.Claim, backend, recorded)
	if older {
		carried, err := r.carrySession(ctx, spec, recorded, spec.ResumeSessionID, dirs)
		if err != nil {
			return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
		if carried != "" {
			return resumed(carried)
		}
	}
	found, searched, skipped, err := r.searchForSession(ctx, paneuser.FindSessionRequest{Recorded: recorded, Dirs: dirs.searched, DirsOnly: older})
	r.warnSkipped(spec, skipped)
	switch {
	case err != nil:
		return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
	case found == "":
		return "", fmt.Errorf("resume %s: %w: no %s session at %s, and no other folder %s holds that session",
			spec.Claim, runtime.ErrSessionFileMissing, harness, recorded, searchedIn(searched))
	case found != recorded && !r.warnOlder(spec, dirs, found):
		r.log.Warn("tmux runtime: the recorded session is in another folder; resuming it there",
			append([]any{"claim", spec.Claim, "backend", backend}, paneuser.CutAttrs("recorded", recorded, "session", found)...)...)
	}
	return resumed(found)
}

func (r *Runtime) resumeByID(ctx context.Context, spec runtime.SpawnSpec, dirs resumeDirs) (string, error) {
	backend := runtime.Of(spec.Backend)
	harness := runtime.Backends[backend].Name
	id := spec.ResumeSession
	left, skipped, err := sessionFileByID(dirs.daemons, id)
	found := ""
	if err == nil && left != "" {
		found, err = r.carrySession(ctx, spec, left, id, dirs)
	}
	var searched []paneuser.SearchedDir
	if err == nil && found == "" {
		var passed []string
		found, searched, passed, err = r.searchForSession(ctx, paneuser.FindSessionRequest{ID: id, Dirs: dirs.searched})
		skipped = append(skipped, passed...)
	}
	r.warnSkipped(spec, skipped)
	switch {
	case err != nil:
		return "", fmt.Errorf("spawn %s: %w", spec.Claim, err)
	case found == "":
		return "", fmt.Errorf("resume %s: %w: no folder %s holds a file of the %s session %s",
			spec.Claim, runtime.ErrSessionFileMissing, searchedIn(searched), harness, id)
	}
	r.warnOlder(spec, dirs, found)
	r.log.Info("tmux runtime: resuming a "+harness+" session the claim recorded no file of, from the file found by its id",
		append([]any{"claim", spec.Claim, "backend", backend}, paneuser.CutAttrs("session", id, "sessionFile", found)...)...)
	return found, nil
}

func (r *Runtime) warnSkipped(spec runtime.SpawnSpec, skipped []string) {
	if len(skipped) == 0 {
		return
	}
	r.log.Warn("tmux runtime: the session search skipped what it could not read",
		append([]any{"claim", spec.Claim, "backend", runtime.Of(spec.Backend)}, paneuser.CutList("skipped", skipped)...)...)
}

func (r *Runtime) warnOlder(spec runtime.SpawnSpec, dirs resumeDirs, found string) bool {
	if dirs.older == "" || filepath.Dir(filepath.Dir(found)) != dirs.older {
		return false
	}
	r.log.Warn("tmux runtime: the session is in the sessions directory under <state_dir>/home/.local/share/omp; resuming it there",
		append([]any{"claim", spec.Claim, "backend", runtime.Of(spec.Backend), "directory", dirs.older}, paneuser.CutAttrs("session", found)...)...)
	return true
}

func findSession(wanted paneuser.FindSessionRequest) (found string, searched []paneuser.SearchedDir, skipped []string, err error) {
	if wanted.Recorded != "" {
		return sessionFileOf(wanted.Recorded, wanted.DirsOnly, wanted.Dirs)
	}
	found, skipped, err = sessionFileByID(wanted.Dirs, wanted.ID)
	return found, wanted.Dirs, skipped, err
}

// FindSession is the find-session op: the search of the request's directories for the session a
// launch resumes, made as the user this process runs as. It is exported for
// `legion worker-shim host find-session` (cmd/legion), which makes it as the pane user, whose
// sessions directories this daemon may ask about and not read; a deployment that names no pane
// user makes the same search in the daemon's own process (Runtime.searchForSession). The
// directories the answer names are the request's and, for a recorded path the request did not
// hold to them (FindSessionRequest.DirsOnly), that path's own, which the search adds itself.
func FindSession(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
	found, searched, skipped, err := findSession(wanted)
	answer := paneuser.FindSessionAnswer{Found: found, Searched: searched, Skipped: skipped}
	if err != nil {
		answer.Error = err.Error()
	}
	return answer
}

// CarrySession is the carry-session op: it writes the session the daemon streams on from, which
// that daemon read as itself, as `<Dir>/<Name>` of the request and with the modification time
// the daemon read of it, and answers the path. It is exported for
// `legion worker-shim host carry-session` (cmd/legion), which makes it as the pane user, the
// owner of the sessions directory the copy lands in.
//
// It never overwrites: the bytes go to a temporary file of the same folder, which is linked into
// place, so a launch that races another, or a folder that already holds the session under that
// name, keeps the file that is there and answers it. A copy is left only whole: a stream that
// failed leaves the temporary file, which is removed, and no file under the session's own name.
func CarrySession(wanted paneuser.CarrySessionRequest, from io.Reader) (string, error) {
	switch {
	case !filepath.IsAbs(wanted.Dir):
		return "", fmt.Errorf("the folder to carry the session into is %q, which is no absolute path", wanted.Dir)
	case wanted.Name == "" || wanted.Name != filepath.Base(wanted.Name) || wanted.Name == "." || wanted.Name == "..":
		return "", fmt.Errorf("the session's name is %q, and a carried session is written under the one name of the file it was recorded as", wanted.Name)
	}
	if err := os.MkdirAll(wanted.Dir, 0o700); err != nil {
		return "", fmt.Errorf("the folder to carry the session into: %w", err)
	}
	written, err := os.CreateTemp(wanted.Dir, "."+wanted.Name+".*")
	if err != nil {
		return "", fmt.Errorf("the carried session's file: %w", err)
	}
	defer func() { _ = os.Remove(written.Name()) }()
	if _, err := io.Copy(written, from); err != nil {
		_ = written.Close()
		return "", fmt.Errorf("write the carried session: %w", err)
	}
	if err := written.Close(); err != nil {
		return "", fmt.Errorf("write the carried session: %w", err)
	}
	if err := os.Chtimes(written.Name(), wanted.Modified, wanted.Modified); err != nil {
		return "", fmt.Errorf("the carried session's modification time: %w", err)
	}
	path := filepath.Join(wanted.Dir, wanted.Name)
	if err := os.Link(written.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("the carried session: %w", err)
	}
	return path, nil
}

func (r *Runtime) searchForSession(ctx context.Context, wanted paneuser.FindSessionRequest) (found string, searched []paneuser.SearchedDir, skipped []string, err error) {
	if r.pane == nil {
		return findSession(wanted)
	}
	answer, err := paneuser.HostOne[paneuser.FindSessionAnswer](ctx, r.pane.Switch(), paneuser.OpFindSession, wanted)
	var failedToLook *paneuser.AnsweredError
	switch {
	case err == nil:
		return answer.Found, answer.Searched, answer.Skipped, nil
	case errors.As(err, &failedToLook):
		return "", answer.Searched, answer.Skipped, err
	}
	return "", nil, nil, err
}

const carriedPart = 1 << 18

func (r *Runtime) carrySession(ctx context.Context, spec runtime.SpawnSpec, source, id string, dirs resumeDirs) (string, error) {
	file, info, err := theDaemonsOwnPaneSession(source, id, dirs.daemons)
	if file == nil || err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	carried, err := SendSession(ctx, r.pane.Switch(), paneuser.CarrySessionRequest{
		Dir:      filepath.Join(dirs.pane, filepath.Base(filepath.Dir(source))),
		Name:     filepath.Base(source),
		Modified: info.ModTime(),
	}, file)
	if err != nil {
		return "", err
	}
	r.log.Warn("tmux runtime: the session stands where the pane user cannot read it; carried into the pane's own sessions directory and resumed there",
		append([]any{"claim", spec.Claim, "backend", runtime.Of(spec.Backend)}, paneuser.CutAttrs("recorded", source, "session", carried)...)...)
	return carried, nil
}

func theDaemonsOwnPaneSession(source, id string, mine []paneuser.SearchedDir) (*os.File, os.FileInfo, error) {
	source = filepath.Clean(source)
	if id == "" || !endingIn("_"+id+".jsonl").matches(filepath.Base(source)) {
		return nil, nil, nil
	}
	folder := filepath.Dir(filepath.Dir(source))
	if !slices.ContainsFunc(mine, func(sessions paneuser.SearchedDir) bool { return sessions.Dir == folder }) {
		return nil, nil, nil
	}
	file, err := paneuser.OpenRegularNoFollow(source)
	switch {
	case err != nil && nothingToCarry(err):
		return nil, nil, nil
	case err != nil:
		return nil, nil, fmt.Errorf("open the session to carry it: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("read the session to carry it: %w", err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) || stat.Nlink != 1 {
		_ = file.Close()
		return nil, nil, nil
	}
	return file, info, nil
}

func nothingToCarry(err error) bool {
	var failed *os.PathError
	if !errors.As(err, &failed) {
		return true
	}
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENAMETOOLONG)
}

// SendSession is the daemon's end of the carry-session op: it sends the request through host,
// answers each question for the next part of the session with what it reads of from, and
// answers the path the helper wrote. The bytes travel on the helper's own input, which is the
// one pipe between the two users, and neither end holds more of the session than one part.
//
// It is exported because the round trip of this protocol against a real helper is cmd/legion's
// test, which drives this end of it (TestTheRealSwitchRoundTripsEachOpWithTheHost), as
// internal/daemon's PaneAct is. The switch holds the helper to the carry-session op's bound
// (paneuser.Bounds), as it holds every helper to its op's. The helper's error, and the kind of a
// line it wrote out of its order, are the pane user's to write, and are cut (paneuser.CutError).
func SendSession(ctx context.Context, host paneuser.Switch, wanted paneuser.CarrySessionRequest, from io.Reader) (string, error) {
	replies := &paneuser.Replies{}
	part := make([]byte, carriedPart)
	var answer paneuser.ActLine
	answered := false
	err := host.Host(paneuser.WithReplies(ctx, replies), paneuser.OpCarrySession, wanted, func(line []byte) error {
		var said paneuser.ActLine
		if err := json.Unmarshal(line, &said); err != nil {
			return fmt.Errorf("read what the carry-session helper wrote: %w", err)
		}
		switch said.Kind {
		case paneuser.LineBytes:
			read, err := io.ReadFull(from, part)
			if last := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF); last || err == nil {
				return replies.Send(paneuser.ActReply{Kind: paneuser.LineBytes, Bytes: part[:read], Last: last})
			}
			_ = replies.Send(paneuser.ActReply{Kind: paneuser.LineBytes, Error: err.Error()})
			return fmt.Errorf("read the session to carry it: %w", err)
		case paneuser.LineDone:
			answer, answered = said, true
			return nil
		}
		return fmt.Errorf("the carry-session helper wrote a %s line, and a carry asks for the session's bytes and answers the path it wrote", paneuser.CutText(said.Kind))
	})
	switch {
	case err != nil:
		return "", err
	case !answered:
		return "", errors.New("the carry-session helper ended before it answered")
	case answer.Error != "":
		return "", paneuser.CutError(answer.Error)
	case answer.Path == "":
		return "", errors.New("the carry-session helper answered no path for the session it carried")
	}
	return answer.Path, nil
}

func (r *Runtime) sessionsOfTheDaemonsOwnPanes(token claim.Token, workDir string) ([]paneuser.SearchedDir, error) {
	daemons := PaneEnvironment(r.ownEnviron, r.stateDir)
	older, err := legacySessionsDir(daemons, r.stateDir, workDir)
	if err != nil {
		return nil, fmt.Errorf("the Oh My Pi sessions directory under <state_dir>/home/.local/share/omp: %w", err)
	}
	own, err := ompdirs.SessionsDir(daemons, workDir)
	if err != nil {
		return nil, fmt.Errorf("this daemon's own user's Oh My Pi sessions directory: %w", err)
	}
	panes := r.PaneDataDirs(token, runtime.BackendOmp)
	var mine []paneuser.SearchedDir
	if !runtime.UnderPaneData(older, panes) {
		mine = append(mine, paneuser.SearchedDir{Dir: older, What: theOlderSessions})
	}
	if own != older && !runtime.UnderPaneData(own, panes) {
		mine = append(mine, paneuser.SearchedDir{Dir: own, What: "this daemon's own user's sessions directory"})
	}
	return mine, nil
}

// PaneDataDirs is runtime.PaneDataDirsNamer: the directories under which a pane of this
// deployment, running token's claim on backend, keeps the data of its own harness, and nothing
// for a deployment whose panes run as the daemon's own user (Options.PaneUser), where a claim
// may record a session file anywhere that user keeps its sessions.
//
// Under a pane user they are that user's HOME and, where the pane is given one, its
// XDG_DATA_HOME — the pane environment's, which the operator's own pane variables may set
// (Options.PaneEnv) and which PaneUserEnvironment otherwise leaves unset, so the pane's Oh My Pi
// keeps its sessions under that HOME. For a Claude Code claim they also hold that claim's own
// Claude Code directory, `<state_dir>/claude/<claim>` (ClaudeConfigDir), which is the
// CLAUDE_CONFIG_DIR its pane is given and where its transcripts stand whatever user the pane
// runs as; no other claim's is among them.
//
// The supervisor refuses a registration whose session file stands under none of them
// (checkSessionNames, claim.SessionFileOutsideThePanesData), and the launch reads them for the
// same rule: a recorded file under none of them was recorded before the deployment named a pane
// user, which is the file a launch carries (launch).
func (r *Runtime) PaneDataDirs(token claim.Token, backend runtime.Backend) []string {
	if r.pane == nil {
		return nil
	}
	env := r.paneEnvironment()
	dirs := []string{env["HOME"]}
	if data := env["XDG_DATA_HOME"]; data != "" {
		dirs = append(dirs, data)
	}
	if runtime.Of(backend) == runtime.BackendClaude {
		dirs = append(dirs, ClaudeConfigDir(r.stateDir, token))
	}
	return dirs
}

func (r *Runtime) recordedBeforeThePaneUser(token claim.Token, backend runtime.Backend, recorded string) bool {
	dirs := r.PaneDataDirs(token, backend)
	return len(dirs) > 0 && !runtime.UnderPaneData(recorded, dirs)
}

func (r *Runtime) paneEnvironment() map[string]string {
	env := maps.Clone(r.paneEnv)
	maps.Copy(env, r.operatorEnv)
	return env
}
