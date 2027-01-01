package builder

import (
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"google.golang.org/api/googleapi"
)

// withheldPath takes the place of a local path in a run reason.
const withheldPath = "<local path>"

// runReason is the text of err for a run reason and for the Job's error. Ruling 145 keeps local
// paths and the storage service's answers out of both, and a phase can fail on any local file
// operation or storage call, so every reason passes through here rather than each call site
// withholding its own text. A *googleapi.Error gives only its HTTP status. An *fs.PathError,
// *os.LinkError or *exec.Error gives its operation and the error class beneath it, without the
// path. A typedReason gives its own text. Any other error gives its own text with each error it
// wraps rendered the same way. Then withholdLocalPaths replaces any absolute path that is left,
// such as one that a call site formatted into its message. err itself does not change, so
// errors.Is, errors.As and Unwrap still reach the original.
func runReason(err error) string {
	if err == nil {
		return ""
	}
	return withholdLocalPaths(reasonText(err))
}

func reasonText(err error) string {
	switch e := err.(type) {
	case *typedReason:
		return e.reason
	case *googleapi.Error:
		return "HTTP " + strconv.Itoa(e.Code)
	case *fs.PathError:
		return e.Op + ": " + reasonText(e.Err)
	case *os.LinkError:
		return e.Op + ": " + reasonText(e.Err)
	case *exec.Error:
		return "exec: " + reasonText(e.Err)
	}
	var wrapped []error
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		wrapped = e.Unwrap()
	case interface{ Unwrap() error }:
		wrapped = []error{e.Unwrap()}
	}
	text := err.Error()
	var out strings.Builder
	for _, inner := range wrapped {
		if inner == nil {
			continue
		}
		innerText := inner.Error()
		at := strings.Index(text, innerText)
		if innerText == "" || at < 0 {
			continue
		}
		out.WriteString(text[:at])
		out.WriteString(reasonText(inner))
		text = text[at+len(innerText):]
	}
	out.WriteString(text)
	return out.String()
}

// withholdLocalPaths replaces each absolute path in text with withheldPath. A path starts with a
// slash at the start of the text or after a space, quote, bracket or equals sign, so the slashes of
// gs:// and https:// names and of relative object names stay. It ends at a space or quote; a
// trailing colon, comma, semicolon, period or closing bracket stays with the text.
func withholdLocalPaths(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if text[i] != '/' || (i > 0 && !strings.ContainsRune(" \t\n\"'`([{=", rune(text[i-1]))) {
			out.WriteByte(text[i])
			i++
			continue
		}
		end := i + 1
		for end < len(text) && !strings.ContainsRune(" \t\n\"'`", rune(text[end])) {
			end++
		}
		for end > i+1 && strings.ContainsRune(":,;.)]}", rune(text[end-1])) {
			end--
		}
		if end == i+1 {
			out.WriteByte('/')
			i++
			continue
		}
		out.WriteString(withheldPath)
		i = end
	}
	return out.String()
}

// withheldError is a Job's error as main prints it: the text of runReason, with the original
// error behind Unwrap.
type withheldError struct{ err error }

func (e *withheldError) Error() string { return runReason(e.err) }
func (e *withheldError) Unwrap() error { return e.err }

func withheld(err error) error {
	if err == nil {
		return nil
	}
	return &withheldError{err: err}
}
