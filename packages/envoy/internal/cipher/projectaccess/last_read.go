// last_read.go is what a Client keeps in its own memory of Dispatch's project answers, and how it
// answers from them while Dispatch cannot be asked (OrLastRead): the last answer this process read
// for each project and person, however old, every one it ever read kept for the life of the
// process. It is the token exchange's rule for the project state it trades by
// (internal/cipher/oauth's projectAccess), and it reads nothing a process before it kept: an
// answer in project_standing (Keep) is no answer of this process's.
package projectaccess

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// LastReadMessage is logged at WARN, at most once a minute per person and project, when a read
// under OrLastRead is answered from this process's last answer for that person and project because
// Dispatch could not be asked, followed by person=<the canonical login, empty for a read naming no
// person>, project=<the key>, closed=<whether that answer named the project closing or private>,
// missing=<whether it said Dispatch holds no such project>, asked_at=<when it was asked> and
// error=<why Dispatch could not be asked>.
const LastReadMessage = "broker: Dispatch could not be asked about a project; answering from the answer this process read last"

// ErrNotReadSinceStart is a read under OrLastRead that Dispatch did not answer (Unanswered) of a
// project and person this process has read no answer of since it started: an answer kept in the
// broker's database by an earlier process (project_standing) is none. It wraps the failure it
// stands for, so Unanswered still reads it.
var ErrNotReadSinceStart = errors.New("projectaccess: this process has read no answer of the project since it started")

// lastAnswer is the last answer of one key this process read (cachedAnswer: the answer, or that
// Dispatch holds no such project, and when it was asked) and when a read answered from it was last
// logged (LastReadMessage).
type lastAnswer struct {
	cachedAnswer
	logged time.Time
}

// orLastReadKey marks a context whose project reads are answered from this process's last answer
// while Dispatch does not answer (OrLastRead).
type orLastReadKey struct{}

// OrLastRead is ctx for project reads (Access) that, where Dispatch does not answer (Unanswered),
// a Client answers from the last answer this process read for that project and person, however
// old: the answer as Dispatch gave it, with its AskedAt and LastRead set, or a
// *ProjectNotFoundError with LastRead set for a project Dispatch last said it does not hold. A key
// this process has read no answer of since it started is ErrNotReadSinceStart, whatever the
// broker's database keeps of an earlier process (OrKept). A read Dispatch answers is that answer,
// remembered as every answer is, and every other failure is returned as it is. The token exchange
// reads a project's state and a person's sight of it under it (internal/cipher/oauth's
// projectAccess). It is a context marker, as Fresh is, so an Access that hands the context on
// keeps the rule; a source that is no *Client answers as it always does.
func OrLastRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, orLastReadKey{}, true)
}

// orLastRead reports whether ctx is one OrLastRead made, or derived from one.
func orLastRead(ctx context.Context) bool {
	marked, _ := ctx.Value(orLastReadKey{}).(bool)
	return marked
}

// keepLast remembers answer as this process's last answer of key, unless it remembers one asked
// later, which an answer slower to arrive must not replace. Every key this process has read an
// answer of stays remembered for the life of the process.
func (c *Client) keepLast(key accessKey, answer cachedAnswer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, ok := c.last[key]
	if ok && !held.at.Before(answer.at) {
		return
	}
	c.last[key] = lastAnswer{cachedAnswer: answer, logged: held.logged}
}

// lastRead is Access's answer for key under OrLastRead while Dispatch cannot be asked (cause): the
// last answer this process read for it, marked LastRead, or ErrNotReadSinceStart wrapping cause.
// A read it answers is logged at WARN (LastReadMessage), at most once a minute per key.
func (c *Client) lastRead(key accessKey, cause error) (Answer, error) {
	now := c.now()
	c.mu.Lock()
	held, ok := c.last[key]
	due := ok && now.Sub(held.logged) >= keptLogEvery
	if due {
		held.logged = now
		c.last[key] = held
	}
	c.mu.Unlock()
	if !ok {
		return Answer{}, fmt.Errorf("%w: %s for %q: %w", ErrNotReadSinceStart, key.project, key.person, cause)
	}
	if due {
		c.logger().Warn(LastReadMessage, "person", key.person, "project", key.project, "closed", held.answer.ClosedToDeveloperBoxes,
			"missing", held.projectNotFound, "asked_at", held.at.UTC().Format(time.RFC3339Nano), "error", cause)
	}
	if held.projectNotFound {
		return Answer{}, &ProjectNotFoundError{Project: key.project, AskedAt: held.at, LastRead: true}
	}
	answer := held.answer
	answer.LastRead = true
	return answer, nil
}

// logger is where c writes its WARN lines: the log Keep was given, and slog.Default() for a client
// never given a keeper.
func (c *Client) logger() *slog.Logger {
	if c.kept != nil {
		return c.kept.log
	}
	return slog.Default()
}

// State is Dispatch's answer for project to a question naming no person: whether it is closing or
// private (Answer.ClosedToDeveloperBoxes) and when the question was asked, and for a project
// Dispatch does not hold an Answer carrying Project, Missing, AskedAt and LastRead alone, since a
// project Dispatch does not hold is neither closing nor private. Read under OrLastRead it is this
// process's last answer while Dispatch cannot be asked (Answer.LastRead). Any other failure is
// returned as it is.
func State(ctx context.Context, a Access, project string) (Answer, error) {
	answer, err := a.Access(ctx, project, "")
	var missing *ProjectNotFoundError
	switch {
	case errors.As(err, &missing):
		return Answer{Project: project, Missing: true, AskedAt: missing.AskedAt, LastRead: missing.LastRead}, nil
	case errors.Is(err, ErrProjectNotFound):
		return Answer{Project: project, Missing: true}, nil
	}
	return answer, err
}
