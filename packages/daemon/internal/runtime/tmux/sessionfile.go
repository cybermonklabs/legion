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

// A sessions directory a search looks in is a paneuser.SearchedDir: its path, and how a refusal
// that found nothing names it (searchedIn) — what stands before the path, thePanesOwnSessions,
// empty for the directory of a recorded path, which a refusal names by that path. It is the
// protocol's own type because under a pane user the search runs in a helper as that user
// (FindSession), which answers in these words the daemon's refusal then reads.
const (
	// thePanesOwnSessions is the directory the pane's harness keeps its sessions in, where this
	// launch would start one, and theOlderSessions the sessions directory under
	// `<state_dir>/home/.local/share/omp` (legacySessionsDir).
	thePanesOwnSessions = "the pane's sessions directory"
	theOlderSessions    = "the sessions directory under <state_dir>/home/.local/share/omp"
)

// sessionFileOf is the file a resume continues the claim's recorded session from, and the
// sessions directories it searched for it: the recorded path itself when it is there, and otherwise
// the same session found by its file name in a working directory's folder, first of the recorded
// path's own sessions directory, then of each of launch, the directories the launch searches
// (resumeDirs.searched: the pane's own, where the pane's harness keeps its sessions, and the one
// under `<state_dir>/home/.local/share/omp`, legacySessionsDir); nil is none. A directory of
// launch that is the recorded path's own is searched once. Oh My Pi keeps a
// session as `<sessions>/<folder named for the working directory>/<timestamp>_<session id>.jsonl`
// (Claude Code as `<projects>/<folder>/<session id>.jsonl`), so a session carried onto this host
// from where it was recorded — a pod, whose path names the image's home and profile — sits in a
// folder of the pane's own sessions directory, named for the pod's working directory or the
// pane's: each search looks one level below a sessions directory for a file of the recorded name,
// or, for Oh My Pi's name, of any timestamp with the recorded session id. Of several in one
// directory, the one written last is taken. Every directory and name is matched as written
// (newestOneFolderDown). found is "" when no directory holds the session. skipped is the recorded
// path where this user may not even stat it, every folder of a searched sessions directory that
// the search could not read, and every matching file in one that it could not check, each with
// why, in the order met (newestOneFolderDown): the search runs as the user Oh My Pi runs as, so
// what that user cannot read holds no session Oh My Pi could resume, and is skipped as holding
// none. err is a failure to look, never the session's absence: a recorded path that cannot be
// checked for any other reason, or a searched sessions directory itself that cannot be read;
// skipped then holds what the directories searched before it skipped.
//
// With dirsOnly launch is the whole search (paneuser.FindSessionRequest.DirsOnly): neither the
// recorded path nor its own sessions directory is read. The daemon sets it for a recorded path
// standing under none of the directories the pane keeps its own data in, which it recorded
// before the deployment named a pane user: that path's own sessions directory is then one of
// this daemon's, which the pane user may not read, and the daemon has already judged the file
// itself — carried where its rule allows it and refused where it does not
// (theDaemonsOwnPaneSession), which no search of this user's then resumes by another road.
func sessionFileOf(recorded string, dirsOnly bool, launch []paneuser.SearchedDir) (found string, searched []paneuser.SearchedDir, skipped []string, err error) {
	own := ""
	if !dirsOnly {
		switch _, err := os.Stat(recorded); {
		case err == nil:
			return recorded, nil, nil, nil
		case errors.Is(err, os.ErrPermission):
			// A recorded path this user may not even stat holds no session this user's Oh My Pi
			// could resume, so the search goes on through the folders rather than fail every launch
			// of the claim: a file neither the daemon nor the pane user reads is one the search
			// passes over, and the launch names it in the warning of what it skipped.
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

// legacySessionsDir is the Oh My Pi sessions directory under `<state_dir>/home/.local/share/omp`:
// ompdirs.SessionsDir over env — the pane environment of this launch, or under a pane user the
// daemon's own (sessionsOfTheDaemonsOwnPanes) — with XDG_DATA_HOME at
// `<state_dir>/home/.local/share`, which is where every pane of this daemon's kept its sessions
// while the runtime set XDG_DATA_HOME itself. It is the pane's own sessions directory wherever
// that data root holds no profile, and a launch searches it after the pane's own (resumeDirsOf),
// so a claim whose session stands there still resumes. Delete it, and the search that reads it,
// once no claim records a session there.
func legacySessionsDir(env map[string]string, stateDir, workDir string) (string, error) {
	legacy := maps.Clone(env)
	legacy["XDG_DATA_HOME"] = filepath.Join(stateDir, "home", ".local", "share")
	return ompdirs.SessionsDir(legacy, workDir)
}

// newestSession is the regular file written last among those one folder below sessions named
// exactly name or, for Oh My Pi's `<timestamp>_<session id>.jsonl`, of any name ending in
// `_<session id>.jsonl`, the session id name gives under any timestamp; "" for none. skipped is
// each folder of sessions it could not read and each matching file it could not check, with why,
// and err a failure to read sessions itself (newestOneFolderDown). No character of sessions or
// name is a pattern, and the match by the id is on the end of a file's name: that picks out one
// session because Oh My Pi's session ids, UUIDs, hold no `_`.
func newestSession(sessions, name string) (found string, skipped []string, err error) {
	names := []wantedName{exactly(name)}
	if stem, ok := strings.CutSuffix(name, ".jsonl"); ok {
		if _, id, ok := strings.Cut(stem, "_"); ok && id != "" {
			names = append(names, endingIn("_"+id+".jsonl"))
		}
	}
	return newestOneFolderDown(sessions, names...)
}

// sessionFileByID is the file a resume of a session named by its id alone continues (launch): the
// regular file written last among Oh My Pi's `<timestamp>_<id>.jsonl`, any name ending in
// `_<id>.jsonl`, one folder below one of sessions, the directories the launch searches in that
// order, each of which holds the sessions of every working directory; "" for none. skipped is
// each folder of those directories it could not read and each matching file it could not check,
// with why, and err a failure to read one of the directories itself (newestOneFolderDown), the
// search's one failure to look. No character of a directory or of id is a pattern, and the match
// is on the end of a file's name: that picks out one session because Oh My Pi's session ids,
// UUIDs, hold no `_`. An empty id names no session, so it is searched for nowhere.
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

// wantedName is one file name a search one folder down asks for (newestOneFolderDown), matched
// as written: a file named exactly name (exactly), or, with suffix set, any file whose name ends
// in name (endingIn).
type wantedName struct {
	name   string
	suffix bool
}

// exactly is the file named name and no other.
func exactly(name string) wantedName { return wantedName{name: name} }

// endingIn is every file whose name ends in suffix.
func endingIn(suffix string) wantedName { return wantedName{name: suffix, suffix: true} }

func (w wantedName) matches(file string) bool {
	if w.suffix {
		return strings.HasSuffix(file, w.name)
	}
	return file == w.name
}

// newestOneFolderDown is the regular file written last among those one folder below sessions
// whose name one of names matches, newestSession's and sessionFileByID's one search; "" for none.
// sessions is read as the directory it names, each of its entries as the folder it names, a
// symlinked folder followed, and each file name is matched as written (wantedName), so no
// character of a directory, a name or an id is a pattern. A sessions directory that does not
// exist holds none; a failure to read sessions itself for any other reason is err, the search's
// one failure to look: it read nothing, so it can say nothing of the session. An entry of it that
// is neither a folder nor a symlink — a file, a socket, a named pipe — is skipped by its type and
// never opened, so whether the daemon may open it never matters; a symlink to a file or to
// nothing, and an entry gone by the time it is read, are skipped too. A matching name that leads
// to no file by the time it is checked (gone, or a symlink through a file), or to one that is not
// a regular file, is skipped. A folder that cannot be read for any other reason, and a matching
// file that cannot be checked for any other — one in a folder that can be listed but not entered
// — are skipped as well, and each is listed in skipped, in the order met, as `<path>: <why>`
// (skippedFor), so the launch can name what its search passed over: the search runs as the user
// Oh My Pi runs as, so a folder or file that user cannot read holds no session Oh My Pi could
// resume. Nothing skipped by its type, gone, or not a regular file is listed: none of those is a
// failure to read. Of several written at the same time, the first matched is taken: the files the
// first of names matches, then those only the next matches, and so on, each name's files in the
// order of their folders' names and then of their own.
func newestOneFolderDown(sessions string, names ...wantedName) (newest string, skipped []string, err error) {
	folders, err := os.ReadDir(sessions)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	} else if err != nil {
		return "", nil, err
	}
	// matched holds, for each of names, the files it is the first of names to match.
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

// skippedFor is how a search's skipped list (newestOneFolderDown) names path, a folder it could
// not read or a matching file it could not check, and err, why: `<path>: <why>`, without the path
// that os.ReadDir's and os.Stat's errors (os.PathError) repeat.
func skippedFor(path string, err error) string {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && pathErr.Path == path {
		err = pathErr.Err
	}
	return path + ": " + err.Error()
}

// searchedIn is the sessions directories a search for a session found nothing in (sessionFileOf,
// sessionFileByID), as a refusal names them: each as the search names it (paneuser.SearchedDir),
// with the `of` the refusal's `no folder …` reads with, joined as a refusal names directories
// (claim.NamedDirs). Under a pane user they are what that user's helper answered it searched, as
// many and as long as it chose, so the words are cut as every error a helper answers is
// (paneuser.CutText).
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

// resumeDirs are the sessions directories a resume reads, resolved together before any of them
// is read (resumeDirsOf) and handed to each step that reads them, so the search, the carry and
// the warnings of one resume read one list.
type resumeDirs struct {
	// searched is where the search for the session looks, in the order it looks (sessionFileOf,
	// sessionFileByID): pane, then older where that is not "".
	searched []paneuser.SearchedDir
	// pane is the pane's own sessions directory (Launcher.SessionsDir over the environment the
	// pane is given), where its harness keeps its sessions and a carried session lands.
	pane string
	// older is the sessions directory under `<state_dir>/home/.local/share/omp`
	// (legacySessionsDir) where the search reads it: "" where it is the pane's own, for a harness
	// other than Oh My Pi, whose sessions stand under the state directory whatever a pane's
	// XDG_DATA_HOME is, and under a pane user, whose search reads no directory of this daemon's.
	older string
	// daemons is where this daemon's own panes kept their Oh My Pi sessions while they ran as
	// its own user (sessionsOfTheDaemonsOwnPanes), which the daemon reads itself, before the
	// search: empty without a pane user, where the one user there is searches every directory
	// itself, and for a harness other than Oh My Pi.
	daemons []paneuser.SearchedDir
}

// resumeDirsOf resolves the sessions directories a resume of spec reads (resumeDirs), for its
// pane working in workDir and running launcher's harness. Every one of them is resolved before
// any of them is read, whether or not the resume then reads it, so no step of the resume depends
// on another having resolved them first. A directory it cannot resolve is the resume's error,
// which wraps no runtime.ErrSessionFileMissing: what that directory holds is not known, so the
// claim keeps its session and the launch is tried again.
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

// resumedSession is the file a resume of spec continues, its pane working in workDir and running
// launcher's harness (launch): the session is found by the file the claim recorded
// (resumeByRecordedFile) or, for a claim that recorded no file of it, by its id alone
// (resumeByID), over the sessions directories the resume reads, which are resolved before either
// reads them (resumeDirsOf). A session found in no folder searched wraps
// runtime.ErrSessionFileMissing, naming what was searched for and where: the caller starts a
// fresh agent in its place, charged nothing and reported (supervise's start). A search that
// fails — a sessions directory that cannot be resolved, a recorded path that cannot be checked,
// or a searched sessions directory itself that cannot be read — wraps none: what it could not
// read may hold the session, so the caller keeps the session, charges the launch failure and
// tries again. A folder of a sessions directory that cannot be read, or a matching file in one
// that cannot be checked, is no failure: the search runs as the user Oh My Pi runs as, so what
// that user cannot read holds no session Oh My Pi could resume, and the search skips it as
// holding none (newestOneFolderDown) and names it in one warning (warnSkipped).
//
// With no pane user the daemon's own search reads a recorded path before any sessions directory
// (sessionFileOf), so a recorded file that is there resumes with no directory resolved: the
// directories are resolved only where the daemon finds nothing at the recorded path, and a
// directory that cannot be resolved fails only a resume that searches it.
//
// Under a pane user every search runs as that user, in a helper of its own (searchForSession),
// and reads only the directories the pane keeps its own data in. This daemon's own panes'
// sessions directories (sessionsOfTheDaemonsOwnPanes) are none of that user's, so the daemon
// reads them itself, before that search, and carries a session its own panes left there into
// the pane's own sessions directory (carrySession); only where it carried nothing does the pane
// user search. The carry reads the directories, so under a pane user they are resolved first,
// whatever the claim recorded. A Claude Code claim keeps its sessions in its own Claude Code
// directory, which a launch before the deployment named a pane user left owner-only and the
// daemon's, so the daemon gives that user what it left there before the search reads it
// (shareClaudeSessions); a directory it cannot give is the resume's error, which wraps no
// runtime.ErrSessionFileMissing.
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

// resumeByRecordedFile is the file a resume of the session file spec records
// (ResumeSessionFile) continues: that file where it is, or the same session found by its name in
// another folder of the recorded path's own sessions directory or of one of the launch's
// directories (sessionFileOf), which the pane resumes where it is and the launch warns of, naming
// the directory where that is the one under `<state_dir>/home/.local/share/omp` (warnOlder).
// With no pane user an existing recorded file resumes before any sessions directory is resolved;
// under a pane user the directories are resolved first so a file recorded before the deployment
// named a pane user — one standing under none of the directories the pane keeps its own data in
// (recordedBeforeThePaneUser, supervise's checkSessionNames) — can be carried over by the daemon
// itself before any search (carrySession).
// The pane user's search that follows a carry that carried nothing is held to the pane's own
// directories (DirsOnly), where a copy an earlier launch carried stands. The daemon searches none
// of its own directories by the claim's id for it: a file it does not carry is a session found
// nowhere, and the claim starts a fresh agent.
func (r *Runtime) resumeByRecordedFile(ctx context.Context, spec runtime.SpawnSpec, launcher Launcher, workDir string) (string, error) {
	backend := runtime.Of(spec.Backend)
	harness := runtime.Backends[backend].Name
	recorded := spec.ResumeSessionFile
	resumed := func(found string) (string, error) {
		r.log.Info("tmux runtime: resuming a recorded session", append([]any{"log_message", "tmux runtime: resuming a recorded " + harness + " session", "claim", spec.Claim, "backend", backend}, paneuser.CutAttrs("session", found)...)...)
		return found, nil
	}
	if r.pane == nil {
		// A recorded path that is not there, or that cannot be checked, is sessionFileOf's to
		// judge, over the directories resolved below.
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

// resumeByID is the file a resume of the session spec names by its id alone (ResumeSession)
// continues: the newest file of that id one folder below one of dirs (sessionFileByID), which
// the pane resumes where it is and the launch warns of where that is the directory under
// `<state_dir>/home/.local/share/omp` (warnOlder). A claim that records an id and no file
// recorded it before the deployment named a pane user, which refuses a registration naming no
// file: so under a pane user the daemon first looks for the file of that id, as itself, in its
// own panes' sessions directories, and carries what it finds there (carrySession), so such a
// claim still resumes once the deployment names a pane user; only where it carried nothing does
// the pane user search its own.
// Without a pane user there are no such directories: the one user there is searches every
// directory itself.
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
	r.log.Info("tmux runtime: resuming a session the claim recorded no file of, from the file found by its id",
		append([]any{"log_message", "tmux runtime: resuming a " + harness + " session the claim recorded no file of, from the file found by its id", "claim", spec.Claim, "backend", backend}, paneuser.CutAttrs("session", id, "sessionFile", found)...)...)
	return found, nil
}

// warnSkipped warns once, naming spec's claim, of every folder and file the search for its
// session skipped as unreadable, each with why (newestOneFolderDown), and says nothing where it
// skipped none. Under a pane user the list is what that user's helper answered, as long and as
// many as it chose, so the warning carries it as every such list is carried (paneuser.CutList):
// the first paneuser.EntriesLogged entries, each cut to paneuser.LineKept, the count of the rest
// and the bytes cut.
func (r *Runtime) warnSkipped(spec runtime.SpawnSpec, skipped []string) {
	if len(skipped) == 0 {
		return
	}
	r.log.Warn("tmux runtime: the session search skipped what it could not read",
		append([]any{"claim", spec.Claim, "backend", runtime.Of(spec.Backend)}, paneuser.CutList("skipped", skipped)...)...)
}

// warnOlder warns of found, the file a resume of spec found, where it sits in dirs.older, the
// sessions directory under `<state_dir>/home/.local/share/omp`, and says whether it did: every
// file a search answers is one folder below the directory it was found in (newestOneFolderDown).
// The pane resumes the session where it is, so the warning is how an operator learns which
// claims still hold a session there, and which directory to empty before legacySessionsDir
// goes. A carried copy stands in the pane's own directory, so it is never warned of here.
func (r *Runtime) warnOlder(spec runtime.SpawnSpec, dirs resumeDirs, found string) bool {
	if dirs.older == "" || filepath.Dir(filepath.Dir(found)) != dirs.older {
		return false
	}
	r.log.Warn("tmux runtime: the session is in the sessions directory under <state_dir>/home/.local/share/omp; resuming it there",
		append([]any{"claim", spec.Claim, "backend", runtime.Of(spec.Backend), "directory", dirs.older}, paneuser.CutAttrs("session", found)...)...)
	return true
}

// findSession is the search a launch makes for the session wanted names, over the sessions
// directories it names (Dirs): of the path the claim recorded (sessionFileOf, held to those
// directories where DirsOnly says that path's own is none of this user's) or, for a claim that
// recorded no path of it, of its id alone (sessionFileByID). Exactly one of Recorded and ID
// names a session.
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

// searchForSession is one search of a launch's for the session wanted names, over the sessions
// directories it names (Dirs), made as the user whose harness keeps the sessions: in this process
// where the deployment names no pane user, and, where it names one, as that user in
// `legion worker-shim host find-session`, whose answer the launch reads as it reads its own
// search's. What that user cannot read holds no session its Oh My Pi could resume, which is why
// the search is that user's to make and not this daemon's. A launch's context has no deadline of
// its own, so the switch holds the helper to the find-session op's bound (paneuser.Bounds), and
// ends a helper that does not stop at it. The helper's failure to look is its own words, cut
// (paneuser.HostOne), and still names where it looked and what it skipped; a failure of the run
// itself (any error but a paneuser.AnsweredError) names neither, whatever line the helper wrote
// before it.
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

// carriedPart is how much of a carried session the daemon reads and sends at a time. A session
// is a transcript, which grows with everything its agent read, so it travels part by part rather
// than whole: neither end holds more of it than this.
const carriedPart = 1 << 18

// carrySession carries the session at source — a file of this daemon's own panes, which the
// pane user cannot read — into the folder of the pane's own sessions directory (dirs.pane) it
// was recorded in, as the pane user, warns once naming both paths, and answers the copy's path.
// source is the path spec's claim recorded, or the file a search by the recorded id found in
// dirs.daemons (resumeByID), and id the session id the claim recorded beside it. The copy's path
// is what the helper answered, so the warning cuts it to paneuser.LineKept, as it cuts source.
//
// The launch carries before that user searches, and searches only where it carried nothing: the
// directories it carries from are this daemon's, and a search of them as the pane user is a
// failure to look, which would fail every launch of the claim rather than find the session.
//
// It is "" and no error where there is nothing to carry: a file that is not one of this daemon's
// own panes' sessions (theDaemonsOwnPaneSession) is never opened and never handed to the pane
// user, and one that is not there, that this daemon may not read or that is no safe file to carry
// is nothing to carry either. A carry that was begun and failed is the launch's error, and so is
// an open or a stat that failed for a reason of the host's own — too many open files, an
// input/output error: the session may be there, so a launch that reported it missing would have
// its claim forget a session this host still holds.
//
// The daemon reads the file and the helper writes it: the bytes travel on the helper's own
// input, which is the one pipe between them, part by part as the helper asks for them.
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

// theDaemonsOwnPaneSession opens the one file a carry may read, the session of id this daemon's
// own panes left behind at source, and answers it with what the open descriptor says of it; it
// is nil for every other path, which is then no session to carry and is never opened, and for a
// path whose open says there is none to carry (nothingToCarry). An open or a stat that failed for
// any other reason is its error. The session a claim records is the path its agent registered,
// and under a pane user that agent is the pane user, so a path a carry opens on the claim's word
// alone is any file of the daemon's that a pane named — its legion.yaml, its ~/.pgpass, its NATS
// seed — handed to the pane user.
// Each of the following holds of the file this daemon opens, checked before the open or read off
// the descriptor the open answered, so no name a pane can swap stands between a check and the
// read:
//
//   - the claim recorded a session id (spec.ResumeSessionID, else the id a resume by the id
//     alone names) and source is a file of that session, named as Oh My Pi names one,
//     `<timestamp>_<id>.jsonl`, which is the name the search matches by (endingIn);
//   - source stands one folder below one of mine, the sessions directories the runtime gave
//     this daemon's own panes while they ran as the daemon's user (sessionsOfTheDaemonsOwnPanes),
//     which the pane user cannot write;
//   - no element of the path is a symlink (paneuser.OpenRegularNoFollow), and the file the open
//     answered is a regular file owned by this daemon's own user;
//   - that file has one link, so source is its one name: a second name of a file of the
//     daemon's, which a host with fs.protected_hardlinks=0 lets any user make in a directory it
//     writes, is a regular file the daemon owns as well, and only its count of links tells it
//     from a session.
//
// A file of a claim that recorded a session the pane user's own harness kept is none of this
// and needs no carry: it already stands in that user's own sessions directory, where that
// user's search finds it (searchForSession).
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

// nothingToCarry is whether err, the failure of a carry's open of a session
// (paneuser.OpenRegularNoFollow), says there is no session there to carry: a path that is not
// there, one this daemon may not read, one whose name is too long to be any file, or one the open
// refuses for what stands there — a symlink, a socket, anything but a regular file, an element
// that is no directory — which the open words itself rather than answer an *os.PathError for, or
// answers one of with ENOTDIR or ELOOP. None of these changes when the launch is tried again. Any
// other failure — too many open files, an input/output error — is the host's, and says nothing of
// whether the session is there.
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
			// The helper waits for an answer to every question it asks, so a session this
			// daemon stopped being able to read is answered with why before the act is broken
			// off.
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

// sessionsOfTheDaemonsOwnPanes is where this daemon's own panes kept their Oh My Pi sessions
// while the deployment named no pane user, for token's launch in workDir: the sessions directory
// under `<state_dir>/home/.local/share/omp` (legacySessionsDir), where they kept them while the
// runtime set XDG_DATA_HOME itself, and its own user's Oh My Pi sessions directory, where they
// kept them once it no longer did. A launch under a pane user reads them itself, before that
// user searches anything (resumeDirsOf): it searches them for the file of a session a claim
// records only the id of (resumeByID), and it carries a file from them and from nowhere else
// (theDaemonsOwnPaneSession). Neither is among the directories the pane user's own search is
// given: that user may not read them.
//
// What makes a file standing in one a session of this daemon's own panes, and not a path a pane
// named, is that the pane user writes neither, so both are made from the daemon's own
// environment alone (Options.Environ), never from the operator's pane variables
// (Options.PaneEnv), which are the pane user's — an XDG_DATA_HOME set there names that user's
// own data — and either that stands under a directory the pane keeps its own data in
// (PaneDataDirs, runtime.UnderPaneData) is dropped, whatever environment named it. A directory of
// the pane user's own is one a pane may put any name in, a hard link to a file of the daemon's
// among them, and may make unreadable to the daemon, which would fail every launch whose search
// read it; the pane user's own search reads it instead.
func (r *Runtime) sessionsOfTheDaemonsOwnPanes(token claim.Token, workDir string) ([]paneuser.SearchedDir, error) {
	// The daemon's own environment less the names Legion owns, in a map of its own: its HOME
	// and XDG base directories are the ones a pane of this deployment had while it ran as this
	// daemon's own user.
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

// recordedBeforeThePaneUser is whether recorded, the session file a claim records, stands under
// none of the directories its pane keeps its own data in (PaneDataDirs, runtime.UnderPaneData),
// which under a pane user means the claim recorded it before the deployment named that user: a
// registration under one names only the pane's own data (supervise's checkSessionNames). It is
// false for a deployment that names no pane user, which names no such directories and whose
// claims record a session file wherever the one user there is kept it.
//
// Such a file is the launch's to carry, and its own sessions directory one the pane user may
// not read, so the launch carries it before that user searches and holds that search to the
// pane's own directories (launch).
func (r *Runtime) recordedBeforeThePaneUser(token claim.Token, backend runtime.Backend, recorded string) bool {
	dirs := r.PaneDataDirs(token, backend)
	return len(dirs) > 0 && !runtime.UnderPaneData(recorded, dirs)
}

// paneEnvironment is the environment this deployment's panes are given, as a launch builds it:
// the pane environment this runtime computed at boot (PaneUserEnvironment) with the operator's
// own pane variables over it (Options.PaneEnv), in a map of its own that the caller may keep.
func (r *Runtime) paneEnvironment() map[string]string {
	env := maps.Clone(r.paneEnv)
	maps.Copy(env, r.operatorEnv)
	return env
}
