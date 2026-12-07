package claim

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// checkRefFormat is git's own judgement of name as a branch: what `git check-ref-format --branch`
// prints, and its error where git refuses the name.
func checkRefFormat(t *testing.T, name string) (string, error) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is required: %v", err)
	}
	command := exec.Command(git, "check-ref-format", "--branch", name)
	command.Dir = t.TempDir()
	output, err := command.CombinedOutput()
	return strings.TrimSpace(string(output)), err
}

// besideName is BesideBranch that fails the test on an error.
func besideName(t *testing.T, issue string, generation uint64, task string, fix int, role Role) string {
	t.Helper()
	name, err := BesideBranch(issue, generation, task, fix, role)
	if err != nil || name == "" {
		t.Fatalf("BesideBranch(%q, %d, %q, %d, %s) = %q, %v; want a name", issue, generation, task, fix, role, name, err)
	}
	return name
}

// partsOf is the five parts of a name BesideBranch made, after its prefix.
func partsOf(t *testing.T, name string) []string {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(name, besideBranchPrefix), "/")
	if len(parts) != 5 {
		t.Fatalf("%q has %d parts after %s, want 5", name, len(parts), besideBranchPrefix)
	}
	return parts
}

// hashed is a part cut to head and followed by `_` and the first digits lowercase hex digits of
// sha256 of whole, as BesideBranch writes a role too long for its room.
func hashed(head, whole string, digits int) string {
	sum := sha256.Sum256([]byte(whole))
	return head + "_" + hex.EncodeToString(sum[:])[:digits]
}

// cutTask is a task's id cut to head and followed by `__` and the first 32 lowercase hex digits of
// sha256 of whole, as BesideBranch writes an id whose escaping is longer than its room. The mark
// is two bytes, which no escaping holds, so no id that fits is written this way.
func cutTask(head, whole string) string {
	sum := sha256.Sum256([]byte(whole))
	return head + "__" + hex.EncodeToString(sum[:])[:32]
}

// roomOf is the bytes a task's part may hold in a branch of issue at generation: GitHub's 255-byte
// ref less refs/heads/, the prefix and the separators (33 bytes), the issue's key, the generation, a
// fix of 10 digits and a role of 32 bytes.
func roomOf(issue string, generation uint64) int {
	return 255 - (33 + len(issue) + len(strconv.FormatUint(generation, 10)) + 10 + 32)
}

// A branch that a step beside a fix pushes to is no issue's branch and no task's: it does not start
// with legion/, the prefix every issue branch and every task branch has, so BranchIssue takes none
// of them. A task's id is a plan block's id, which can hold any byte, so the name writes each byte
// of it outside [A-Za-z0-9-] as `_` and two uppercase hex digits, and an escaping longer than the
// room GitHub's 255-byte ref leaves cut on an escape's edge to 34 bytes less, then `__` and 32
// lowercase hex digits of the id's sha256; a role over 32 bytes is cut to 15, then `_` and 16 hex
// digits. Every non-empty id gives a name git takes as a branch whose ref is at most 255 bytes,
// with the longest fix and role too; each name matches back to its id among the ids it is given,
// its two prefixes start it, and it holds to the form CheckBesideBranch reads, which every name of
// another form breaks. An empty id, and an issue's key long enough to leave the task no
// room, are errors. The controls: BranchIssue takes an issue's own branch, git refuses the names
// the raw ids would give, a name matches no id it was not made from, and the longest issue's key
// that leaves room still gives a name, so no check here passes for want of the power to fail.
func TestABesideBranchIsNoIssueOrTaskBranch(t *testing.T) {
	const issue = "ACME-42"
	room := roomOf(issue, 1)
	kept := room - 34
	plain255, accents := strings.Repeat("a", 255), strings.Repeat("é", 90)
	cases := []struct {
		issue      string
		generation uint64
		task       string
		written    string // the task's part of the name
		fix        int
		role       Role
	}{
		{"INFRA-1", 1, "default", "default", 1, RoleImplementer},
		{"INFRA-5392", 3, "a", "a", 2, RoleTester},
		{issue, 12, "task_b-2", "task_5Fb-2", 10, RoleArchitect},
		{issue, 1, "q:1", "q_3A1", 1, RoleReviewer},
		{issue, 1, "décision", "d_C3_A9cision", 1, RoleImplementer},
		{issue, 1, "a b", "a_20b", 1, RoleTester},
		{issue, 1, "_", "_5F", 1, RoleTester},
		{issue, 1, "_5F", "_5F5F", 1, RoleTester},
		{issue, 1, "a/b", "a_2Fb", 1, RoleImplementer},
		{issue, 1, "@{-1}", "_40_7B-1_7D", 1, RoleTester},
		{issue, 1, strings.Repeat("a", room), strings.Repeat("a", room), 1, RoleTester},
		{issue, 1, strings.Repeat("a", room+1), cutTask(strings.Repeat("a", kept), strings.Repeat("a", room+1)), 1, RoleTester},
		{issue, 1, plain255, cutTask(strings.Repeat("a", kept), plain255), 1, RoleImplementer},
		{issue, 1, accents, cutTask(strings.Repeat("_C3_A9", kept/6), accents), 1, RoleImplementer},
		{issue, 1, strings.Repeat("a", kept-1) + strings.Repeat("é", 20),
			cutTask(strings.Repeat("a", kept-1), strings.Repeat("a", kept-1)+strings.Repeat("é", 20)), 1, RoleTester},
		{issue, 1, strings.Repeat("a", kept-2) + strings.Repeat("é", 20),
			cutTask(strings.Repeat("a", kept-2), strings.Repeat("a", kept-2)+strings.Repeat("é", 20)), 1, RoleTester},
		// INFRA-5392 at generation 1 leaves 169 bytes, 135 of them the cut escaping: 45 escapes, the
		// last one the first byte of an é, with the longest fix and role.
		{"INFRA-5392", 1, strings.Repeat("é", 200),
			cutTask(strings.Repeat("_C3_A9", 22)+"_C3", strings.Repeat("é", 200)), 2147483647, Role(strings.Repeat("r", 32))},
	}
	ids := make([]string, len(cases))
	for i, c := range cases {
		ids[i] = c.task
	}
	// wellFormed holds what every name must be: its ref at most 255 bytes, taken by git as a
	// branch, read by IsBesideBranch as one and by CheckBesideBranch as of its form, and no issue's
	// branch.
	wellFormed := func(t *testing.T, name string) {
		t.Helper()
		if ref := "refs/heads/" + name; len(ref) > 255 {
			t.Errorf("%q is %d bytes, over GitHub's 255", ref, len(ref))
		}
		if checked, err := checkRefFormat(t, name); err != nil || checked != name {
			t.Errorf("git check-ref-format --branch %q = %q, %v; want the name taken as it is", name, checked, err)
		}
		if !IsBesideBranch(name) {
			t.Errorf("IsBesideBranch(%q) = false, want true", name)
		}
		if err := CheckBesideBranch(name); err != nil {
			t.Errorf("CheckBesideBranch(%q) = %v, want nil", name, err)
		}
		if issue, ok := BranchIssue(name); ok || strings.HasPrefix(name, issueBranchPrefix) {
			t.Errorf("BranchIssue(%q) = %q, %t; want no issue's branch, and no name under %s", name, issue, ok, issueBranchPrefix)
		}
	}

	t.Run("each id gives a branch within GitHub's ref, and the branch matches back to its id", func(t *testing.T) {
		named := map[string]string{}
		for _, c := range cases {
			name := besideName(t, c.issue, c.generation, c.task, c.fix, c.role)
			want := fmt.Sprintf("legion-beside/%s/%d/%s/fix-%d/%s", c.issue, c.generation, c.written, c.fix, c.role)
			if name != want {
				t.Errorf("BesideBranch(%q, %d, %q, %d, %s) = %q, want %q", c.issue, c.generation, c.task, c.fix, c.role, name, want)
				continue
			}
			wellFormed(t, name)
			if other, ok := named[name]; ok {
				t.Errorf("the task ids %q and %q both give %q", other, c.task, name)
			}
			named[name] = c.task
			issue, generation, task, fix, role, ok := MatchBesideBranch(name, ids)
			if !ok || issue != c.issue || generation != c.generation || task != c.task || fix != c.fix || role != c.role {
				t.Errorf("MatchBesideBranch(%q) = %q, %d, %q, %d, %s, %t; want its parts and the task %q", name, issue, generation, task, fix, role, ok, c.task)
			}
			fixPrefix, fixErr := BesideFixPrefix(c.issue, c.generation, c.task, c.fix)
			taskPrefix, taskErr := BesideTaskPrefix(c.issue, c.generation, c.task)
			if wantFix := fmt.Sprintf("legion-beside/%s/%d/%s/fix-%d/", c.issue, c.generation, c.written, c.fix); fixPrefix != wantFix || fixErr != nil {
				t.Errorf("BesideFixPrefix of the task %q = %q, %v; want %q", c.task, fixPrefix, fixErr, wantFix)
			}
			if wantTask := fmt.Sprintf("legion-beside/%s/%d/%s/", c.issue, c.generation, c.written); taskPrefix != wantTask || taskErr != nil {
				t.Errorf("BesideTaskPrefix of the task %q = %q, %v; want %q", c.task, taskPrefix, taskErr, wantTask)
			}
		}
	})

	t.Run("each class of id git refuses in a ref gives a part git takes", func(t *testing.T) {
		for _, c := range []struct{ class, task, written string }{
			{"a leading dot", ".hidden", "_2Ehidden"},
			{"a trailing .lock", "x.lock", "x_2Elock"},
			{"two dots", "a..b", "a_2E_2Eb"},
			{"a control byte", "a\x01b\x7f", "a_01b_7F"},
			{"a space", "a b", "a_20b"},
			{"a tilde", "~", "_7E"},
			{"a caret", "^", "_5E"},
			{"a colon", ":", "_3A"},
			{"a question mark", "?", "_3F"},
			{"an asterisk", "*", "_2A"},
			{"an open bracket", "[", "_5B"},
			{"a backslash", `\`, "_5C"},
		} {
			name := besideName(t, issue, 1, c.task, 1, RoleTester)
			if part := partsOf(t, name)[2]; part != c.written {
				t.Errorf("%s: the task %q is written %q, want %q", c.class, c.task, part, c.written)
			}
			wellFormed(t, name)
			if _, _, task, _, _, ok := MatchBesideBranch(name, []string{"other", c.task}); !ok || task != c.task {
				t.Errorf("%s: MatchBesideBranch(%q) = %q, %t; want the task %q", c.class, name, task, ok, c.task)
			}
			// The control: git refuses the name the raw id gives, so the escaping is what it takes.
			raw := "legion-beside/" + issue + "/1/" + c.task + "/fix-1/tester"
			if checked, err := checkRefFormat(t, raw); err == nil {
				t.Errorf("control, %s: git check-ref-format --branch %q = %q and took it, want a refusal", c.class, raw, checked)
			}
		}
	})

	t.Run("an empty task id is an error, so no part is empty", func(t *testing.T) {
		if name, err := BesideBranch(issue, 1, "", 1, RoleTester); err == nil || name != "" {
			t.Errorf("BesideBranch of the empty id = %q, %v; want no name and an error", name, err)
		}
		if prefix, err := BesideFixPrefix(issue, 1, "", 1); err == nil || prefix != "" {
			t.Errorf("BesideFixPrefix of the empty id = %q, %v; want an error", prefix, err)
		}
		if prefix, err := BesideTaskPrefix(issue, 1, ""); err == nil || prefix != "" {
			t.Errorf("BesideTaskPrefix of the empty id = %q, %v; want an error", prefix, err)
		}
	})

	t.Run("two ids alike in their first cut bytes each match their own branch", func(t *testing.T) {
		shared := strings.Repeat("a", room+10)
		one, two := shared+"x", shared+"y"
		first, second := besideName(t, issue, 1, one, 1, RoleTester), besideName(t, issue, 1, two, 1, RoleTester)
		head := strings.Repeat("a", kept) + "__"
		if first == second || !strings.HasPrefix(partsOf(t, first)[2], head) || !strings.HasPrefix(partsOf(t, second)[2], head) {
			t.Fatalf("the ids give %q and %q, want two names that each cut the shared bytes and differ in their hash", first, second)
		}
		for name, want := range map[string]string{first: one, second: two} {
			wellFormed(t, name)
			if _, _, task, _, _, ok := MatchBesideBranch(name, []string{one, two}); !ok || task != want {
				t.Errorf("MatchBesideBranch(%q, both ids) = %q, %t; want %q", name, task, ok, want)
			}
			// The control: a name matches no id it was not made from.
			other := two
			if want == two {
				other = one
			}
			if _, _, task, _, _, ok := MatchBesideBranch(name, []string{other}); ok {
				t.Errorf("control: MatchBesideBranch(%q, the other id alone) matched %q", name, task)
			}
		}
	})

	t.Run("a role over 32 bytes is cut with its hash", func(t *testing.T) {
		long := Role("a-role-of-more-than-thirty-two-bytes")
		name := besideName(t, issue, 1, "a", 1, long)
		if part, want := partsOf(t, name)[4], hashed(string(long[:15]), string(long), 16); part != want || len(part) != 32 {
			t.Errorf("the role %q is written %q, want %q, 32 bytes", long, part, want)
		}
		wellFormed(t, name)
	})

	t.Run("an issue's key that leaves the task no room is an error", func(t *testing.T) {
		over := strings.Repeat("A", 144) + "-1" // 146 bytes, which leaves the task 33, one under a cut id's 34
		if name, err := BesideBranch(over, 1, "a", 1, RoleTester); err == nil || name != "" || !strings.Contains(err.Error(), over) {
			t.Errorf("BesideBranch of a %d-byte key = %q, %v; want no name and an error naming the key", len(over), name, err)
		}
		if prefix, err := BesideFixPrefix(over, 1, "a", 1); err == nil || prefix != "" {
			t.Errorf("BesideFixPrefix of a %d-byte key = %q, %v; want an error", len(over), prefix, err)
		}
		if prefix, err := BesideTaskPrefix(over, 1, "a"); err == nil || prefix != "" {
			t.Errorf("BesideTaskPrefix of a %d-byte key = %q, %v; want an error", len(over), prefix, err)
		}
		// The control: a key one byte shorter leaves the task the 34 bytes a cut id needs, and
		// gives a name within GitHub's ref even for an id that must be cut.
		under := strings.Repeat("A", 143) + "-1"
		name := besideName(t, under, 1, plain255, 1234567890, Role(strings.Repeat("r", 32)))
		if part := partsOf(t, name)[2]; part != cutTask("", plain255) {
			t.Errorf("the task's part under a %d-byte key is %q, want the hash alone", len(under), part)
		}
		wellFormed(t, name)
	})

	t.Run("a name of any other form matches no task and breaks the form", func(t *testing.T) {
		at := func(task string) string { return "legion-beside/INFRA-1/1/" + task + "/fix-1/tester" }
		for _, branch := range []string{
			"",
			"legion/INFRA-1",
			"legion-beside/",
			"legion-beside/INFRA-1/1/a/fix-1",
			"legion-beside/INFRA-1/1/a/fix-1/tester/more",
			"legion-beside/INFRA-1/01/a/fix-1/tester",
			"legion-beside/INFRA-1/x/a/fix-1/tester",
			"legion-beside/INFRA-1/1/a/fix-0/tester",
			"legion-beside/INFRA-1/1/a/fix-+1/tester",
			"legion-beside/INFRA-1/1/a/fix-12345678901/tester",
			"legion-beside/INFRA-1/1/a/1/tester",
			"legion-beside/INFRA_1/1/a/fix-1/tester",
			"legion-beside/INFRA-1/1/a/fix-1/test_er",
			"legion-beside//1/a/fix-1/tester",
			"legion-beside/INFRA-1/1/a/fix-1/",
			"legion-beside/INFRA-1/1/a/fix-1/" + strings.Repeat("r", 33),
			"other/legion-beside/INFRA-1/1/a/fix-1/tester",
			at("a b"), at("a.b"), at(""), at("_"), at("_41"), at("_2e"), at("a_2"), at("a_"), at("__"), at("_xy"),
			at(strings.Repeat("a", roomOf("INFRA-1", 1)+1)),
			at(strings.Repeat("a", roomOf("INFRA-1", 1)-34) + "__" + strings.Repeat("ab", 15) + "a"),
			at(strings.Repeat("a", roomOf("INFRA-1", 1)-33) + "__" + strings.Repeat("ab", 16)),
		} {
			if _, _, task, _, _, ok := MatchBesideBranch(branch, append([]string{"a", "", "A", "a b", "_", "a.b"}, ids...)); ok {
				t.Errorf("MatchBesideBranch(%q) matched the task %q, want no beside branch", branch, task)
			}
			if err := CheckBesideBranch(branch); err == nil {
				t.Errorf("CheckBesideBranch(%q) = nil, want the part that breaks the form", branch)
			}
		}
		// IsBesideBranch reads the prefix alone.
		for _, branch := range []string{"", "legion/INFRA-1", "legion-besid", "other/legion-beside/INFRA-1/1/a/fix-1/tester"} {
			if IsBesideBranch(branch) {
				t.Errorf("IsBesideBranch(%q) = true, want false", branch)
			}
		}
		// The control: BranchIssue takes an issue's own branch.
		if issue, ok := BranchIssue("legion/INFRA-1"); !ok || issue != "INFRA-1" {
			t.Errorf("control: BranchIssue(%q) = %q, %t; want INFRA-1, true", "legion/INFRA-1", issue, ok)
		}
	})
}

// A task id whose escaping fits its room and one whose escaping is cut are never written alike, so
// the steps beside the fixes of two tasks never share a branch. The crafted id here is the one
// that met the long id while a single `_` marked a cut id: the bytes of the long id's escaping
// that the cut keeps, then the byte an escaping writes as `_` and the first two digits of that
// id's hash, then its other digits, each of which an escaping writes as it stands. The control is
// that meeting itself: the crafted id's part is the whole of that escaping, which is the name the
// long id had under the one-byte mark, and each name still matches its own id alone.
func TestACraftedTaskIdIsNoCutTaskId(t *testing.T) {
	const issue = "ACME-42"
	room := roomOf(issue, 1)
	// The long id's hash must begin with two decimal digits of a byte no escaping writes as it
	// stands: an escaping writes `_` and two uppercase hex digits, and a hash is lowercase, so a
	// letter there is no byte's escaping, and a byte in [A-Za-z0-9-] is written without the `_`.
	var long, digits string
	var escaped byte
	for n := 0; long == ""; n++ {
		if n == 1000 {
			t.Fatal("no id of the 1000 tried hashes to two decimal digits of an escaped byte")
		}
		id := strings.Repeat("a", room+1) + strconv.Itoa(n)
		sum := sha256.Sum256([]byte(id))
		hash := hex.EncodeToString(sum[:])[:32]
		b, err := strconv.ParseUint(hash[:2], 16, 8)
		if err != nil || hash[0] > '9' || hash[1] > '9' || besideByte(byte(b)) {
			continue
		}
		long, digits, escaped = id, hash, byte(b)
	}
	// crafted escapes to room bytes: the run a cut of one `_` kept (room - 33 of them), the byte
	// written `_` and the hash's first two digits, and the hash's other 30 digits.
	crafted := strings.Repeat("a", room-33) + string([]byte{escaped}) + digits[2:]

	longName := besideName(t, issue, 1, long, 1, RoleTester)
	craftedName := besideName(t, issue, 1, crafted, 1, RoleTester)
	if longName == craftedName {
		t.Fatalf("the cut id %q… and the crafted id %q… both give %q", long[:8], crafted[:8], longName)
	}
	if part, want := partsOf(t, longName)[2], cutTask(strings.Repeat("a", room-34), long); part != want {
		t.Errorf("the cut id is written %q, want %q", part, want)
	}
	if part, want := partsOf(t, craftedName)[2], strings.Repeat("a", room-33)+"_"+digits; part != want {
		t.Errorf("control: the crafted id is written %q, want %q, the cut id's part under a one-byte mark", part, want)
	}
	for name, want := range map[string]string{longName: long, craftedName: crafted} {
		if ref := "refs/heads/" + name; len(ref) > 255 {
			t.Errorf("%q is %d bytes, over GitHub's 255", ref, len(ref))
		}
		if checked, err := checkRefFormat(t, name); err != nil || checked != name {
			t.Errorf("git check-ref-format --branch %q = %q, %v; want the name taken as it is", name, checked, err)
		}
		if _, _, task, _, _, ok := MatchBesideBranch(name, []string{long, crafted}); !ok || task != want {
			t.Errorf("MatchBesideBranch(%q, both ids) = %q, %t; want the id it was made from", name, task, ok)
		}
	}
}

// The issue a branch beside a fix is of is read from its first part (BesideBranchIssue), for every
// name BesideBranch makes, a cut task's and a cut role's among them, and no issue is read from a
// name of any other form: a part too many or too few, no prefix, or a first part that is no
// issue's key.
func TestABesideBranchNamesItsIssue(t *testing.T) {
	long := strings.Repeat("é", 200)
	for _, c := range []struct {
		issue string
		task  string
		role  Role
	}{
		{"INFRA-1", "default", RoleImplementer},
		{"ACME-42", "a b", RoleTester},
		{"INFRA-5392", long, Role("a-role-of-more-than-thirty-two-bytes")},
	} {
		name := besideName(t, c.issue, 3, c.task, 1, c.role)
		if issue, ok := BesideBranchIssue(name); !ok || issue != c.issue {
			t.Errorf("BesideBranchIssue(%q) = %q, %t; want %q", name, issue, ok, c.issue)
		}
	}
	for _, branch := range []string{
		"", "legion/INFRA-1", "legion-beside/", "legion-beside/INFRA-1/1/a/fix-1",
		"legion-beside/INFRA-1/1/a/fix-1/tester/more", "legion-beside//1/a/fix-1/tester",
		"legion-beside/INFRA_1/1/a/fix-1/tester", "other/legion-beside/INFRA-1/1/a/fix-1/tester",
	} {
		if issue, ok := BesideBranchIssue(branch); ok {
			t.Errorf("BesideBranchIssue(%q) = %q, true; want no issue", branch, issue)
		}
	}
}

// A branch beside a fix is read back to its parts in one place (ParseBesideBranch, which
// CheckBesideBranch, MatchBesideBranch and BesideBranchIssue read through): a name BesideBranch
// makes, a cut task's and a cut role's among them, gives its issue, its generation, its task's part
// as written, its fix and its role's part, and a name that breaks the form gives no parts and an
// error naming the part that breaks it. Each bad row is the good name of the first row with one
// part broken, or with no prefix or a part too many or too few, so a check of one part taken out
// lets that part's rows through; and BesideBranchIssue, which read the issue's key and the count of
// parts alone, reads no issue from any of them.
func TestABesideBranchIsReadToItsPartsOrRefusedByThePartItBreaks(t *testing.T) {
	longTask, longRole := strings.Repeat("é", 200), Role("a-role-of-more-than-thirty-two-bytes")
	cutRole := hashed(string(longRole[:15]), string(longRole), 16)
	for _, c := range []struct {
		branch     string
		issue      string
		generation uint64
		task       string // the task's part as BesideBranch writes it
		fix        int
		role       Role // the role's part as BesideBranch writes it
	}{
		{"legion-beside/INFRA-1/1/a/fix-1/tester", "INFRA-1", 1, "a", 1, RoleTester},
		{besideName(t, "ACME-42", 12, "a b", 10, RoleArchitect), "ACME-42", 12, "a_20b", 10, RoleArchitect},
		{besideName(t, "INFRA-1", 18446744073709551615, "default", 1, RoleImplementer), "INFRA-1", 18446744073709551615, "default", 1, RoleImplementer},
		// INFRA-5392 at generation 3 leaves 169 bytes, 135 of them the cut escaping: 45 escapes, the
		// last one the first byte of an é, with the longest fix and a cut role.
		{besideName(t, "INFRA-5392", 3, longTask, 2147483647, longRole), "INFRA-5392", 3,
			cutTask(strings.Repeat("_C3_A9", 22)+"_C3", longTask), 2147483647, Role(cutRole)},
	} {
		issue, generation, task, fix, role, err := ParseBesideBranch(c.branch)
		if err != nil || issue != c.issue || generation != c.generation || task != c.task || fix != c.fix || role != c.role {
			t.Errorf("ParseBesideBranch(%q) = %q, %d, %q, %d, %q, %v; want %q, %d, %q, %d, %q", c.branch, issue, generation, task, fix, role, err,
				c.issue, c.generation, c.task, c.fix, c.role)
		}
	}

	// broken is the first row's name with its part at (0 the issue, 1 the generation, 2 the task's
	// part, 3 the fix's part, 4 the role's part) written as text.
	broken := func(at int, text string) string {
		parts := []string{"INFRA-1", "1", "a", "fix-1", "tester"}
		parts[at] = text
		return "legion-beside/" + strings.Join(parts, "/")
	}
	room := roomOf("INFRA-1", 1)
	for _, c := range []struct{ branch, says string }{
		{"", "does not start with legion-beside/"},
		{"legion/INFRA-1/1/a/fix-1/tester", "does not start with legion-beside/"},
		{"other/legion-beside/INFRA-1/1/a/fix-1/tester", "does not start with legion-beside/"},
		{"legion-beside/", "has 1 parts"},
		{"legion-beside/INFRA-1/1/a/fix-1", "has 4 parts"},
		{"legion-beside/INFRA-1/1/a/fix-1/tester/more", "has 6 parts"},
		{broken(0, ""), "the issue"},
		{broken(0, "INFRA_1"), "the issue"},
		{broken(0, "INFRA.1"), "the issue"},
		{broken(0, strings.Repeat("A", 144)+"-1"), "leave the task's part 33 bytes"},
		{broken(1, ""), "the generation"},
		{broken(1, "01"), "the generation"},
		{broken(1, "+1"), "the generation"},
		{broken(1, "x"), "the generation"},
		{broken(1, "18446744073709551616"), "the generation"},
		{broken(2, ""), "the task's part"},
		{broken(2, "a b"), "the task's part"},
		{broken(2, "a.b"), "the task's part"},
		{broken(2, "_"), "the task's part"},
		{broken(2, "a_2"), "the task's part"},
		{broken(2, "_41"), "the task's part"},
		{broken(2, "_2e"), "the task's part"},
		{broken(2, "__"), "the task's part"},
		{broken(2, strings.Repeat("a", room+1)), "the task's part"},
		{broken(2, strings.Repeat("a", room-34)+"__"+strings.Repeat("ab", 15)+"a"), "the task's part"},
		{broken(2, strings.Repeat("a", room-34)+"__"+strings.Repeat("AB", 16)), "the task's part"},
		{broken(2, strings.Repeat("a", room-33)+"__"+strings.Repeat("ab", 16)), "the task's part"},
		{broken(3, "1"), "the fix's part"},
		{broken(3, "fix-"), "the fix's part"},
		{broken(3, "fix-0"), "the fix's part"},
		{broken(3, "fix-01"), "the fix's part"},
		{broken(3, "fix-+1"), "the fix's part"},
		{broken(3, "fix-x"), "the fix's part"},
		{broken(3, "fix-12345678901"), "the fix's part"},
		{broken(4, ""), "the role's part"},
		{broken(4, "tester."), "the role's part"},
		{broken(4, "test_er"), "the role's part"},
		{broken(4, strings.Repeat("r", 33)), "the role's part"},
		{broken(4, cutRole[1:]), "the role's part"},
		{broken(4, cutRole[:len(cutRole)-1]), "the role's part"},
		{broken(4, cutRole[:16]+strings.Repeat("F", 16)), "the role's part"},
		{broken(4, "a.role-of-more-"+cutRole[15:]), "the role's part"},
	} {
		issue, generation, task, fix, role, err := ParseBesideBranch(c.branch)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("ParseBesideBranch(%q) = %v, want an error that says %q", c.branch, err, c.says)
		}
		if issue != "" || generation != 0 || task != "" || fix != 0 || role != "" {
			t.Errorf("ParseBesideBranch(%q) = %q, %d, %q, %d, %q beside its error, want no parts", c.branch, issue, generation, task, fix, role)
		}
		if issue, ok := BesideBranchIssue(c.branch); ok {
			t.Errorf("BesideBranchIssue(%q) = %q, true; want no issue from a name that breaks the form", c.branch, issue)
		}
	}
}
