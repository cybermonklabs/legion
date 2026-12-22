package daemon

import "strings"

// namesAskRow says whether a publication's dedupe key is the ask of one of rows, which maps each of
// a claim's ask row ids to its created_at in integer microseconds since the epoch, both as
// strconv.FormatInt writes them. It reads the row from its own place in the key, after
// legion-update-ask:<token>: or after legion-outbox:, anywhere in the key, since a listener may
// prefix a key it forwards: the row's id alone, the form the control trees' daemons write, or the
// row's id and then its created_at, the form the head's daemon writes, which must be that row's.
// The scheduling proof lays this file over the control trees too, so it uses no key function of
// the record package, which differs between them.
func namesAskRow(key, token string, rows map[string]string) bool {
	for _, prefix := range []string{"legion-update-ask:" + token + ":", "legion-outbox:"} {
		_, rest, found := strings.Cut(key, prefix)
		if !found {
			continue
		}
		row, createdAt, timed := strings.Cut(rest, ":")
		want, ask := rows[row]
		return ask && (!timed || createdAt == want)
	}
	return false
}
