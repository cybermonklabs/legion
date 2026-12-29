package flagerr

import (
	"flag"
	"strings"
)

func Malformed(fs *flag.FlagSet, err error) string {
	msg := err.Error()
	if !strings.HasPrefix(msg, "invalid value ") && !strings.HasPrefix(msg, "invalid boolean value ") {
		return ""
	}
	for _, marker := range []string{" for flag -", " for -"} {
		if i := strings.LastIndex(msg, marker); i >= 0 {
			if name, _, _ := strings.Cut(msg[i+len(marker):], ":"); fs.Lookup(name) != nil {
				return name
			}
		}
	}
	return ""
}
