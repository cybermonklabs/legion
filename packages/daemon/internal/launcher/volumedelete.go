package launcher

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/redact"
	"golang.org/x/sys/unix"
)

// The sweep's deletions, made by a removal that follows no symbolic link, where they see no more
// than a role sees.
//
// A handle bounds what the trimmer itself reaches: it names an entry by its own name in the
// directory the listing opened, which is the one read this kernel resolves by the descriptor
// alone (volumedir.go). The removal of an entry is a walk of its own below that name, and the
// one the deleter made before this, Root.RemoveAll, unlinks a name, and on EISDIR opens it again
// with the raw `openat(O_NOFOLLOW|O_DIRECTORY)` this kernel follows a link under, and recurses
// (os/removeall_at.go, go1.27.3) — it re-opens that name once more after every 1024 entries it
// has read. A role that swaps a subdirectory for a link in either window — between the unlink
// and the open that follows it, or between two batches — has the recursion delete the link's
// target: measured against the uncontained code on 2026-11-12, kernel 4.19.0-gvisor, under
// go1.27.3, where the swap landed in the batch window in four trials of four and every one of
// them deleted a file of another role's private directory, and again on 2026-11-14 with
// Root.RemoveAll called in a test process, where the first trial deleted every bait
// (TestTheDeletersRemovalFollowsNoLinkWithNoContainment, with followingRemoval in place of
// removeEntryAt).
//
// So the first bound is the removal itself: removeEntryAt (volumedir_linux.go) walks the entry
// bottom up through descriptors, opening each directory as one element of the one it is in and
// unlinking each name from its parent's descriptor, and a name that is a link is unlinked as a
// link and never opened. Raced the same way in a test process with no containment, the swap
// landed inside the removal in 80 trials of 80 and no bait was touched, on 2026-11-14, kernel
// 4.19.0-gvisor, under go1.27.3 (TestTheDeletersRemovalFollowsNoLinkWithNoContainment).
//
// The second bound is where the removal runs: in a mount namespace of its own, walked from the
// same list and by the same walk that build a role's (RoleCover.replaced and eachReplaced,
// roleinit.go), each with a callback of its own: every directory a role's own namespace replaces
// with something of the role's is an empty filesystem of this child's instead. At /proc a gVisor
// pod's child is given a procfs of its own PID namespace, as a role there is; a microVM pod's
// role keeps the container's /proc, and its child has no PID namespace of its own, so it is given
// an empty filesystem there too. The child's working directory is the root of its own namespace
// (containDeletions). /legion is left as the container mounted it, since that is where the
// deletions are made. A link a removal did follow would then reach only what the role that left
// it could delete itself, as the same uid. The cases that hold this bound race a deleter that
// removes with Root.RemoveAll (useFollowingContainedDeleter), since a removal that follows no link
// reaches no cover at all: so raced, with the home's cover taken out of containDeletions and
// nothing else changed, the swap case deleted the bait under the home at that path's trial, on
// 2026-11-14, kernel 4.19.0-gvisor, under go1.27.3.
//
// What that bounds, exactly. Every role of an issue pod runs as one uid — the worker image's
// unprivileged user, roleUID — so a role can already delete anything of /legion it can reach by
// a path of its own, the other roles' caches and workspaces included. Containment takes none of
// that away and claims to take none of it away: what a followed link reaches inside the
// namespace is what the role that left it could have deleted itself, and the sweep's own guards
// — the handles, the kinds, the ages, the used-path set — are what keep an ordinary sweep off a
// role's work.
//
// What it removes is the reach into what the container holds for the roles and no role holds
// itself. Every directory where a role's own view differs from the container's is covered here,
// so what a link reaches in this child is what the role that left it reaches by that path, or
// nothing at all:
//
//   - Another role's credentials: its private, state and agent-secrets directories and its
//     launcher token, which live under /var/run/legion/roles, and the fixed root's own mount
//     points, where a role's are bound.
//   - What every role starts from: the pod's shared config home, which the container mounts
//     under /var/run/legion/home and which each role's own config home is copied from at that
//     role's first start in the pod (ownConfigHome), and /home/legion, the lower layer of every
//     role's home overlay.
//   - What the container keeps at every path a role is given its own of: its /tmp and /var/tmp,
//     its lock directories and POSIX shared memory, its pseudo-terminals and message queues,
//     and its /proc, which a microVM pod's role reads as the container's through a user
//     namespace of its own that opens the root, cwd, fd and environ of no process outside it
//     (roleNamespaceAttr), and which this child is given none of in either sandbox.
//
// Six of those paths were measured reached, each with the swap case below run against a cover
// with that one path taken out of the list and nothing else changed, with the deleter removing
// with Root.RemoveAll: it landed in four trials of four and deleted the bait under that path in
// each, on 2026-11-12, kernel 4.19.0-gvisor, under go1.27.3 — the roles directory, the home
// mounts directory, the home, the fixed root's private mount point, the container's /tmp and
// its /proc (TestASubdirectorySwappedForALinkWhileARemovalRecursesReachesNoOtherRolesFiles,
// where the image's own paths are a tree of the case's own, since nothing can plant a file in
// the machine's /proc). The rest are covered because a role's namespace replaces them. That case
// aims its link at every path of the list, each by its own name but /proc, so the recursion opens
// what the deleter is shown there rather than stopping at the cover's mount point, and it reads
// every bait back after each swap: a cover dropped from the list, or one that shows the
// container's own files at its path, is that path's bait deleted and named. At /proc the link
// names a directory inside it instead (replacedBait.within, volumedeletecover_test.go): a gVisor
// pod's deleter's /proc is a procfs of its own, whose /proc/1/root and /proc/1/cwd name the
// deleter's own root, so a removal let into it would go on into all the deleter sees, and a
// microVM pod's is an empty filesystem, which holds that directory no more than the procfs does.
// That the deleter still deletes what the sweep lists over the image's own /proc, with a procfs of
// its own there and with an empty filesystem there, is
// TestTheDeleterOverTheImagesOwnPathsDeletesWhatTheSweepLists and
// TestAMicroVMDeleterDeletesWhatTheSweepListsWithoutAProcOfItsOwn. The fixed root's private mount
// point bound onto itself in place of its cover turned the swap case red at that path's own
// trial, on 2026-11-13, kernel 4.19.0-gvisor, under go1.27.3.
//
// Two were measured against the deleter before this change rather than against a cover of its
// own: the container's /tmp, and the launcher's working directory reached through
// /proc/self/cwd, each in one trial of one (INFRA-2009, review 9, on 2026-11-12). The second is
// what the chdir in containDeletions ends, and the same swap with that chdir taken out deleted
// the bait under the launcher's working directory in four trials of four, on the same day and
// kernel (TestTheDeletersInheritedWorkingDirectoryIsNoWayPastACover).
//
// What the child is given as the container holds it, and what that leaves:
//
//   - /legion, which is what the sweep deletes in. A link to it reaches what the role that left
//     it reaches there, which is the bound above and nothing narrower.
//   - Every path a role's namespace leaves as the container's too — the image's own files, the
//     directories the covered paths sit in, /sys, the rest of /dev and /run. The child reads
//     none of them, and what a link to one of them reaches is again what the role that left it
//     reaches by the same path: the child holds no capability outside its own user namespace,
//     so what it can unlink anywhere is what the role uid can unlink.
//   - A name that is not a directory, the image's /dev/ptmx among them: both removals unlink such
//     a name as the name it is and never recurse through it, so a link to one costs the link and
//     nothing else.
//
// The shape: one child per sweep, started once the listing has opened every directory it will
// delete out of and ended with the sweep. A child per entry would be a fork and an exec per
// deletion, tens of thousands of them over one sweep of the measured pod's caches; a child for
// the trimmer's whole life would have to be handed each sweep's descriptors as it ran, which is
// a socket and SCM_RIGHTS for a process that lives between two sweeps holding descriptors on
// directories nobody is deleting out of. One per sweep passes the descriptors the one way a
// process is given descriptors for nothing (exec), and the requests are names in them.
//
// There is no fallback. A deleter that cannot start, and one that dies while the sweep runs,
// each leave the sweep deleting nothing more: it says so in one line of the pod's log and ends
// with that reason in its report (sweep, volumetrim.go). Deleting the rest in the launcher's
// own view is the behaviour this file exists to end. A sweep whose deleter would not start frees
// nothing, so the trimmer's ten-interval pause follows it (volumeQuietIntervals, volumetrim.go):
// the next sweep is eleven intervals later, eleven minutes at the default interval of sixty
// seconds, of a volume that is already full.

// VolumeTrimDeleteSubcommand is `legion launcher`'s second hidden subcommand, the one the
// trimmer runs itself, as RoleInitSubcommand is the one the launcher runs for a role.
const VolumeTrimDeleteSubcommand = "volume-trim-delete"

// volumeRemoverGrace is how long the sweep waits for its deleter to end after it has closed the
// requests, before it kills it. The deleter answers EOF by returning, so the grace is only the
// time an exit takes; what it rules out is the trimmer's goroutine — the launcher's, in the
// process that is PID 1 of the roles container — waiting on a child for ever, which is the fault
// this change's other half exists to remove.
const volumeRemoverGrace = 5 * time.Second

// entryRemover removes one listed entry, by its own name in the directory the listing holds
// open. The sweep takes one for the whole of its deletions and closes it when it ends; a test
// that is not about containment gives the trimmer one of its own (trimmer.removals).
type entryRemover interface {
	// removeAll removes name from dir, whatever it holds. A removal the kernel refused is the
	// error it refused with; an error wrapping errRemoverGone is the remover itself, which no
	// later removal can be asked of.
	removeAll(dir *sweepDir, name string) error
	// process is the pid of the process the removals are made in, as the trimmer's /proc
	// numbers it. The used-path set leaves it out with the trimmer's own (readUsedPaths): it
	// holds the listing's directories for the whole sweep, and that is the sweep's own hold.
	process() int
	// close ends the remover and everything it holds.
	close()
}

// errRemoverGone is the remover rather than the removal: the sweep stops at that entry and keeps
// what it has deleted, as it does for a /proc read the kernel refused while it ran (sweep).
var errRemoverGone = errors.New("the sweep's deleter is gone")

// startRemover is what the pod's trimmer takes for every sweep (trimmer.removals): the contained
// deleter, answered as the interface the sweep holds it by. A sweep is given no other, and a
// start that fails is a sweep that deletes nothing (sweep, volumetrim.go). The deleter is the
// launcher's own child and starts through guard, the launcher's pidGuard, so PID 1's reaper
// leaves its exit to the remover's own wait (containedRemover.close). microVM is the launcher's
// own Config.MicroVM, which decides the deleter's namespaces as it decides a role-init's, and
// launch the launcher's own Config.trimDeleteLaunch, nil in a pod (trimDeleteLaunch).
func startRemover(guard *pidGuard, microVM bool, launch trimDeleteLauncher) func(RoleCover, []*sweepDir) (entryRemover, error) {
	return func(cover RoleCover, dirs []*sweepDir) (entryRemover, error) {
		return startContainedRemover(guard, microVM, launch, cover, dirs)
	}
}

// trimDeleteLauncher answers the command line and the extra environment that run one sweep's
// deleter (trimDeleteLaunch).
type trimDeleteLauncher func(cover RoleCover, microVM bool) (argv, env []string, err error)

// trimDeleteLaunch is the command line and the extra environment that run one sweep's deleter:
// this binary's own hidden subcommand, as roleInitLaunch runs role-init, with MicroVMFlag where
// microVM says the pod runs in a GKE Sandbox microVM. A test's launcher runs its re-entrant helper
// in its place (Config.trimDeleteLaunch), since a test binary is not `legion`.
//
// The cover goes on the command line as role-init's own does and from the one table that writes
// both (RoleCover.flags), so the deleter is told the whole of what the trimmer was given rather
// than a part of it, and a directory added to the cover reaches this command line with it.
func trimDeleteLaunch(cover RoleCover, microVM bool) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", VolumeTrimDeleteSubcommand}, cover.flags()...)
	if microVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	return argv, nil, nil
}

// VolumeTrimDeleteArgv is the command line trimDeleteLaunch runs one sweep's deleter with for
// cover and microVM, which the test of `legion launcher volume-trim-delete` runs through that
// command (cmd/legion): a flag written here that the command does not register would end every
// sweep's deleter with its usage, and no case of this package can see that, since a test binary is
// not `legion` and its cases re-enter their own helper instead.
func VolumeTrimDeleteArgv(cover RoleCover, microVM bool) ([]string, error) {
	argv, _, err := trimDeleteLaunch(cover, microVM)
	return argv, err
}

// containedRemover is one sweep's deleter: the child process, the pipe its requests go down, the
// pipe its answers come back on, and which descriptor of the child's each listed directory is.
type containedRemover struct {
	cmd *exec.Cmd
	// guard holds the child's pid out of PID 1's reaper from its start until close has read its
	// exit (pidGuard).
	guard    *pidGuard
	requests io.WriteCloser
	replies  *bufio.Reader // newDeleterReplies, whose size is what bounds a reply (readReply)
	// at is the child's descriptor number for each directory the listing opened. The
	// descriptors are passed at the exec and never again, so a directory the listing did not
	// open is a directory this remover cannot be asked about at all.
	at   map[*sweepDir]int
	said *saidBuffer // what the child wrote to its standard error, which a failure carries
	gone error       // the first failure of the remover itself, which every later call answers
}

// startContainedRemover starts the deleter for one sweep: the child in namespaces of its own
// cloned as a role generation is (roleNamespaceAttr), handed the descriptor of every directory the
// listing opened and no other descriptor of the volume, though /legion stays mounted in its
// namespace as the container mounted it (containDeletions). It starts through guard, as the test
// database's script does (runTestPG). In a gVisor pod they are a user, mount, PID and IPC
// namespace, and the deleter is the init of its PID namespace; in a microVM pod (microVM, which
// the deleter is told with MicroVMFlag) a user, mount and IPC namespace, since the guest kernel
// refuses a procfs of a namespace's own there as it refuses role-init one, and the deleter runs in
// the container's PID namespace.
func startContainedRemover(guard *pidGuard, microVM bool, launch trimDeleteLauncher, cover RoleCover, dirs []*sweepDir) (*containedRemover, error) {
	attr, err := roleNamespaceAttr(microVM)
	if err != nil {
		return nil, err
	}
	if launch == nil {
		launch = trimDeleteLaunch
	}
	argv, extra, err := launch(cover, microVM)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = mergeEnv(os.Environ(), extra)
	cmd.SysProcAttr = attr
	remover := &containedRemover{cmd: cmd, guard: guard, at: make(map[*sweepDir]int, len(dirs)), said: &saidBuffer{}}
	for _, dir := range dirs {
		if _, held := remover.at[dir]; held {
			continue
		}
		remover.at[dir] = len(cmd.ExtraFiles)
		cmd.ExtraFiles = append(cmd.ExtraFiles, dir.handle.file)
	}
	cmd.Stderr = remover.said
	if remover.requests, err = cmd.StdinPipe(); err != nil {
		return nil, fmt.Errorf("the sweep's deleter: %w", err)
	}
	replies, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("the sweep's deleter: %w", err)
	}
	remover.replies = newDeleterReplies(replies)
	if _, err := guard.start(cmd); err != nil {
		return nil, fmt.Errorf("start the sweep's deleter in a mount namespace of its own: %w", err)
	}
	return remover, nil
}

// removeAll asks the deleter for one entry and waits for its answer. One request is in flight at
// a time: the sweep deletes one entry before it decides whether to delete another, so there is
// nothing for a second to overlap with.
func (r *containedRemover) removeAll(dir *sweepDir, name string) error {
	if r.gone != nil {
		return r.gone
	}
	at, held := r.at[dir]
	if !held {
		// A directory the listing did not open, which no sweep asks for: the deleter holds no
		// descriptor for it, and naming it by path is exactly what this change exists to stop.
		return fmt.Errorf("%q was not among the directories the listing opened", filepath.Join(dir.root.Path, dir.shard))
	}
	if _, err := fmt.Fprintf(r.requests, "%d %s\n", at, strconv.Quote(name)); err != nil {
		return r.ended(err)
	}
	line, cut, err := readReply(r.replies)
	if err != nil {
		return r.ended(err)
	}
	answer, refusal, _ := strings.Cut(line, " ")
	switch answer {
	case "removed":
		return nil
	case "failed":
		if cut {
			// Its closing quote was not kept, so it cannot be unquoted: it is the refusal as
			// redact.Read kept it of what the deleter wrote (readReply), and the mark that says
			// it was cut.
			return errors.New(refusal + volumeDeleteReplyCut)
		}
		said, err := strconv.Unquote(refusal)
		if err != nil {
			return r.ended(fmt.Errorf("it answered %q, which is no answer of this protocol", line))
		}
		return errors.New(said)
	default:
		return r.ended(fmt.Errorf("it answered %q, which is no answer of this protocol", line))
	}
}

// volumeDeleteReplyBytes is the most of one reply of the deleter the parent keeps, and
// volumeDeleteReplyCut what it writes after a reply it kept only that much of. A reply is the
// one line the parent logs of a removal (trimmer.remove), so its size is this package's to
// choose rather than the child's. A refusal of a removal names the entry it was asked for and at
// most one name below it (removalFailure, volumedir.go), each at most NAME_MAX, 255 bytes
// on Linux, before it is quoted.
const (
	volumeDeleteReplyBytes = 4096
	volumeDeleteReplyCut   = "… (the deleter's reply was longer, and was cut here)"
)

// newDeleterReplies is the reader a remover reads its deleter's replies through: a buffer one
// byte past the bound, so one ReadSlice holds the whole of a reply within it, newline included
// (readReply).
func newDeleterReplies(replies io.Reader) *bufio.Reader {
	return bufio.NewReaderSize(replies, volumeDeleteReplyBytes+1)
}

// readReply is the next reply of the deleter, without its newline, and whether it was longer
// than volumeDeleteReplyBytes. A longer one is kept to that many bytes and the rest of it read
// and dropped up to its newline, so the reply after it is read from its own start. replies is a
// reader made by newDeleterReplies, or one with a larger buffer: a smaller one would cut a reply
// within the bound. The cut reply is a child's text its bound cut, so it is kept as redact.Read
// keeps a bounded read: the URL rule reads it, and a cut that stopped inside a URL drops the run
// it stopped in.
func readReply(replies *bufio.Reader) (string, bool, error) {
	chunk, err := replies.ReadSlice('\n')
	if err == nil && len(chunk) <= volumeDeleteReplyBytes+1 {
		return string(chunk[:len(chunk)-1]), false, nil
	}
	if err != nil && err != bufio.ErrBufferFull {
		return "", false, err
	}
	kept := redact.Read(string(chunk[:min(len(chunk), volumeDeleteReplyBytes)]), true)
	for err == bufio.ErrBufferFull {
		_, err = replies.ReadSlice('\n')
	}
	if err != nil {
		return "", true, err
	}
	return kept, true, nil
}

// ended records the first failure of the remover itself and is what every call answers after it.
func (r *containedRemover) ended(err error) error {
	if r.gone == nil {
		r.gone = fmt.Errorf("%w: %v%s", errRemoverGone, err, r.said.trailing())
	}
	return r.gone
}

// process is the deleter child's pid, which the trimmer's /proc lists it under, as the child of
// the trimmer it is: a gVisor pod's deleter is 1 in its own PID namespace as well, and a microVM
// pod's has no PID namespace of its own.
func (r *containedRemover) process() int {
	return r.cmd.Process.Pid
}

// close ends the deleter: the requests pipe is closed, which the child reads as the end of its
// work, and it is killed if it has not gone when the grace is over. The guard forgets its pid
// once this wait has read its exit.
func (r *containedRemover) close() {
	_ = r.requests.Close()
	ended := make(chan error, 1)
	go func() { ended <- r.cmd.Wait() }()
	select {
	case <-ended:
	case <-time.After(volumeRemoverGrace):
		_ = r.cmd.Process.Kill()
		<-ended
	}
	r.guard.done(r.cmd.Process.Pid)
}

// VolumeTrimDelete is `legion launcher volume-trim-delete`'s body: the containment, then one
// removal per request until the requests end.
//
// Every directory it removes from is a descriptor it was handed at the exec, and every request
// names one by its number among them and an entry by its own name in it: it resolves no path of
// the volume at all. The paths it does resolve are the ones its namespace replaces and `.` under a
// descriptor it was handed, which opens that directory again as the one a removal is made from
// (openPassedDir). It refuses to run anywhere but where the trimmer starts it, before it
// covers anything (requireLaunched, told it runs in a microVM pod by microVM): run by hand it
// holds no descriptor of the volume, and the refusal says so rather than leaving a process that
// has covered nothing reading requests.
//
// The cover it is given is the one role-init is given, whole (RoleCover): the trimmer passes it
// as the launcher built it, so that a role cannot have the deletions reach what no role reaches.
func VolumeTrimDelete(cover RoleCover, microVM bool, requests io.Reader, replies io.Writer) error {
	if err := cover.validate("volume-trim-delete"); err != nil {
		return err
	}
	if err := requireLaunched("volume-trim-delete", microVM); err != nil {
		return err
	}
	if err := containDeletions(cover, microVM); err != nil {
		return fmt.Errorf("volume-trim-delete: %w", err)
	}
	// One open directory per descriptor, made at the first request that names it: a sweep
	// deletes many entries out of one directory. The directories this process opened are closed
	// when the requests end; the descriptors the trimmer passed are not, and go with this
	// process, which ends with the sweep (removeOneRequest).
	dirs := map[int]*os.File{}
	defer func() {
		for _, dir := range dirs {
			_ = dir.Close()
		}
	}()
	// One buffer every removal reads its directories' names into, for the whole of the
	// requests (removeEntryAt).
	names := make([]byte, volumeRemovalNamesBytes)
	reader := bufio.NewReader(requests)
	for {
		line, err := reader.ReadString('\n')
		if line == "" {
			if err == nil || errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("volume-trim-delete: read a request: %w", err)
		}
		answer := "removed"
		if err := removeOneRequest(dirs, strings.TrimSuffix(line, "\n"), names); err != nil {
			answer = "failed " + strconv.Quote(err.Error())
		}
		if _, err := fmt.Fprintln(replies, answer); err != nil {
			return fmt.Errorf("volume-trim-delete: answer a request: %w", err)
		}
	}
}

// removeOneRequest removes the entry one request names, out of the descriptor it names. names is
// the deleter's one buffer for the names of the directories a removal reads.
func removeOneRequest(dirs map[int]*os.File, request string, names []byte) error {
	number, quoted, found := strings.Cut(request, " ")
	if !found {
		return fmt.Errorf("the request %q names no entry", request)
	}
	at, err := strconv.Atoi(number)
	if err != nil {
		return fmt.Errorf("the request %q names no descriptor: %w", request, err)
	}
	name, err := strconv.Unquote(quoted)
	if err != nil {
		return fmt.Errorf("the request %q names no entry: %w", request, err)
	}
	if !isOneName(name) {
		return fmt.Errorf("%q is not one name in one directory", name)
	}
	dir, held := dirs[at]
	if !held {
		// The descriptors the trimmer passed begin after the standard three, in the order the
		// listing opened the directories.
		fd := volumeDeleteFirstFD + at
		if at < 0 || fd < volumeDeleteFirstFD {
			return fmt.Errorf("the request names the descriptor %d, which the trimmer passed none at", at)
		}
		// A new open of the directory the descriptor names, whatever has happened to its path
		// since the listing opened it (openPassedDir). The descriptor is the directory the open
		// is made from and never a file of this process's own, so nothing here holds the
		// trimmer's descriptor as a file that could be closed under this process and recycled
		// onto another directory.
		if dir, err = openPassedDir(fd); err != nil {
			return err
		}
		dirs[at] = dir
	}
	return removeListedEntry(dir, name, names)
}

// openPassedDir opens the directory the trimmer passed at fd again, with `openat(fd, ".",
// O_RDONLY|O_DIRECTORY|O_CLOEXEC)`, again on an interrupted call (openRetrying): a new open file
// description of the directory fd names, read through no /proc, which a microVM pod's deleter is
// given none of (containDeletions). It refuses a descriptor that is not a directory, by the open
// and again by the fstat of what it opened, as every open of the trimmer's knows a directory
// (volumedir.go): the trimmer passes only directories, so anything else at that number is not one
// of them.
func openPassedDir(fd int) (*os.File, error) {
	opened, err := openRetrying(func() (int, error) {
		return unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	})
	if err != nil {
		return nil, fmt.Errorf("the directory at descriptor %d: %w", fd, err)
	}
	dir := os.NewFile(uintptr(opened), "the directory at descriptor "+strconv.Itoa(fd))
	if info, err := dir.Stat(); err != nil || !info.IsDir() {
		_ = dir.Close()
		if err == nil {
			err = fmt.Errorf("it is %s", kindOf(info.Mode()))
		}
		return nil, fmt.Errorf("the directory at descriptor %d: %w", fd, err)
	}
	return dir, nil
}

// removeListedEntry is the removal every request is answered with: removeEntryAt, which follows
// no symbolic link (volumedir_linux.go). It is a variable for the containment cases alone, which
// give their deleter a removal that does follow one, so that what they read back is what the
// covers bound by themselves: useFollowingContainedDeleter has it set to followingRemoval in the
// deleter it starts (launchTestDeleter with follows, read by TestVolumeTrimDeleteHelper,
// volumedelete_test.go), and useContainedDeleter leaves it as the pod's deleter has it.
var removeListedEntry = removeEntryAt

// volumeRemovalNamesBytes is the size of the buffer a deleter reads directories' names into.
const volumeRemovalNamesBytes = 8192

// volumeDeleteFirstFD is where the directories the listing opened begin in the deleter's own
// descriptors: the three standard ones are the request pipe, the answer pipe and its standard
// error, so the first directory is the fourth descriptor (exec.Cmd.ExtraFiles).
const volumeDeleteFirstFD = 3

// saidBuffer is what the deleter wrote to its standard error, which the parent reads while the
// child is still running: exec copies into it from a goroutine of its own, so the two meet under
// one lock. It is this package's own and not the tests' lockedBuffer, which is an alias for a
// test helper's buffer (launcher_test.go).
//
// It keeps the first volumeDeleteSaidBytes of it and drops the rest, saying that it did
// (trailing): what it keeps goes into errRemoverGone's text, and from there into the sweep's
// stop reason and a line of the pod's log, so its size is this package's to choose rather than
// the child's. The first bytes are the ones kept because they are the ones that say why: the
// error runVolumeTrimDelete writes before it exits, or a panic's message before its stack. What it
// kept is a child's text its bound may have cut, so trailing quotes it as redact.Read keeps a
// bounded read.
type saidBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	cut bool
}

// volumeDeleteSaidBytes is the most of the deleter's standard error a saidBuffer keeps, the
// bound a reply of the deleter is kept to (volumeDeleteReplyBytes), and volumeDeleteSaidCut what
// trailing writes after what it kept where the child said more.
const (
	volumeDeleteSaidBytes = volumeDeleteReplyBytes
	volumeDeleteSaidCut   = "… (the deleter said more, which was cut here)"
)

// Write keeps what fits under the bound and answers the whole of p as written, so the copy exec
// runs from the child's standard error drains it to its end rather than stopping at an error and
// closing the pipe under the child (os/exec's exec.go:613-614, go1.27.3).
func (b *saidBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := p
	if room := volumeDeleteSaidBytes - b.buf.Len(); len(kept) > room {
		kept, b.cut = kept[:max(room, 0)], true
	}
	b.buf.Write(kept)
	return len(p), nil
}

// trailing is what the child has said so far, as one parenthesised line for an error to carry,
// and "" when it has said nothing: through the URL rule, with the run its end stopped inside
// dropped when it holds "://" (redact.Read). Every text is given to Read as cut, not only one the
// bound cut: ended can read it while exec's copy is still writing what the child says, so what it
// holds can end anywhere.
func (b *saidBuffer) trailing() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	said := strings.TrimSpace(redact.Read(b.buf.String(), true))
	if b.cut {
		said += volumeDeleteSaidCut
	}
	if said == "" {
		return ""
	}
	return " (" + strings.ReplaceAll(said, "\n", "; ") + ")"
}
