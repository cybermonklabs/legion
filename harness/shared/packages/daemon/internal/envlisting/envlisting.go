package envlisting

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

func Vars(listing string) map[string]string {
	vars := make(map[string]string)
	for _, line := range strings.Split(listing, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok && name != "" {
			vars[name] = value
		}
	}
	return vars
}

func Unique(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}

func Carrying(vars map[string]string, values ...string) (string, bool) {
	for name, value := range vars {
		for _, planted := range values {
			if strings.Contains(value, planted) {
				return name, true
			}
		}
	}
	return "", false
}
