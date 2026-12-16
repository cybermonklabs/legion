// packages/envoy/internal/cipher/requests/redact.go
// What a release records of the command a session says it starts (Values, ReleaseCall): the
// first record.MaxCommandArguments arguments, each cut to record.MaxCommandArgumentBytes bytes
// and then with every secret this file can name in it replaced by redactedArgument. It names three
// kinds of secret. The first is the values this release handed out (handedOut): each value
// whole, each string of a stored JSON value, each token of a minted document and each airlock
// placeholder. The second is a credential the detector finds (credentials.Spans), whatever its
// source, which covers a token an earlier release minted. The third is an argument a curl the
// command runs reads as a credential (curlCredentialArguments), which the detector, reading each
// argument alone, cannot tell from any other word. A secret of none of these kinds is logged as
// the session typed it; ReleasedMessage says so to its reader.
package requests

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/redact/credentials"
)

// redactedArgument is what a release records in place of each run of an argument that holds a
// secret.
const redactedArgument = "[redacted]"

// minRedactedBytes is the shortest handed-out value, and the shortest string of a stored JSON
// value, that a release redacts wherever it occurs. A shorter one is left as written: marking
// every place a few bytes occur would replace every short common word, a user name or `true`,
// and show the value by where the marks land, and a credential that short is not one.
// The rule at the cut has no minimum: an argument the cut ended loses any end, down to one byte,
// that starts a value of this length or more.
const minRedactedBytes = 8

// loggedCommand is command as a release records it: its first record.MaxCommandArguments
// arguments, each cut by record.ClipArgument, then with every secret redactArgument names
// replaced by redactedArgument and a NUL byte by U+FFFD, then cut again, since a marker can be
// longer than what it replaced; an argument a curl reads as a credential is redactedArgument
// whole. It cuts first so the redaction reads no more of a session's body than a release records,
// however large the body; the rule at the cut catches a secret the cut ran through. A NUL byte is
// in no argument a process runs with, and the JSON a grant.used row holds refuses one, so a
// session that sends one has it replaced rather than failing its own release over a line of the
// log. It answers an empty vector, never nil, for a session that named no command, as a client
// from before the field does.
func loggedCommand(command, handedOut []string) []string {
	return redactCommand(command, handedOut, redactArgument)
}

// redactCommand is loggedCommand with the redaction of one argument passed in, which is how a
// test counts the bytes the redaction is handed.
func redactCommand(command, handedOut []string, redact func(arg string, values []string) string) []string {
	values := slices.DeleteFunc(slices.Clone(handedOut), func(v string) bool { return len(v) < minRedactedBytes })
	command = command[:min(len(command), record.MaxCommandArguments)]
	hidden := curlCredentialArguments(command)
	logged := make([]string, 0, len(command))
	for i, arg := range command {
		if hidden[i] {
			logged = append(logged, redactedArgument)
			continue
		}
		arg = strings.ReplaceAll(redact(record.ClipArgument(arg), values), "\x00", "\uFFFD")
		logged = append(logged, record.ClipArgument(arg))
	}
	return logged
}

// curlCredentialOptions are curl's long options whose value is a credential that no rule of the
// detector finds in an argument alone: a cookie (--cookie), a user and password (--user,
// --proxy-user), a proxy with its user and password (--proxy, --preproxy), a client certificate
// with its password (--cert, --proxy-cert), a passphrase or TLS password (--pass, --proxy-pass,
// --tlspassword, --proxy-tlspassword) and a bearer token (--oauth2-bearer). A certificate's path
// and a proxy's host are hidden with the password, which costs the record little.
// curlCredentialShort are the letters of the short ones: -b, -u, -U, -E and -x.
var curlCredentialOptions = map[string]bool{
	"--cookie": true, "--user": true, "--proxy-user": true, "--proxy": true, "--preproxy": true, "--cert": true,
	"--proxy-cert": true, "--pass": true, "--proxy-pass": true, "--tlspassword": true, "--proxy-tlspassword": true,
	"--oauth2-bearer": true,
}

const curlCredentialShort = "buUEx"

// curlCredentialOption reports whether name, a long option, is one of curlCredentialOptions or a
// prefix of one: curl reads a long option by any prefix that names it alone (--oauth2,
// --proxy-us), and refuses one that names several, so a prefix of a credential option is read as
// one either way.
func curlCredentialOption(name string) bool {
	if len(name) <= len("--") || !strings.HasPrefix(name, "--") {
		return false
	}
	for option := range curlCredentialOptions {
		if strings.HasPrefix(option, name) {
			return true
		}
	}
	return false
}

// curlCredentialArguments is, for each argument of command, whether a curl the command runs reads
// it as a credential: the argument after a long option curlCredentialOption names, or after a short
// option or cluster of them whose last letter is one of curlCredentialShort (-b, -sb); and an
// argument that holds such a value itself, a long option with = (--user=…) or a cluster with more
// after that letter (-bsid=…). A curl is an argument whose base name is curl, so `sudo
// /usr/bin/curl` counts, and no argument before it is read. A header after -H needs nothing here:
// the detector's header rules read an Authorization or Cookie header in its argument alone. A
// cluster in which an option that takes a value of its own comes before such a letter
// (-obuild.log) is read as a credential too, which hides more and never less.
func curlCredentialArguments(command []string) []bool {
	hidden := make([]bool, len(command))
	curl := false
	for i := 0; i < len(command); i++ {
		arg := command[i]
		if !curl {
			curl = path.Base(arg) == "curl"
			continue
		}
		name, _, attached := strings.Cut(arg, "=")
		next := false
		switch {
		case !attached && curlCredentialOption(arg):
			next = true
		case attached && curlCredentialOption(name):
			hidden[i] = true
		case len(arg) >= 2 && arg[0] == '-' && arg[1] != '-':
			if at := strings.IndexAny(arg[1:], curlCredentialShort); at == len(arg)-2 {
				next = true
			} else if at >= 0 {
				hidden[i] = true
			}
		}
		if next && i+1 < len(command) {
			i++
			hidden[i] = true
		}
	}
	return hidden
}

// redactArgument is arg with each run that holds a secret replaced by one redactedArgument: every
// place a value of values occurs, overlapping ones included; every credential credentials.Spans
// finds; and, in an argument that record.ReachesTheCut, its last word (credentials.CutSpans), where
// the cut may have run through a credential that no rule finds until it is whole, and an end that
// is the start of a value. It marks every such byte before it writes anything, so two secrets that
// overlap are one run with no tail of either left over, and a marker the replacement writes is
// never matched again.
func redactArgument(arg string, values []string) string {
	var covered []bool
	mark := func(from, to int) {
		if covered == nil {
			covered = make([]bool, len(arg))
		}
		for i := from; i < to; i++ {
			covered[i] = true
		}
	}
	for _, value := range values {
		for at := 0; at < len(arg); {
			found := strings.Index(arg[at:], value)
			if found < 0 {
				break
			}
			mark(at+found, at+found+len(value))
			at += found + 1
		}
	}
	found := credentials.Spans
	if record.ReachesTheCut(arg) {
		found = credentials.CutSpans
		for _, value := range values {
			for k := min(len(value)-1, len(arg)); k > 0; k-- {
				if strings.HasSuffix(arg, value[:k]) {
					mark(len(arg)-k, len(arg))
					break
				}
			}
		}
	}
	for _, span := range found(arg) {
		mark(span[0], span[1])
	}
	if covered == nil {
		return arg
	}
	var out strings.Builder
	for i := 0; i < len(arg); {
		if !covered[i] {
			out.WriteByte(arg[i])
			i++
			continue
		}
		out.WriteString(redactedArgument)
		for i < len(arg) && covered[i] {
			i++
		}
	}
	return out.String()
}

// handedOut is every value a session's release handed out or read, for loggedCommand to redact:
// each released name's secret parts (secretParts), and, for the names the airlock holds back,
// what the session holds in their place — each name's filled value and each slot's placeholder,
// the proxy password among them — since a placeholder is what opens the proxy.
func handedOut(read []releasedName, held *AirlockRelease) []string {
	var values []string
	for _, released := range read {
		values = append(values, released.secretParts()...)
	}
	if held != nil {
		for _, name := range held.Names {
			values = append(values, name.Value)
			for _, placeholder := range name.Slots {
				values = append(values, placeholder)
			}
		}
	}
	return values
}

// secretParts are the strings of this name's value that a command holding any of them holds a
// secret by: the whole value; what each slot of it holds as the airlock takes the value apart
// (airlockSplitOf), which for a minted document is each token inside it rather than the fields
// around it; and, for a stored value, every string inside it when it is a JSON document
// (jsonStrings), since a command takes a stored login or key pair apart and holds its fields. A
// name the airlock holds back has its split already; any other is taken apart as its type says.
// A value its type cannot take apart is its whole self and its JSON strings alone.
func (r releasedName) secretParts() []string {
	parts := []string{r.value}
	split := r.split
	if !r.behindAirlock() {
		split, _ = airlockSplitOf("", r.secretType, r.gitHubValue, r.value)
	}
	for _, value := range split.values {
		parts = append(parts, value)
	}
	if r.secretType == "" {
		parts = append(parts, jsonStrings(r.value)...)
	}
	return parts
}

// jsonStrings is every string at any depth of value read as JSON, keys left out: nil for a value
// that is not JSON.
func jsonStrings(value string) []string {
	var doc any
	if json.Unmarshal([]byte(value), &doc) != nil {
		return nil
	}
	var strs []string
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case string:
			strs = append(strs, node)
		case []any:
			for _, item := range node {
				walk(item)
			}
		case map[string]any:
			for _, item := range node {
				walk(item)
			}
		}
	}
	walk(doc)
	return strs
}
