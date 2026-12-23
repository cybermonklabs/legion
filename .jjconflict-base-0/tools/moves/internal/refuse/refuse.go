// Package refuse is how legion-carry stops: a refusal before anything is written, a failure after
// writing began, and the one printer of both, so every package returns the same error types and
// the command prints them in one format.
package refuse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Path returns path as an ASCII-only Go string literal for diagnostics. It is never for a Git or
// Jujutsu argument: callers keep the original path there.
func Path(path string) string { return strconv.QuoteToASCII(path) }

// Paths returns paths as comma-separated ASCII-only Go string literals for diagnostics.
func Paths(paths []string) string {
	var listed strings.Builder
	for i, path := range paths {
		if i > 0 {
			listed.WriteString(", ")
		}
		listed.WriteString(Path(path))
	}
	return listed.String()
}

// Refusal is a checkout, a history or a tree the carry will not touch, found before anything is
// written: Kind names the case (dirty-tree, multiple-merge-bases, occupied-destination, ...),
// Subject is Path-formatted where it is a repository path, or names a symbol or commit; Reason
// says why, and Next the exact command or edit that lets the author go on.
type Refusal struct {
	Kind, Subject, Reason, Next string
}

func (r *Refusal) Error() string {
	subject := r.Subject
	if !utf8.ValidString(subject) || strings.ContainsFunc(subject, func(c rune) bool { return !unicode.IsPrint(c) }) {
		subject = strconv.Quote(subject)
	}
	return fmt.Sprintf("REFUSED [%s]: %s: %s", r.Kind, subject, r.Reason)
}

// Failure is an error after writing began: What was being done, the cause, and Next, the
// commands that undo what was written.
type Failure struct {
	What string
	Err  error
	Next string
}

func (f *Failure) Error() string { return f.What + ": " + f.Err.Error() }

func (f *Failure) Unwrap() error { return f.Err }

type retryKey struct{}

// WithRetry names the command a Next asks the author to run again.
func WithRetry(ctx context.Context, command string) context.Context {
	return context.WithValue(ctx, retryKey{}, command)
}

// Retry ends a fix in Next by asking the author to run the refused command again: the one
// WithRetry named, else the carry.
func Retry(ctx context.Context) string {
	if command, ok := ctx.Value(retryKey{}).(string); ok {
		return "run `" + command + "` again"
	}
	return "run legion-carry again"
}

// Print writes err as legion-carry reports it and returns the exit code it stands for: 0 for nil;
// 1 for a refusal, in the form "legion-carry: REFUSED [<kind>]: <subject>: <reason>"; 3 for a
// Failure; and 1 for any other error, which the carry returns only before its first write. Each
// report ends with a "Next: " line.
func Print(w io.Writer, err error) int {
	if err == nil {
		return 0
	}
	var refusal *Refusal
	if errors.As(err, &refusal) {
		_, _ = fmt.Fprintf(w, "legion-carry: %s\nNext: %s\n", refusal.Error(), refusal.Next)
		return 1
	}
	var failure *Failure
	if errors.As(err, &failure) {
		_, _ = fmt.Fprintf(w, "legion-carry: FAILED: %s\nNext: %s\n", failure.Error(), failure.Next)
		return 3
	}
	_, _ = fmt.Fprintf(w, "legion-carry: FAILED: %s\nNext: nothing was written; fix the cause above and run the same command again\n", err)
	return 1
}
