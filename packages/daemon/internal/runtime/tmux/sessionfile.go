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
	// launch would start one, and theOlderSessions the one this daemon's panes used before this
	// release (legacySessionsDir).
	thePanesOwnSessions = "the pane's sessions directory"
	theOlderSessions    = "the sessions directory this daemon's panes used before this release"
)

// sessionFileOf is the file a resume continues the claim's recorded session from, and the
// sessions directories it searched for it: the recorded path itself when it is there, and otherwise
// the same session found by its file name in a working directory's folder, first of the recorded
// path's own sessions directory, then of each the launch searches (launchSessions: the pane's own,
// where the pane's harness keeps its sessions, and the one this daemon's panes used before this
// release, legacySessionsDir), resolved only when the recorded path is not there; nil is none. A
// directory of the launch that is the recorded path's own is searched once. Oh My Pi keeps a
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
// checked for any other reason, a sessions directory of the launch that cannot be resolved, or a
// searched sessions directory itself that cannot be read; skipped then holds what the directories
// searched before it skipped.
//
// With dirsOnly the launch's directories are the whole search
// (paneuser.FindSessionRequest.DirsOnly): neither the recorded path nor its own sessions
// directory is read. The daemon sets it for a recorded path standing under none of the
// directories the pane keeps its own data in, which it recorded before the deployment named a
// pane user: that path's own sessions directory is then one of this daemon's, which the pane
// user may not read, and the daemon has already judged the file itself — carried where its rule
// allows it and refused where it does not (theDaemonsOwnPaneSession), which no search of this
// user's then resumes by another road (D16).
func sessionFileOf(recorded string, dirsOnly bool, launchSessions func() ([]paneuser.SearchedDir, error)) (found string, searched []paneuser.SearchedDir, skipped []string, err error) {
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
	if launchSessions != nil {
		launch, err := launchSessions()
		if err != nil {
			return "", nil, nil, err
		}
		for _, sessions := range launch {
			if sessions.Dir != "" && sessions.Dir != own {
				searched = append(searched, sessions)
			}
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

// legacySessionsDir is where this daemon's panes kept their Oh My Pi sessions before the release
// that stopped moving a pane's XDG base directories under the daemon's own home: ompdirs.SessionsDir
// over env, the pane environment of this launch, with XDG_DATA_HOME back at
// `<state_dir>/home/.local/share`, where the runtime used to set it. It is the pane's own sessions
// directory wherever that older data root holds no profile — nothing moved for such a deployment —
// and a launch searches it after the pane's own (launch). Delete it, and the search that reads it,
// once no claim recorded before this release is left.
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
// with the `of` the refusal's `no folder …` reads with, and the last joined with `or`.
func searchedIn(searched []paneuser.SearchedDir) string {
	named := make([]string, len(searched))
	for i, dir := range searched {
		named[i] = "of " + dir.Dir
		if dir.What != "" {
			named[i] = "of " + dir.What + " " + dir.Dir
		}
	}
	if len(named) < 2 {
		return strings.Join(named, "")
	}
	return strings.Join(named[:len(named)-1], ", ") + " or " + named[len(named)-1]
}

// findSession is the search a launch makes for the session it resumes: of the path the claim
// recorded (sessionFileOf, held to the launch's own directories where dirsOnly says that path's
// own is none of this user's) or, for a claim that recorded no path of it, of its id alone
// (sessionFileByID), over the sessions directories the launch searches, which launchSessions
// resolves only where a search needs them. Exactly one of recorded and id names a session.
func findSession(recorded string, dirsOnly bool, id string, launchSessions func() ([]paneuser.SearchedDir, error)) (found string, searched []paneuser.SearchedDir, skipped []string, err error) {
	if recorded != "" {
		return sessionFileOf(recorded, dirsOnly, launchSessions)
	}
	if searched, err = launchSessions(); err != nil {
		return "", nil, nil, err
	}
	found, skipped, err = sessionFileByID(searched, id)
	return found, searched, skipped, err
}

// FindSession is the find-session op: the search of the request's directories for the session a
// launch resumes, made as the user this process runs as. It is exported for
// `legion worker-shim host find-session` (cmd/legion), which makes it as the pane user, whose
// sessions directories this daemon may ask about and not read; a deployment that names no pane
// user makes the same search in the daemon's own process (Runtime.searchForSession). The
// directories the answer names are the request's and, for a recorded path the request did not
// hold to them (FindSessionRequest.DirsOnly), that path's own, which the search adds itself.
func FindSession(wanted paneuser.FindSessionRequest) paneuser.FindSessionAnswer {
	found, searched, skipped, err := findSession(wanted.Recorded, wanted.DirsOnly, wanted.ID, func() ([]paneuser.SearchedDir, error) {
		return wanted.Dirs, nil
	})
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

// searchForSession is one search of a launch's, made as the user whose harness keeps the
// sessions: in this process where the deployment names no pane user, and, where it names one, as
// that user in `legion worker-shim host find-session` (D15 of the plan of
// dispatch://INFRA-3930), whose answer the launch reads as it reads its own search's. What that
// user cannot read holds no session its Oh My Pi could resume, which is why the search is that
// user's to make and not this daemon's.
//
// Under a pane user the launch's sessions directories are resolved before the helper runs, since
// they travel in its request; without one they are resolved only where the search needs them,
// which is a recorded path that is not there (sessionFileOf).
func (r *Runtime) searchForSession(ctx context.Context, wanted paneuser.FindSessionRequest, launchSessions func() ([]paneuser.SearchedDir, error)) (found string, searched []paneuser.SearchedDir, skipped []string, err error) {
	if r.paneSwitch == nil {
		return findSession(wanted.Recorded, wanted.DirsOnly, wanted.ID, launchSessions)
	}
	if wanted.Dirs, err = launchSessions(); err != nil {
		return "", nil, nil, err
	}
	var answer paneuser.FindSessionAnswer
	answered := false
	if err := r.paneSwitch.Host(ctx, paneuser.OpFindSession, wanted, func(line []byte) error {
		if answered {
			return errors.New("the find-session helper answered more than once, and one search answers one line")
		}
		answered = true
		if err := json.Unmarshal(line, &answer); err != nil {
			return fmt.Errorf("read what the find-session helper answered: %w", err)
		}
		return nil
	}); err != nil {
		return "", nil, nil, err
	}
	switch {
	case !answered:
		return "", nil, nil, errors.New("the find-session helper ended before it answered")
	case answer.Error != "":
		return "", answer.Searched, answer.Skipped, errors.New(answer.Error)
	}
	return answer.Found, answer.Searched, answer.Skipped, nil
}

// carriedPart is how much of a carried session the daemon reads and sends at a time. A session
// is a transcript, which grows with everything its agent read, so it travels part by part rather
// than whole: neither end holds more of it than this.
const carriedPart = 1 << 18

// carrySession carries the session at source — a file of this daemon's own panes, which the
// pane user cannot read — into the folder of the pane user's own sessions directory it was
// recorded in, as that user (D16), and answers the copy's path. source is the path the claim
// recorded, or the file a search by the recorded id found (sessionFileByID), id the session id
// the claim recorded beside it, and mine the sessions directories this daemon's own panes kept
// their sessions in (sessionsOfTheDaemonsOwnPanes); sessions is the pane user's own sessions
// directory, where the copy lands.
//
// The launch carries before that user searches, and searches only where it carried nothing
// (launch): these directories are this daemon's, and a search of them as the pane user is a
// failure to look, which would fail every launch of the claim rather than find the session.
//
// It is "" and no error where there is nothing to carry: a file that is not one of this
// daemon's own panes' sessions (theDaemonsOwnPaneSession) is never opened and never handed to
// the pane user, and the launch reports the session found nowhere, which starts a fresh agent.
// A carry that was begun and failed is the launch's error: the session is there, so a launch
// that reported it missing would have its claim forget a session this host still holds.
//
// The daemon reads the file and the helper writes it: the bytes travel on the helper's own
// input, which is the one pipe between them, part by part as the helper asks for them.
func (r *Runtime) carrySession(ctx context.Context, source, id string, mine []paneuser.SearchedDir, sessions string) (string, error) {
	file, info := theDaemonsOwnPaneSession(source, id, mine)
	if file == nil {
		return "", nil
	}
	defer func() { _ = file.Close() }()
	if sessions == "" {
		return "", errors.New("the pane's own sessions directory is not among the directories the search named, so there is nowhere to carry the session to")
	}
	return SendSession(ctx, r.paneSwitch, paneuser.CarrySessionRequest{
		Dir:      filepath.Join(sessions, filepath.Base(filepath.Dir(source))),
		Name:     filepath.Base(source),
		Modified: info.ModTime(),
	}, file)
}

// theDaemonsOwnPaneSession opens the one file a carry may read, the session of id this daemon's
// own panes left behind at source, and answers it with what the open descriptor says of it; it
// is nil for every other path, which is then no session to carry and is never opened (D16, the
// defect the tester found at af60ed85 on dispatch://INFRA-3930 R4). The session a claim records
// is the path its agent registered, and under a pane user that agent is the pane user, so a path
// a carry opens on the claim's word alone is any file of the daemon's that a pane named — its
// legion.yaml, its ~/.pgpass, its NATS seed — handed to the pane user. Each of the following
// holds of the file this daemon opens, checked before the open or read off the descriptor the
// open answered, so no name a pane can swap stands between a check and the read:
//
//   - the claim recorded a session id (spec.ResumeSessionID, else the id a resume by the id
//     alone names) and source is a file of that session, named as Oh My Pi names one,
//     `<timestamp>_<id>.jsonl`, which is the name the search matches by (endingIn);
//   - source stands one folder below one of mine, the sessions directories the runtime gave
//     this daemon's own panes while they ran as the daemon's user (sessionsOfTheDaemonsOwnPanes),
//     which the pane user cannot write;
//   - no element of the path is a symlink (paneuser.OpenRegularNoFollow), and the file the open
//     answered is a regular file owned by this daemon's own user.
//
// A file of a claim that recorded a session the pane user's own harness kept is none of this
// and needs no carry: it already stands in that user's own sessions directory, where that
// user's search finds it (searchForSession).
func theDaemonsOwnPaneSession(source, id string, mine []paneuser.SearchedDir) (*os.File, os.FileInfo) {
	source = filepath.Clean(source)
	if id == "" || !endingIn("_"+id+".jsonl").matches(filepath.Base(source)) {
		return nil, nil
	}
	folder := filepath.Dir(filepath.Dir(source))
	if !slices.ContainsFunc(mine, func(sessions paneuser.SearchedDir) bool { return sessions.Dir == folder }) {
		return nil, nil
	}
	file, err := paneuser.OpenRegularNoFollow(source)
	if err != nil {
		return nil, nil
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		_ = file.Close()
		return nil, nil
	}
	return file, info
}

// SendSession is the daemon's end of the carry-session op: it sends the request through host,
// answers each question for the next part of the session with what it reads of from, and
// answers the path the helper wrote. The bytes travel on the helper's own input, which is the
// one pipe between the two users, and neither end holds more of the session than one part.
//
// It is exported because the round trip of this protocol against a real helper is cmd/legion's
// test, which drives this end of it (TestTheRealSwitchRoundTripsEachOpWithTheHost), as
// internal/daemon's PaneAct is.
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
		return fmt.Errorf("the carry-session helper wrote a %s line, and a carry asks for the session's bytes and answers the path it wrote", said.Kind)
	})
	switch {
	case err != nil:
		return "", err
	case !answered:
		return "", errors.New("the carry-session helper ended before it answered")
	case answer.Error != "":
		return "", errors.New(answer.Error)
	case answer.Path == "":
		return "", errors.New("the carry-session helper answered no path for the session it carried")
	}
	return answer.Path, nil
}

// sessionsOfTheDaemonsOwnPanes is where this daemon's own panes kept their Oh My Pi sessions
// while the deployment named no pane user: the sessions directory its panes used before this
// release (legacySessionsDir) and its own user's Oh My Pi sessions directory, which is where a
// pane of this release kept its sessions while it ran as the daemon's user (D16).
//
// A launch under a pane user reads them before the pane user searches anything, and reads one
// list for the two that read it, so that the two can never disagree: it searches them, as
// itself, for the file of a session a claim records only the id of (sessionFileByID, launch) —
// so a deployment that names a pane user in the same upgrade still resumes such a claim — and
// it carries a file from these directories and from nowhere else
// (theDaemonsOwnPaneSession). The pane user writes neither of them, which is what makes a file
// standing in one a session of this daemon's own panes and not a path a pane named; it may not
// read them either, which is why the daemon reads them itself and why neither is among the
// directories the pane user's own search is given (launchSessions).
//
// It is empty without a pane user, where the launch's own search reads these directories as the
// one user there is, and for a harness other than Oh My Pi, whose sessions stand under
// the state directory and move with neither user's home: a launch of either carries nothing and
// searches nothing here.
func (r *Runtime) sessionsOfTheDaemonsOwnPanes(backend runtime.Backend, workDir string) ([]paneuser.SearchedDir, error) {
	if r.paneSwitch == nil || backend != runtime.BackendOmp {
		return nil, nil
	}
	// The environment a pane of this deployment was given while it ran as this daemon's own
	// user, which PaneEnvironment makes a map of its own: its HOME and XDG base directories are
	// this daemon's, where such a pane's Oh My Pi kept its sessions.
	daemons := PaneEnvironment(r.ownEnviron, r.stateDir)
	maps.Copy(daemons, r.operatorEnv)
	older, err := legacySessionsDir(daemons, r.stateDir, workDir)
	if err != nil {
		return nil, fmt.Errorf("the Oh My Pi sessions directory this daemon's panes used before this release: %w", err)
	}
	own, err := ompdirs.SessionsDir(daemons, workDir)
	if err != nil {
		return nil, fmt.Errorf("this daemon's own user's Oh My Pi sessions directory: %w", err)
	}
	mine := []paneuser.SearchedDir{{Dir: older, What: theOlderSessions}}
	if own != older {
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
// user, which is the file D16 carries (launch).
func (r *Runtime) PaneDataDirs(token claim.Token, backend runtime.Backend) []string {
	if r.paneUser == (paneuser.Account{}) {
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
// pane's own directories (launch, D16).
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
