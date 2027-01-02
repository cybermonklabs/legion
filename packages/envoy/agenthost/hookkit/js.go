// Package hookkit holds what the agent-host hooks share to write the bytes the Bun hooks wrote:
// JavaScript's JSON, URI and number texts, Node's file system failure texts, the state file
// writes and the withholding of held secrets.
package hookkit

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Configured is value when it holds more than white space, as the plugins' configuredValue reads a
// setting.
func Configured(value string) (string, bool) {
	if TrimJS(value) == "" {
		return "", false
	}
	return value, true
}

const uriUnreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.!~*'()"

// EncodeURIComponent escapes value as JavaScript's encodeURIComponent does.
func EncodeURIComponent(value string) string {
	var out strings.Builder
	for _, b := range []byte(value) {
		if strings.IndexByte(uriUnreserved, b) >= 0 {
			out.WriteByte(b)
			continue
		}
		fmt.Fprintf(&out, "%%%02X", b)
	}
	return out.String()
}

// ErrURIMalformed is the URIError that encodeURIComponent throws for a string that holds a lone
// surrogate.
var ErrURIMalformed = errors.New("String contained an illegal UTF-16 sequence.")

// EncodeURIComponentJS is encodeURIComponent(value) with its failure: ErrURIMalformed when value
// holds a lone surrogate in its WTF-8 form (DecodeWTF8).
func EncodeURIComponentJS(value string) (string, error) {
	for i := 0; i < len(value); {
		r, size := DecodeWTF8(value[i:])
		if r >= 0xd800 && r <= 0xdfff {
			return "", ErrURIMalformed
		}
		i += size
	}
	return EncodeURIComponent(WellFormed(value)), nil
}

func sortJSKeys(keys []string) {
	indexes := []string{}
	names := []string{}
	for _, key := range keys {
		if isArrayIndex(key) {
			indexes = append(indexes, key)
		} else {
			names = append(names, key)
		}
	}
	sortNumeric(indexes)
	copy(keys, append(indexes, names...))
}

func isArrayIndex(key string) bool {
	if key == "" || (len(key) > 1 && key[0] == '0') {
		return false
	}
	n, err := strconv.ParseUint(key, 10, 32)
	return err == nil && n < math.MaxUint32
}

func sortNumeric(keys []string) {
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0; j-- {
			a, _ := strconv.ParseUint(keys[j-1], 10, 32)
			b, _ := strconv.ParseUint(keys[j], 10, 32)
			if a <= b {
				break
			}
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
}

// QuoteJS quotes s as JSON.stringify quotes a string: a lone surrogate (in its WTF-8 form) is a
// \ud800 escape, and a high and a low surrogate in a row are the character they make.
func QuoteJS(s string) string {
	var out strings.Builder
	out.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '"':
			out.WriteString(`\"`)
		case r == '\\':
			out.WriteString(`\\`)
		case r == '\b':
			out.WriteString(`\b`)
		case r == '\f':
			out.WriteString(`\f`)
		case r == '\n':
			out.WriteString(`\n`)
		case r == '\r':
			out.WriteString(`\r`)
		case r == '\t':
			out.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(&out, `\u%04x`, r)
		case r == utf8.RuneError && size == 1:
			if unit, wide := DecodeWTF8(s[i:]); wide > 1 {
				if wide == 6 {
					out.WriteRune(unit)
				} else {
					fmt.Fprintf(&out, `\u%04x`, unit)
				}
				size = wide
				break
			}
			fmt.Fprintf(&out, `\u%04x`, s[i])
		default:
			out.WriteString(s[i : i+size])
		}
		i += size
	}
	out.WriteByte('"')
	return out.String()
}

// FormatJSNumber formats f as JavaScript's Number.prototype.toString does.
func FormatJSNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	abs := math.Abs(f)
	if abs >= 1e21 || abs < 1e-6 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		mantissa, exponent, _ := strings.Cut(s, "e")
		sign := exponent[0]
		digits := strings.TrimLeft(exponent[1:], "0")
		if digits == "" {
			digits = "0"
		}
		return mantissa + "e" + string(sign) + digits
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// RandomUUID is a version 4 UUID, as crypto.randomUUID makes.
func RandomUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// WriteAtomicStateFile writes contents to file through a temporary file beside it, as the plugins'
// writeAtomicStateFile does: the directory is made with mode 0700 and the file has mode 0600.
func WriteAtomicStateFile(file string, contents []byte) error {
	if err := MkdirAllMode(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	temporary := fmt.Sprintf("%s.%d.%s.tmp", file, os.Getpid(), RandomUUID())
	if err := writeNew(temporary, contents, 0o600); err != nil {
		return err
	}
	if err := syscall.Rename(temporary, file); err != nil {
		return NodeError(err, "rename", temporary, file)
	}
	return nil
}

// MkdirAllMode makes dir and its missing parents with mode, as Node's mkdir with recursive does,
// and reports a failure in Node's words, naming the directory whose mkdir failed.
func MkdirAllMode(dir string, mode fs.FileMode) error {
	if failed, err := mkdirRecursive(dir, uint32(mode.Perm())); err != nil {
		return NodeError(err, "mkdir", failed, "")
	}
	return nil
}

func mkdirRecursive(dir string, mode uint32) (string, error) {
	err := syscall.Mkdir(dir, mode)
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, syscall.EEXIST):
		if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
			return "", nil
		}
		return dir, err
	case errors.Is(err, syscall.ENOENT):
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir, err
		}
		if failed, err := mkdirRecursive(parent, mode); err != nil {
			return failed, err
		}
		if err := syscall.Mkdir(dir, mode); err != nil {
			if info, statErr := os.Stat(dir); errors.Is(err, syscall.EEXIST) && statErr == nil && info.IsDir() {
				return "", nil
			}
			return dir, err
		}
		return "", nil
	default:
		return dir, err
	}
}

func writeNew(path string, contents []byte, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return NodeError(unwrapPath(err), "open", path, "")
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		return NodeError(unwrapPath(err), "write", path, "")
	}
	if err := file.Close(); err != nil {
		return NodeError(unwrapPath(err), "close", path, "")
	}
	return nil
}

func unwrapPath(err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return linkErr.Err
	}
	return err
}

// ErrnoError is a file system failure in Node's words: "CODE: description, syscall 'path'".
type ErrnoError struct {
	Code    string
	Syscall string
	Path    string
	Dest    string
	Err     error
}

func (e *ErrnoError) Error() string {
	description := errnoDescriptions[e.Code]
	if description == "" {
		description = strings.ToLower(e.Err.Error())
	}
	text := fmt.Sprintf("%s: %s, %s", e.Code, description, e.Syscall)
	if e.Path != "" {
		text += " '" + e.Path + "'"
	}
	if e.Dest != "" {
		text += " -> '" + e.Dest + "'"
	}
	return text
}

func (e *ErrnoError) Unwrap() error { return e.Err }

var errnoDescriptions = map[string]string{
	"ENOENT":       "no such file or directory",
	"EACCES":       "permission denied",
	"EPERM":        "operation not permitted",
	"EEXIST":       "file already exists",
	"ENOTDIR":      "not a directory",
	"EISDIR":       "illegal operation on a directory",
	"ENOTEMPTY":    "directory not empty",
	"EROFS":        "read-only file system",
	"ENOSPC":       "no space left on device",
	"ELOOP":        "too many symbolic links encountered",
	"EINVAL":       "invalid argument",
	"EBUSY":        "resource busy or locked",
	"EMFILE":       "too many open files",
	"ENAMETOOLONG": "name too long",
	"EXDEV":        "cross-device link not permitted",
	"EFAULT":       "bad address in system call argument",
}

var errnoCodes = map[syscall.Errno]string{
	syscall.ENOENT:       "ENOENT",
	syscall.EACCES:       "EACCES",
	syscall.EPERM:        "EPERM",
	syscall.EEXIST:       "EEXIST",
	syscall.ENOTDIR:      "ENOTDIR",
	syscall.EISDIR:       "EISDIR",
	syscall.ENOTEMPTY:    "ENOTEMPTY",
	syscall.EROFS:        "EROFS",
	syscall.ENOSPC:       "ENOSPC",
	syscall.ELOOP:        "ELOOP",
	syscall.EINVAL:       "EINVAL",
	syscall.EBUSY:        "EBUSY",
	syscall.EMFILE:       "EMFILE",
	syscall.ENAMETOOLONG: "ENAMETOOLONG",
	syscall.EXDEV:        "EXDEV",
}

// NodeError wraps a file system failure of syscall on path (and dest, for a rename) in Node's words.
func NodeError(err error, call, path, dest string) error {
	err = unwrapPath(err)
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return err
	}
	code, ok := errnoCodes[errno]
	if !ok {
		code = "E" + strings.ToUpper(strings.ReplaceAll(errno.Error(), " ", "_"))
	}
	return &ErrnoError{Code: code, Syscall: call, Path: path, Dest: dest, Err: errno}
}

// HasErrnoCode is whether err is a file system failure with the Node code, such as "ENOENT".
func HasErrnoCode(err error, code string) bool {
	var node *ErrnoError
	if errors.As(err, &node) {
		return node.Code == code
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errnoCodes[errno] == code
	}
	return false
}

// RemoveForce removes path and what it holds, as Node's rm with force does: a missing path is no
// failure.
func RemoveForce(path string) error {
	if err := os.RemoveAll(path); err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return NodeError(pathErr.Err, "rm", pathErr.Path, "")
		}
		return err
	}
	return nil
}
