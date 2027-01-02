package reaper

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// A launch carries the tool's three stdio descriptors over the same authenticated socket as the
// request that asks for it, so the reaper forks with exactly the caller's stdin, stdout and
// stderr and no other descriptor of either side.
const stdioRights = 3

// ErrRights is a launch whose descriptors are not exactly the three stdio ones: none, too few,
// too many, or a message the kernel truncated. Nothing forks on it.
var ErrRights = errors.New("reaper: a launch carries exactly three stdio descriptors")

// filesFromRights turns one control message into the launch's descriptors. The caller passes the
// flags the kernel reported, so a truncated message is refused rather than read as a short one.
func filesFromRights(control []byte, flags int) ([stdioRights]*os.File, error) {
	var stdio [stdioRights]*os.File
	closeAll := func(files []*os.File) {
		for _, f := range files {
			_ = f.Close()
		}
	}
	messages, err := unix.ParseSocketControlMessage(control)
	if err != nil {
		return stdio, fmt.Errorf("%w: %w", ErrRights, err)
	}
	var received []*os.File
	for _, message := range messages {
		fds, err := unix.ParseUnixRights(&message)
		if err != nil {
			closeAll(received)
			return stdio, fmt.Errorf("%w: %w", ErrRights, err)
		}
		for _, fd := range fds {
			// Close-on-exec from the moment it is ours: a descriptor this reaper holds must
			// never reach a tool it later forks for another attempt.
			unix.CloseOnExec(fd)
			received = append(received, os.NewFile(uintptr(fd), "launch-right"))
		}
	}
	if flags&unix.MSG_CTRUNC != 0 {
		closeAll(received)
		return stdio, fmt.Errorf("%w: the kernel truncated the rights", ErrRights)
	}
	if len(received) != stdioRights {
		closeAll(received)
		return stdio, fmt.Errorf("%w: %d arrived", ErrRights, len(received))
	}
	copy(stdio[:], received)
	return stdio, nil
}

// launchFiles are the descriptors a forked tool is given. They are closed in the reaper as soon
// as the child holds its own copies, so the reaper keeps none of them.
func (s *Supervisor) forkWithRights(req request, stdio [stdioRights]*os.File) (Child, error) {
	defer func() {
		for _, f := range stdio {
			_ = f.Close()
		}
	}()
	return s.startWithEnv(req.Attempt, req.Argv, req.Dir, req.Env, req.EnvSet, stdio, req.Namespace)
}

// Identity is the reaper's own consume-time tuple: the process that takes every fork right of
// this generation. An inside right is granted only to this tuple, so a caller that forked the
// tool itself cannot consume one.
func (s *Supervisor) Identity() Child { return consumeIdentity(os.Getpid(), false) }

// Identity asks the reaper for its own tuple, so the executor consumes an inside right with the
// identity of the process that will actually fork rather than with its own.
func (c *Client) Identity() (Child, error) {
	res, err := c.ask(request{Op: "identity"})
	return res.Child, err
}

// Launch asks the reaper to fork the attempt's tool with these three descriptors as its stdio.
// The reaper is the forking process, so the tool's parent is the reaper and the identity recorded
// for the fork is the reaper's own. namespaced asks for the one approved process-attribute set,
// the tool namespaces; no other attribute can be asked for.
func (c *Client) Launch(id uuid.UUID, argv []string, dir string, stdio [stdioRights]*os.File, namespaced bool) (Child, error) {
	return c.launchFiles(id, argv, dir, nil, false, stdio[:], namespaced)
}

// LaunchEnv is Launch with the environment the helper is to get. A nil env leaves it the reaper's;
// a non-nil one, empty included, is the whole environment, and it travels over this authenticated
// connection rather than through argv.
func (c *Client) LaunchEnv(id uuid.UUID, argv []string, dir string, env []string, stdio [stdioRights]*os.File, namespaced bool) (Child, error) {
	return c.launchFiles(id, argv, dir, env, env != nil, stdio[:], namespaced)
}

// launchFiles is Launch over a slice, so a test can hand over the wrong number of descriptors
// and see the reaper refuse.
//
// It shares the one stream with every other ask, so it keeps the same rule: a failed write, a
// failed read or a passed deadline closes the connection and breaks the client, and a broken
// client sends nothing. A reply with no error must name the child it made.
func (c *Client) launchFiles(id uuid.UUID, argv []string, dir string, env []string, envSet bool, files []*os.File, namespaced bool) (Child, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.usable("launch"); err != nil {
		return Child{}, err
	}
	req := request{Op: "launch", Generation: c.generation, Attempt: id, Argv: argv, Dir: dir,
		Env: env, EnvSet: envSet, Namespace: namespaced}
	line, err := json.Marshal(req)
	if err != nil {
		return Child{}, fmt.Errorf("reaper: launch: %w", err)
	}
	fds := make([]int, 0, len(files))
	for _, f := range files {
		if f == nil {
			return Child{}, fmt.Errorf("%w: a descriptor is missing", ErrRights)
		}
		fds = append(fds, int(f.Fd()))
	}
	var rights []byte
	if len(fds) > 0 {
		rights = unix.UnixRights(fds...)
	}
	if c.Deadline > 0 {
		if err := c.conn.SetDeadline(time.Now().Add(c.Deadline)); err != nil {
			return Child{}, c.breakOff(fmt.Errorf("reaper: launch: %w", err))
		}
		defer func() { _ = c.conn.SetDeadline(time.Time{}) }()
	}
	payload := append(line, '\n')
	// One sendmsg carries the whole request and its rights. A short one leaves part of a line in
	// the stream that nothing will finish, so it breaks the client as a failed write does.
	n, _, err := c.conn.WriteMsgUnix(payload, rights, nil)
	if err == nil && n != len(payload) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return Child{}, c.breakOff(noAnswer("launch", err))
	}
	answer, err := c.lines.ReadBytes('\n')
	if err != nil {
		return Child{}, c.breakOff(noAnswer("launch", err))
	}
	var res response
	if err := json.Unmarshal(answer, &res); err != nil {
		return Child{}, c.breakOff(fmt.Errorf("reaper: decode launch: %w", err))
	}
	return launched(res, named(res.Error))
}
