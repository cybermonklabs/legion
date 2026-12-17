package claim

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// issueBranchPrefix begins the GitHub branch of every issue Legion works.
const issueBranchPrefix = "legion/"

// JoinBranchSuffix ends the join branch of a task that needs several tasks, its branch and this
// suffix: the task_branch row creates that branch at the first need's head as the row read it,
// merges each need into it, and then merges it into the task's own branch, so the task's own work
// stays out of the join (taskBranch and joinBranchAt in internal/daemon). notSlugs keeps it from
// any slug, so that no task holds that branch, and this is the one source of its name.
const JoinBranchSuffix = ".join"

// IssueBranch is the GitHub branch issue is worked on, legion/<KEY>: the jj bookmark of its
// workspace, the branch the daemon creates for it, and the head branch of its pull request.
func IssueBranch(issue string) string { return issueBranchPrefix + issue }

// BranchIssue is the issue whose branch branch is, and whether it is one: the issue's own branch
// (IssueBranch) and the branch of each task of its plan (TaskBranch) are the issue's. A branch of
// any other shape (BranchTask) is no issue's, and no pull request Legion records is on it, so a
// GitHub event about it changes nothing the daemon keeps.
func BranchIssue(branch string) (string, bool) {
	issue, _, ok := BranchTask(branch)
	return issue, ok
}

// taskSlug is the shape of a task's slug in its branch and its directory: a lower-case letter or
// digit, then at most 39 lower-case letters, digits and hyphens. It holds no dot, so the first dot
// of a task's branch ends the issue key, and a slug is a component of a git ref and of a path. A
// word of that shape can still be no slug (notSlugs).
var taskSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// notSlugs are the words of a slug's shape (taskSlug) that no slug may be, each for its reason.
var notSlugs = []string{
	// git refuses a ref whose name ends in `.lock` (git check-ref-format), so legion/<KEY>.lock
	// is no branch GitHub or jj can hold.
	"lock",
	// internal/workspace renames a working copy it removes to its directory and `.removing`
	// (removingSuffix), beside the working copies of the other tasks of its issue, so the working
	// copy of a task of this slug, `<key>.removing`, is the path the issue's own working copy is
	// renamed to and deleted from.
	"removing",
	// The join branch of the task that holds the issue's own branch is legion/<KEY>.join
	// (JoinBranchSuffix), which the task_branch row makes for that task where it needs several
	// tasks, so no task of this slug may hold it.
	strings.TrimPrefix(JoinBranchSuffix, "."),
}

// laterGive is the part of a task's branch after the issue key for a later give of a slug in one
// generation (TaskBranchOfGive): the slug, a dot and the give's number, 2 or more, written with no
// leading zero. A slug holds no dot, so this part holds exactly one and a first give's part none:
// no first give of any slug is a later give of another.
var laterGive = regexp.MustCompile(`^([^.]+)\.([2-9]|[1-9][0-9]+)$`)

// IsTaskSlug reports whether slug is a task's slug: of a slug's shape (taskSlug) and none of the
// words no slug may be (notSlugs).
func IsTaskSlug(slug string) bool {
	return taskSlug.MatchString(slug) && !slices.Contains(notSlugs, slug)
}

// TaskBranch is the GitHub branch of a task of issue's plan: the issue's own branch (IssueBranch)
// for slug "", legion/<issue>.<slug> otherwise.
func TaskBranch(issue, slug string) string {
	if slug == "" {
		return IssueBranch(issue)
	}
	return IssueBranch(issue) + "." + slug
}

// TaskBranchOfGive is the branch of the give-th name slug takes in one generation of issue's plan:
// the slug's own branch (TaskBranch) for the first give, legion/<issue>.<slug>.<give> from the
// second on. A branch given to a task is never given to another task of its generation, so a task
// whose slug's branch went to a task that was then removed takes a later give.
func TaskBranchOfGive(issue, slug string, give int) string {
	if give <= 1 {
		return TaskBranch(issue, slug)
	}
	return TaskBranch(issue, slug) + "." + strconv.Itoa(give)
}

// BranchTask is the issue of a task's branch and the task's part of it, and whether branch is one:
// part is "" for the issue's own branch, the slug for a slug's first give (TaskBranch) and the
// slug, a dot and the number for a later give (TaskBranchOfGive), so TaskBranch(issue, part) is
// branch again. An issue key holds no dot, so the first dot after legion/<KEY> ends the key; a
// branch whose part after it is neither a slug (IsTaskSlug) nor a later give of one is no task's.
func BranchTask(branch string) (issue, part string, ok bool) {
	name, ok := strings.CutPrefix(branch, issueBranchPrefix)
	if !ok {
		return "", "", false
	}
	key, part, dotted := strings.Cut(name, ".")
	if !IsIssueKey(key) || dotted && !isTaskPart(part) {
		return "", "", false
	}
	return key, part, true
}

// BranchName is the issue of a task's branch (BranchTask) and the name of the task's working copy,
// the branch without legion/: <KEY> for the issue's own branch and <KEY>.<part> for a task's; and
// whether branch is a task's branch.
func BranchName(branch string) (issue, name string, ok bool) {
	issue, _, ok = BranchTask(branch)
	if !ok {
		return "", "", false
	}
	return issue, strings.TrimPrefix(branch, issueBranchPrefix), true
}

// isTaskPart reports whether part, a task's branch after legion/<KEY>., is a slug (IsTaskSlug) or
// a later give of one (laterGive).
func isTaskPart(part string) bool {
	if IsTaskSlug(part) {
		return true
	}
	given := laterGive.FindStringSubmatch(part)
	return given != nil && IsTaskSlug(given[1])
}

// besideBranchPrefix begins every branch a step beside a fix pushes to (BesideBranch). It is not
// issueBranchPrefix, so no reader of an issue's or a task's branch takes such a branch for one.
const besideBranchPrefix = "legion-beside/"

// The bounds of a BesideBranch. GitHub refuses a ref longer than besideRefMax bytes, refs/heads/
// included (its GH005), and besideRefFixed is the bytes of such a ref that hold no part of the
// branch: refs/heads/, the prefix, and the separators with `fix-`. The task's part is one string for
// every fix and every step of the task, so its room leaves place for a fix of besideFixDigits digits
// and a role's part of besideRoleMax bytes. A part that does not fit is cut and followed by
// lowercase hex digits of sha256: a task's id by `__` and besideTaskHash of them, a role cut to
// besideRoleKept bytes by `_` and besideRoleHash of them.
const (
	besideRefMax    = 255
	besideRefFixed  = len("refs/heads/") + len(besideBranchPrefix) + len("/") + len("/") + len("/fix-") + len("/")
	besideFixDigits = 10
	besideRoleMax   = 32
	besideRoleKept  = 15
	besideRoleHash  = 16
	besideTaskHash  = 32
)

// BesideBranch is the GitHub branch that the step of role pushes its commits to while fix fix of
// task runs in the generation generation of issue: legion-beside/<issue>/<generation>/<T>/fix-<fix>/<R>,
// whose ref, refs/heads/ included, is at most 255 bytes. The fix's own branch is the implementer's.
// T is the task's id as besideTask writes it, since a task's id is a plan block's id and can hold
// any byte; R is the role as besideRole writes it. It answers an error, never "", for an empty task
// id, where issue or role is empty or holds a byte outside [A-Za-z0-9-], where fix is below 1 or
// above 10 digits, and where the issue's key and the generation leave the task's part no room for
// a cut id (besideTaskRoom): a task's id is never empty, and an issue's key, a generation, a role
// and a fix's number never do, so the error is the caller's wrong value.
func BesideBranch(issue string, generation uint64, task string, fix int, role Role) (string, error) {
	prefix, err := BesideFixPrefix(issue, generation, task, fix)
	if err != nil {
		return "", err
	}
	if !besidePart(string(role)) {
		return "", fmt.Errorf("the branch beside fix %d of %s's task %q: the role %q is empty or holds a byte outside [A-Za-z0-9-]", fix, issue, task, role)
	}
	return prefix + besideRole(role), nil
}

// BesideFixPrefix is the start of every BesideBranch of fix fix of task, up to and with
// `fix-<fix>/`, and BesideBranch's error where it would answer one for every role.
func BesideFixPrefix(issue string, generation uint64, task string, fix int) (string, error) {
	prefix, err := BesideTaskPrefix(issue, generation, task)
	if err != nil {
		return "", err
	}
	number := strconv.Itoa(fix)
	if fix < 1 || len(number) > besideFixDigits {
		return "", fmt.Errorf("the branch beside fix %d of %s's task %q: a fix is numbered from 1, in at most %d digits", fix, issue, task, besideFixDigits)
	}
	return prefix + "fix-" + number + "/", nil
}

// BesideTaskPrefix is the start of every BesideBranch of task in that generation, up to and with
// the task's part and its `/`, and an error for an empty task id, where issue is empty or holds a
// byte outside [A-Za-z0-9-], or where the issue's key and the generation leave no room for a cut
// id.
func BesideTaskPrefix(issue string, generation uint64, task string) (string, error) {
	if !besidePart(issue) {
		return "", fmt.Errorf("the branch beside a fix of %q's task %q: the issue is empty or holds a byte outside [A-Za-z0-9-]", issue, task)
	}
	if task == "" {
		return "", fmt.Errorf("the branch beside a fix of %s: the task's id is empty, and a branch names its task", issue)
	}
	written := strconv.FormatUint(generation, 10)
	room := besideTaskRoom(issue, written)
	if room-besideTaskHash-2 < 0 {
		return "", fmt.Errorf("the branch beside a fix of %s at generation %s: the issue's key and the generation take %d bytes, which leaves the task's part %d bytes, under the %d a cut task id needs within GitHub's %d-byte ref",
			issue, written, len(issue)+len(written), room, besideTaskHash+2, besideRefMax)
	}
	return besideBranchPrefix + issue + "/" + written + "/" + besideTask(task, room) + "/", nil
}

// besideTaskRoom is the most bytes a task's part of a BesideBranch of issue at the generation
// written may hold: what GitHub's ref leaves after its fixed bytes, the issue's key, the generation,
// a fix of besideFixDigits digits and a role's part of besideRoleMax bytes. It is 169 for an issue
// key of 10 bytes at generation 1.
func besideTaskRoom(issue, generation string) int {
	return besideRefMax - (besideRefFixed + len(issue) + len(generation) + besideFixDigits + besideRoleMax)
}

// IsBesideBranch is whether branch is under the prefix every BesideBranch has. The daemon makes
// every such name, so the name is never decoded outside this package: ParseBesideBranch reads its
// parts, MatchBesideBranch says which task one is of, and BesideBranchIssue which issue.
func IsBesideBranch(branch string) bool { return strings.HasPrefix(branch, besideBranchPrefix) }

// ParseBesideBranch is the parts of branch, the one decode of a name of the form every
// BesideBranch has: the issue's key, the generation, the task's part T, the fix's number and the
// role's part R, and where branch breaks the form, no parts and an error naming the part that
// breaks it. The form is the prefix and five parts, <issue>/<generation>/<T>/fix-<fix>/<R>: an
// issue's key (besidePart); a generation and a fix's number in the decimal form strconv writes,
// the fix from 1 and in at most besideFixDigits digits; a task's part T as besideTask writes one,
// an escaping or a cut escaping followed by `__` and besideTaskHash lowercase hex digits, within
// the room besideTaskRoom leaves beside that issue's key and generation; and a role's part R as
// besideRole writes one. So the name's ref is at most besideRefMax bytes, and the name holds no
// byte outside [A-Za-z0-9_/-]. It reads the name alone, and T is no task's id, since a cut id is
// written with part of its hash: a name of the form may be one of no task, and MatchBesideBranch
// says which task one is of. An R that besideRole cut names no role Legion has.
func ParseBesideBranch(branch string) (issue string, generation uint64, task string, fix int, role Role, err error) {
	rest, ok := strings.CutPrefix(branch, besideBranchPrefix)
	if !ok {
		return "", 0, "", 0, "", fmt.Errorf("the name does not start with %s", besideBranchPrefix)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 5 {
		return "", 0, "", 0, "", fmt.Errorf("the name has %d parts after %s, not five (<issue>/<generation>/<task>/fix-<fix>/<role>)", len(parts), besideBranchPrefix)
	}
	issue, written, task, fixPart, rolePart := parts[0], parts[1], parts[2], parts[3], parts[4]
	if !besidePart(issue) {
		return "", 0, "", 0, "", fmt.Errorf("the issue %q is empty or holds a byte outside [A-Za-z0-9-]", issue)
	}
	if generation, err = strconv.ParseUint(written, 10, 64); err != nil || strconv.FormatUint(generation, 10) != written {
		return "", 0, "", 0, "", fmt.Errorf("the generation %q is no decimal number as BesideBranch writes one", written)
	}
	if err = checkBesideTask(task, besideTaskRoom(issue, written)); err != nil {
		return "", 0, "", 0, "", err
	}
	number, ok := strings.CutPrefix(fixPart, "fix-")
	if fix, err = strconv.Atoi(number); !ok || err != nil || fix < 1 || len(number) > besideFixDigits || strconv.Itoa(fix) != number {
		return "", 0, "", 0, "", fmt.Errorf("the fix's part %q is not fix- and a number from 1 of at most %d digits as BesideBranch writes one", fixPart, besideFixDigits)
	}
	if kept, hash, cut := strings.Cut(rolePart, "_"); cut {
		if len(kept) != besideRoleKept || !besidePart(kept) || len(hash) != besideRoleHash || !lowerHex(hash) {
			return "", 0, "", 0, "", fmt.Errorf("the role's part %q is no role cut as BesideBranch cuts one: %d bytes of [A-Za-z0-9-], `_` and %d lowercase hex digits", rolePart, besideRoleKept, besideRoleHash)
		}
	} else if !besidePart(rolePart) || len(rolePart) > besideRoleMax {
		return "", 0, "", 0, "", fmt.Errorf("the role's part %q is empty, over %d bytes or holds a byte outside [A-Za-z0-9-]", rolePart, besideRoleMax)
	}
	return issue, generation, task, fix, Role(rolePart), nil
}

// CheckBesideBranch is nil where branch has the form every BesideBranch has, and else the error
// ParseBesideBranch names the part that breaks it with. A name of the form is one the daemon could
// have made, which is what a reader that takes the name from another process holds it to before it
// hands the name to git or jj.
func CheckBesideBranch(branch string) error {
	_, _, _, _, _, err := ParseBesideBranch(branch)
	return err
}

// checkBesideTask is nil where part is a task's part besideTask can write within room bytes: an
// escaping, which is not empty, or a cut escaping of at most room - besideTaskHash - 2 bytes
// followed by `__` and besideTaskHash lowercase hex digits. An escaping is bytes in [A-Za-z0-9-]
// and escapes, each `_` and the two uppercase hex digits of a byte outside [A-Za-z0-9-]: besideTask
// writes a byte in it as it stands, so an escape of one is none of its writing.
func checkBesideTask(part string, room int) error {
	if room-besideTaskHash-2 < 0 {
		return fmt.Errorf("the issue's key and the generation leave the task's part %d bytes, under the %d a cut task id needs", room, besideTaskHash+2)
	}
	escaping := part
	if kept, hash, cut := strings.Cut(part, "__"); cut {
		if len(hash) != besideTaskHash || !lowerHex(hash) || len(kept) > room-besideTaskHash-2 {
			return fmt.Errorf("the task's part %q is no cut task id: at most %d bytes of escaping, `__` and %d lowercase hex digits", part, room-besideTaskHash-2, besideTaskHash)
		}
		escaping = kept
	} else if part == "" || len(part) > room {
		return fmt.Errorf("the task's part %q is empty or over the %d bytes of its room", part, room)
	}
	for i := 0; i < len(escaping); i++ {
		if besideByte(escaping[i]) {
			continue
		}
		if escaping[i] != '_' || i+2 >= len(escaping) {
			return fmt.Errorf("the task's part %q holds a byte outside [A-Za-z0-9-] that is no escape", part)
		}
		digits := escaping[i+1 : i+3]
		escaped, err := strconv.ParseUint(digits, 16, 8)
		if err != nil || strings.ToUpper(digits) != digits || besideByte(byte(escaped)) {
			return fmt.Errorf("the task's part %q holds an escape %q that besideTask does not write", part, escaping[i:i+3])
		}
		i += 2
	}
	return nil
}

// lowerHex is whether s is lowercase hex digits alone.
func lowerHex(s string) bool {
	for i := range len(s) {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// MatchBesideBranch is the parts of branch (ParseBesideBranch) and the one of tasks it is of: the
// task whose BesideBranch of the name's issue, generation, fix and role is branch, and ok where one
// is. A name is not read back to its task, since a cut id is written with part of its hash, so the
// caller gives the ids of the tasks the name can be of, which it holds (the fixes of that issue,
// generation and number). A role's part that besideRole cut names no role Legion has, since each
// is at most 32 bytes, and matches nothing.
func MatchBesideBranch(branch string, tasks []string) (issue string, generation uint64, task string, fix int, role Role, ok bool) {
	issue, generation, _, fix, role, err := ParseBesideBranch(branch)
	if err != nil {
		return "", 0, "", 0, "", false
	}
	for _, task := range tasks {
		if name, err := BesideBranch(issue, generation, task, fix, role); err == nil && name == branch {
			return issue, generation, task, fix, role, true
		}
	}
	return "", 0, "", 0, "", false
}

// BesideBranchIssue is the issue a branch beside a fix is of, the key its first part writes, and
// ok where branch has the form every BesideBranch has (ParseBesideBranch). It reads no task:
// MatchBesideBranch says which task a name is of.
func BesideBranchIssue(branch string) (string, bool) {
	issue, _, _, _, _, err := ParseBesideBranch(branch)
	return issue, err == nil
}

// besidePart is whether part is one BesideBranch takes as it stands: not empty, and every byte
// in [A-Za-z0-9-]. An issue's key and a role are.
func besidePart(part string) bool {
	if part == "" {
		return false
	}
	for i := range len(part) {
		if !besideByte(part[i]) {
			return false
		}
	}
	return true
}

// besideByte is whether besideTask writes c as it is: [A-Za-z0-9-].
func besideByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
}

// besideRole is the role's part of a BesideBranch: the role where it is at most besideRoleMax
// bytes, else its first besideRoleKept bytes, `_` and the first besideRoleHash lowercase hex digits
// of sha256 of the role. A role holds no `_`, so a cut role is never a role's own name.
func besideRole(role Role) string {
	if len(role) <= besideRoleMax {
		return string(role)
	}
	sum := sha256.Sum256([]byte(role))
	return string(role[:besideRoleKept]) + "_" + hex.EncodeToString(sum[:])[:besideRoleHash]
}

// besideTask is a task's id, which is not empty, as one component of a git ref of at most room
// bytes: its escaping, each byte in [A-Za-z0-9-] as it is and every other byte, `_` itself
// included, as `_` and its two uppercase hex digits. An escaping longer than room is cut to the
// longest run of whole bytes' escapings within room - 34 bytes and followed by `__` and the first
// besideTaskHash lowercase hex digits of sha256 of the id's bytes. So the part holds no byte
// outside [A-Za-z0-9_-], which git takes in a component at any place, and two ids are written
// alike only where their cut escapings and their hashes' first 128 bits are.
//
// `__` marks the cut form because an escaping never holds it: every `_` an escaping writes opens
// an escape, whose next byte is a hex digit. Under a mark of one `_`, a crafted id whose escaping
// fits is written as a longer id's cut form — the kept bytes of that escaping, then the byte
// written `_` and the first two digits of the longer id's hash, then the rest of those digits, all
// of which an escaping writes as they stand — so the two tasks share every branch beside a fix,
// and a step of one task's fix pushes to the other task's branch. Two tasks of one issue at one
// generation must meet for that, which plan.Supported refuses while it takes a plan of one task;
// the mark makes it impossible for a plan of any number.
func besideTask(task string, room int) string {
	const digits = "0123456789ABCDEF"
	kept := room - besideTaskHash - 2
	written := make([]byte, 0, len(task))
	cut := 0
	for i := range len(task) {
		if len(written) <= kept {
			cut = len(written)
		}
		if c := task[i]; besideByte(c) {
			written = append(written, c)
		} else {
			written = append(written, '_', digits[c>>4], digits[c&0x0f])
		}
	}
	if len(written) <= room {
		return string(written)
	}
	sum := sha256.Sum256([]byte(task))
	return string(written[:cut]) + "__" + hex.EncodeToString(sum[:])[:besideTaskHash]
}
