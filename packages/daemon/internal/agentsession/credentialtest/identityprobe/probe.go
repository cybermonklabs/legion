// Package identityprobe checks, from inside a tool, which user and groups the kernel gave it and
// which files it can read. A credential test runs Script as the tool, with Env in its environment,
// and passes the tool's output to Problems with the identity the harness configured.
package identityprobe

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Script prints the Uid, Gid and Groups lines of the tool's /proc/self/status, then the session
// token, then, for each line "name path" of $PROBE_FILES, either "name: read <content>" or
// "name: <cat's error>". The shell reads /proc/self/status itself, so the lines are the tool's
// own credentials, and every read below runs as that same process's children.
const Script = `while IFS= read -r line; do
	case $line in Uid:*|Gid:*|Groups:*) printf '%s\n' "$line" ;; esac
done </proc/self/status
printf 'token: %s\n' "$LEGION_SESSION_TOKEN"
printf '%s\n' "$PROBE_FILES" | while read -r name path; do
	if out=$(LC_ALL=C cat -- "$path" 2>&1); then
		printf '%s: read %s\n' "$name" "$out"
	else
		printf '%s: %s\n' "$name" "$out"
	fi
done
`

// File is one file the probe reads. Content is its one line of text; Readable says whether the
// configured identity may read it. A file it may not read must fail with exactly cat's
// "Permission denied": any other failure means the probe, not the identity, stopped the read.
type File struct {
	Name, Path, Content string
	Readable            bool
}

// Want is what the probe must report: the configured UID and primary GID as the real, effective,
// saved and filesystem IDs, exactly the configured groups, the session token, and each file's
// outcome in order.
type Want struct {
	UID, GID uint32
	Groups   []uint32
	Token    string
	Files    []File
}

// Env is the probe's environment: the session token and the files to read.
func Env(token string, files []File) map[string]string {
	lines := make([]string, len(files))
	for i, f := range files {
		lines[i] = f.Name + " " + f.Path
	}
	return map[string]string{"LEGION_SESSION_TOKEN": token, "PROBE_FILES": strings.Join(lines, "\n")}
}

// Problems compares the probe's output with want and names each difference.
func Problems(out string, want Want) []string {
	if !strings.HasSuffix(out, "\n") {
		return []string{fmt.Sprintf("the probe's output does not end its last line: %q", out)}
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if n := 4 + len(want.Files); len(lines) != n {
		return []string{fmt.Sprintf("the probe printed %d lines, want %d: %q", len(lines), n, out)}
	}
	var problems []string
	problems = append(problems, idLine(lines[0], "Uid", "UIDs", want.UID)...)
	problems = append(problems, idLine(lines[1], "Gid", "GIDs", want.GID)...)
	problems = append(problems, groupsLine(lines[2], want.Groups)...)
	if got := lines[3]; got != "token: "+want.Token {
		problems = append(problems, fmt.Sprintf("the tool saw %q, want the session token %q", got, want.Token))
	}
	for i, f := range want.Files {
		got := lines[4+i]
		if f.Readable {
			if got != f.Name+": read "+f.Content {
				problems = append(problems, fmt.Sprintf("the tool could not read %s, which its identity may read: %q", f.Name, got))
			}
		} else if got != f.Name+": cat: "+f.Path+": Permission denied" {
			if strings.Contains(got, f.Content) {
				problems = append(problems, fmt.Sprintf("the tool read %s, which its identity may not read: %q", f.Name, got))
			} else {
				problems = append(problems, fmt.Sprintf("the read of %s failed without a permission refusal: %q", f.Name, got))
			}
		}
	}
	return problems
}

// idLine checks a "Uid:" or "Gid:" line: its real, effective, saved and filesystem IDs.
func idLine(line, key, plural string, want uint32) []string {
	fields, ok := keyed(line, key)
	if !ok || len(fields) != 4 {
		return []string{fmt.Sprintf("the probe's %s line is %q, want four IDs", key, line)}
	}
	for _, f := range fields {
		if f != strconv.FormatUint(uint64(want), 10) {
			return []string{fmt.Sprintf("the tool's real, effective, saved and filesystem %s are %s, want all %d", plural, strings.Join(fields, " "), want)}
		}
	}
	return nil
}

// groupsLine checks the "Groups:" line against the configured groups, in any order.
func groupsLine(line string, want []uint32) []string {
	fields, ok := keyed(line, "Groups")
	if !ok {
		return []string{fmt.Sprintf("the probe's Groups line is %q", line)}
	}
	got := make([]uint32, 0, len(fields))
	for _, f := range fields {
		id, err := strconv.ParseUint(f, 10, 32)
		if err != nil {
			return []string{fmt.Sprintf("the probe's Groups line is %q", line)}
		}
		got = append(got, uint32(id))
	}
	have, wanted := sortedSet(got), sortedSet(want)
	if slices.Equal(have, wanted) {
		return nil
	}
	problem := fmt.Sprintf("the tool's supplementary groups are %v, want exactly %v", have, wanted)
	if slices.Contains(have, 0) && !slices.Contains(wanted, 0) {
		problem += ": it kept the root group"
	}
	return []string{problem}
}

func keyed(line, key string) ([]string, bool) {
	rest, ok := strings.CutPrefix(line, key+":")
	return strings.Fields(rest), ok
}

func sortedSet(ids []uint32) []uint32 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}
