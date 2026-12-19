package githubrate

import "bytes"

// ContainsFold reports whether body holds phrase in any case, without copying the
// body. Phrase must be lower-case ASCII and start with a letter. Scanning for that
// first letter in either case took about half the time of copying a 1 MiB answer.
func ContainsFold(body []byte, phrase string) bool {
	first := string([]byte{phrase[0], phrase[0] - 'a' + 'A'})
	for len(body) >= len(phrase) {
		at := bytes.IndexAny(body[:len(body)-len(phrase)+1], first)
		if at < 0 {
			return false
		}
		if bytes.EqualFold(body[at:at+len(phrase)], []byte(phrase)) {
			return true
		}
		body = body[at+1:]
	}
	return false
}
