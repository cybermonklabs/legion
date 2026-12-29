package testbin

import (
	"fmt"
	"strings"
)

func FileURL(path string) string {
	var b strings.Builder
	b.WriteString("file://")
	for i := range len(path) {
		if c := path[i]; c <= ' ' || c >= 0x7f || strings.IndexByte("\"#%<>?\\`{}", c) >= 0 {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

const FileURLShell = `url() (
	LC_ALL=C
	url_rest=$1
	printf 'file://'
	while [ -n "$url_rest" ]; do
		url_c=${url_rest%"${url_rest#?}"}
		url_rest=${url_rest#?}
		case $url_c in
		'"' | '#' | '%' | '<' | '>' | '?' | '\' | ` + "'`'" + ` | '{' | '}') printf '%%%02X' "'$url_c" ;;
		[[:graph:]]) printf '%s' "$url_c" ;;
		*) printf '%%%02X' "'$url_c" ;;
		esac
	done
)
`
