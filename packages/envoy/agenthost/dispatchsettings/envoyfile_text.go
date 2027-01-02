package dispatchsettings

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func decodeUTF8(raw []byte) string {
	var out strings.Builder
	out.Grow(len(raw))
	needed, seen := 0, 0
	var point rune
	lower, upper := byte(0x80), byte(0xbf)
	for i := 0; i < len(raw); {
		b := raw[i]
		if needed == 0 {
			i++
			switch {
			case b <= 0x7f:
				out.WriteByte(b)
			case b >= 0xc2 && b <= 0xdf:
				needed, point = 1, rune(b&0x1f)
			case b >= 0xe0 && b <= 0xef:
				if b == 0xe0 {
					lower = 0xa0
				}
				if b == 0xed {
					upper = 0x9f
				}
				needed, point = 2, rune(b&0x0f)
			case b >= 0xf0 && b <= 0xf4:
				if b == 0xf0 {
					lower = 0x90
				}
				if b == 0xf4 {
					upper = 0x8f
				}
				needed, point = 3, rune(b&0x07)
			default:
				out.WriteRune(utf8.RuneError)
			}
			continue
		}
		if b < lower || b > upper {
			needed, seen, point = 0, 0, 0
			lower, upper = 0x80, 0xbf
			out.WriteRune(utf8.RuneError)
			continue
		}
		i++
		lower, upper = 0x80, 0xbf
		point = point<<6 | rune(b&0x3f)
		seen++
		if seen == needed {
			out.WriteRune(point)
			needed, seen, point = 0, 0, 0
		}
	}
	if needed != 0 {
		out.WriteRune(utf8.RuneError)
	}
	return out.String()
}

func readFileText(path string) (string, error) {
	file, err := os.Open(hookkit.WellFormed(path))
	if err != nil {
		return "", hookkit.NodeError(err, "open", path, "")
	}
	defer file.Close()
	raw, err := io.ReadAll(file)
	if err != nil {
		return "", hookkit.NodeError(err, "read", "", "")
	}
	return decodeUTF8(raw), nil
}

func resolvePath(segments ...string) string {
	resolved := ""
	for i := len(segments) - 1; i >= 0; i-- {
		segment := segments[i]
		if segment == "" {
			continue
		}
		if resolved == "" {
			resolved = segment
		} else {
			resolved = segment + "/" + resolved
		}
		if filepath.IsAbs(segment) {
			break
		}
	}
	if !filepath.IsAbs(resolved) {
		directory, _ := os.Getwd()
		resolved = directory + "/" + resolved
	}
	return filepath.Clean(resolved)
}

func exists(path string) bool {
	return syscall.Access(hookkit.WellFormed(path), 0) == nil
}

func statDevice(directory string) (uint64, bool) {
	var info syscall.Stat_t
	if err := syscall.Stat(hookkit.WellFormed(directory), &info); err != nil {
		return 0, false
	}
	return uint64(info.Dev), true
}

func shellQuote(value string) string {
	safe := value != ""
	for i := range len(value) {
		c := value[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || strings.IndexByte("_@%+=:,./-", c) >= 0) {
			safe = false
			break
		}
	}
	if safe {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
