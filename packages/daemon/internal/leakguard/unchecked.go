package leakguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/xdgstate"
)

// UncheckedPrefix starts the one line that says a leak check did not finish, so the write it gates went out unchecked.
const UncheckedPrefix = "LEAK CHECK DID NOT FINISH: "

// The gates a miss is recorded for.
const (
	ModePrePush = "pre-push"
	ModeGhGuard = "gh-guard"
	ModeText    = "text"
)

// MissesFile is the file under the state home that holds one JSON line for each write that went out unchecked.
const MissesFile = "public-leak-check/misses.jsonl"

// DeadlineVar names the seconds a guard of a write may run before the write goes out unchecked.
const DeadlineVar = "LEGION_LEAK_CHECK_DEADLINE"

// DefaultDeadline bounds a guard of a write when DeadlineVar names no positive number of seconds.
const DefaultDeadline = 60 * time.Second

// Deadline is the bound DeadlineVar sets, else DefaultDeadline.
func Deadline(env func(name string) string) time.Duration {
	seconds, err := strconv.ParseFloat(strings.TrimSpace(env(DeadlineVar)), 64)
	if err != nil || !(seconds > 0) || seconds*float64(time.Second) >= math.MaxInt64 {
		return DefaultDeadline
	}
	return time.Duration(seconds * float64(time.Second))
}

// WhyDeadline says that a guard ran out of its bound.
func WhyDeadline(bound time.Duration) string {
	return fmt.Sprintf("the leak check ran out of its bound of %s (%s)", spoken(bound), DeadlineVar)
}

const whyUnknownAnswer = "the guard answered with none of a refusal, a setup failure and a not-found answer"

// Unchecked is a shared check that exited clean after it printed that it did not finish: it printed its own line and recorded its own miss.
type Unchecked struct {
	What string
	Why  string
}

func (u *Unchecked) Error() string {
	return UncheckedPrefix + shown(u.What) + ": " + shown(u.Why)
}

func uncheckedIn(what, printed string) *Unchecked {
	for line := range strings.Lines(printed) {
		said, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), UncheckedPrefix)
		if !ok {
			continue
		}
		if at := strings.LastIndex(said, ". This "); at >= 0 && strings.HasSuffix(said, " went out unchecked.") {
			said = said[:at]
		}
		return &Unchecked{What: what, Why: strings.TrimSuffix(strings.TrimSpace(said), ".")}
	}
	return nil
}

// Unfinished says why err, a guard's answer that is no refusal, left the write unchecked, in the guard's own words and never in the write's bytes; told says the shared check printed its own line and recorded its own miss.
func Unfinished(err error) (why string, told bool) {
	var unchecked *Unchecked
	var setup *SetupFailure
	var notFound *NotFound
	switch {
	case errors.As(err, &unchecked):
		return unchecked.Why, true
	case errors.As(err, &setup):
		return setup.Why, false
	case errors.As(err, &notFound):
		return notFoundText(notFound.Repo), false
	}
	return whyUnknownAnswer, false
}

// Miss is a write whose guard did not finish, so it went out unchecked.
type Miss struct {
	Mode        string
	Destination string
	write       string
}

// PushMiss is a push to remote, whose URL names its destination.
func PushMiss(remote, url string) Miss {
	write := "This push"
	if remote != "" {
		write += " to " + shown(remote)
	}
	return Miss{Mode: ModePrePush, Destination: RepoFromURL(url), write: write}
}

// GhMiss is a gh call to repo, owner/name or empty.
func GhMiss(repo string) Miss {
	return Miss{Mode: ModeGhGuard, Destination: repo, write: "This gh call"}
}

// TextMiss is a text a caller publishes.
func TextMiss() Miss {
	return Miss{Mode: ModeText, write: "This text"}
}

// ReviewMiss is a review the daemon posts on a pull request of repo.
func ReviewMiss(repo string) Miss {
	return Miss{Mode: ModeText, Destination: repo, write: "This review"}
}

type missRecord struct {
	Time        string `json:"time"`
	Mode        string `json:"mode"`
	Destination string `json:"destination"`
	Why         string `json:"why"`
}

// Report prints the one line that says the write went out unchecked and records the miss, which the shared check did itself when it printed its own line; it returns the why it printed.
func (m Miss) Report(stderr io.Writer, env func(name string) string, now time.Time, err error) string {
	why, told := Unfinished(err)
	fmt.Fprintln(stderr, m.Line(why))
	if !told {
		m.Record(env, now, why)
	}
	return why
}

// Line is the one line that says the write went out unchecked, and why.
func (m Miss) Line(why string) string {
	write := m.write
	if write == "" {
		write = "This write"
	}
	return UncheckedPrefix + shown(why) + ". " + write + " went out unchecked."
}

// Record appends the miss to MissesFile under the state home env names; a failed append is let go.
func (m Miss) Record(env func(name string) string, now time.Time, why string) {
	state := xdgstate.StateHome(env)
	if state == "" {
		return
	}
	line, err := json.Marshal(missRecord{Time: now.UTC().Format(time.RFC3339), Mode: m.Mode, Destination: m.Destination, Why: shown(why)})
	if err != nil {
		return
	}
	path := filepath.Join(state, MissesFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(line, '\n'))
}
