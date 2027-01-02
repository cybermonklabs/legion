package dispatchsettings

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type subjectToken struct {
	token     string
	tokenType string
}

type subjectSource interface {
	read(ctx context.Context) (subjectToken, error)
	describe() string
}

type personSource interface {
	subjectSource
	person() string
}

type spendingSource interface {
	subjectSource
	spend(ctx context.Context, leastLife time.Duration, trade func(subjectToken) error) error
}

type keyedSource interface {
	key() (*dpopKey, error)
	thumbprint() (string, error)
}

type jsNamedError interface {
	error
	jsName() string
}

type jsCodedError interface {
	error
	jsCode() string
	jsSyscall() string
}

type settingError struct {
	message string
	name    string
}

func (e *settingError) Error() string { return e.message }

func (e *settingError) jsName() string {
	if e.name == "" {
		return "SettingError"
	}
	return e.name
}

func newSettingError(message string) error { return &settingError{message: message} }

func isSettingError(err error) bool {
	var setting *settingError
	return errors.As(err, &setting)
}

type codedError struct {
	message string
	code    string
	syscall string
	name    string
}

func (e *codedError) Error() string { return e.message }

func (e *codedError) jsCode() string { return e.code }

func (e *codedError) jsSyscall() string { return e.syscall }

func (e *codedError) jsName() string {
	if e.name == "" {
		return "Error"
	}
	return e.name
}

type namedError struct {
	message string
	name    string
	cause   error
}

func (e *namedError) Error() string { return e.message }

func (e *namedError) jsName() string { return e.name }

func (e *namedError) Unwrap() error { return e.cause }

var (
	errorCodeForm = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	syscallForm   = regexp.MustCompile(`^[a-z]+$`)
	errorNameForm = regexp.MustCompile(`^[A-Za-z]+$`)
)

func errorClass(err error) string {
	if err == nil {
		return "a thrown undefined (message withheld)"
	}
	code, call := "", ""
	var path *fs.PathError
	var errno syscall.Errno
	switch {
	case asCoded(err) != nil:
		coded := asCoded(err)
		code, call = coded.jsCode(), coded.jsSyscall()
	case errors.As(err, &path) && err == error(path) && errors.As(path.Err, &errno):
		code, call = unix.ErrnoName(errno), path.Op
	}
	if errorCodeForm.MatchString(code) {
		if syscallForm.MatchString(call) {
			return call + " " + code
		}
		return code
	}
	name := "Error"
	if named, ok := err.(jsNamedError); ok {
		name = named.jsName()
	}
	if !errorNameForm.MatchString(name) {
		name = "Error"
	}
	return name + " (message withheld)"
}

func asCoded(err error) jsCodedError {
	coded, _ := err.(jsCodedError)
	return coded
}
