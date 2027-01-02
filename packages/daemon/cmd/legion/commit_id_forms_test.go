package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

// cifReviewLaunchEnv is a review launch's environment: an absolute workspace, a compiled Git
// executable (this test binary) and the recorded head and base ids under test.
func cifReviewLaunchEnv(t *testing.T, head, base string) workspaceProcess {
	t.Helper()
	git, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return workspaceProcess{environ: []string{
		reviewWorkspaceEnv + "=" + t.TempDir(),
		workspace.ReviewHeadEnv + "=" + head,
		workspace.ReviewBaseEnv + "=" + base,
		workspace.ReviewGitExecEnv + "=" + git,
	}}
}

func TestCommitIDFormsReviewLaunchReadsTheWholeHeadAndBaseOfEitherWidth(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			head, base := strings.Repeat("a", width), strings.Repeat("b", width)
			launch, err := readReviewLaunch(cifReviewLaunchEnv(t, head, base), true)
			if err != nil || launch.head != head || launch.base != base {
				t.Fatalf("readReviewLaunch(head %s, base %s) = head %q, base %q, %v; want both whole", head, base, launch.head, launch.base, err)
			}
			if id, named := launch.commit(false); id != head || named != "the recorded head "+head {
				t.Fatalf("the head read names %q as %q, want %s whole", id, named, head)
			}
			if id, named := launch.commit(true); id != base || named != "the base tip "+base {
				t.Fatalf("the base read names %q as %q, want %s whole", id, named, base)
			}
			// A head-only read does not need the base.
			if launch, err := readReviewLaunch(cifReviewLaunchEnv(t, head, ""), false); err != nil || launch.head != head {
				t.Fatalf("readReviewLaunch(head %s, no base) = %q, %v; want the head whole", head, launch.head, err)
			}
		})
	}
}

func TestCommitIDFormsReviewLaunchRefusesAPartOrMalformedID(t *testing.T) {
	t.Parallel()
	const good40, good64 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, bad := range []string{
		strings.Repeat("a", 39), strings.Repeat("a", 41), strings.Repeat("b", 63), strings.Repeat("b", 65),
		strings.Repeat("A", 40), strings.Repeat("B", 64), strings.Repeat("g", 64), good64 + "\n", good64[:40] + " ",
	} {
		headWant := fmt.Sprintf("review-read cannot use %s: it is %q. Expected the full ID of the recorded pull request head from the review launch", workspace.ReviewHeadEnv, bad)
		if _, err := readReviewLaunch(cifReviewLaunchEnv(t, bad, good64), true); err == nil || err.Error() != headWant {
			t.Errorf("readReviewLaunch(head %q) = %v, want %q", bad, err, headWant)
		}
		baseWant := fmt.Sprintf("review-read cannot use %s: it is %q. Expected the full ID of the pull request's base tip from the review launch", workspace.ReviewBaseEnv, bad)
		for _, head := range []string{good40, good64} {
			if _, err := readReviewLaunch(cifReviewLaunchEnv(t, head, bad), true); err == nil || err.Error() != baseWant {
				t.Errorf("readReviewLaunch(head %s, base %q) = %v, want %q", head, bad, err, baseWant)
			}
		}
	}
	// An all-zero id is a whole id of its width (commitid.Valid); the 64-digit one is read as the 40-digit one is.
	for _, width := range []int{40, 64} {
		zero := strings.Repeat("0", width)
		launch, err := readReviewLaunch(cifReviewLaunchEnv(t, zero, zero), true)
		if err != nil || launch.head != zero || launch.base != zero {
			t.Errorf("readReviewLaunch(all-zero %d digits) = %+v, %v; want it read whole, as the other width is", width, launch, err)
		}
	}
}

// The diff reader pairs the base with the head, and the previous head with both: an id of the other
// width is refused with the whole ids named, before any Git runs.
func TestCommitIDFormsReviewDiffRefusesIDsOfTwoWidths(t *testing.T) {
	t.Parallel()
	a40, a64 := strings.Repeat("a", 40), strings.Repeat("a", 64)
	b40, b64 := strings.Repeat("b", 40), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, head, base, previous, want string
	}{
		{name: "base 40, head 64", head: a64, base: b40,
			want: fmt.Sprintf("review needs full base and head commit IDs of one object format, got %q and %q", b40, a64)},
		{name: "base 64, head 40", head: a40, base: b64,
			want: fmt.Sprintf("review needs full base and head commit IDs of one object format, got %q and %q", b64, a40)},
		{name: "head and base 64, previous 40", head: a64, base: b64, previous: strings.Repeat("c", 40),
			want: fmt.Sprintf("review needs a full previous commit ID of the head's object format, got %q", strings.Repeat("c", 40))},
		{name: "head and base 40, previous 64", head: a40, base: b40, previous: strings.Repeat("c", 64),
			want: fmt.Sprintf("review needs a full previous commit ID of the head's object format, got %q", strings.Repeat("c", 64))},
		{name: "head and base 64, previous 63", head: a64, base: b64, previous: strings.Repeat("c", 63),
			want: fmt.Sprintf("review needs a full previous commit ID of the head's object format, got %q", strings.Repeat("c", 63))},
		{name: "head and base 64, previous upper case", head: a64, base: b64, previous: strings.Repeat("C", 64),
			want: fmt.Sprintf("review needs a full previous commit ID of the head's object format, got %q", strings.Repeat("C", 64))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"legion", "review-read", "diff"}
			if tc.previous != "" {
				args = append(args, tc.previous)
			}
			var out, errs bytes.Buffer
			code := runIn(t.Context(), args, &out, &errs, cifReviewLaunchEnv(t, tc.head, tc.base))
			if code == 0 || out.Len() != 0 || !strings.Contains(errs.String(), "diff the recorded head "+tc.head+" in ") ||
				!strings.Contains(errs.String(), tc.want) {
				t.Fatalf("legion review-read diff = exit %d, stdout %q, stderr %q; want a refusal naming %q", code, out.String(), errs.String(), tc.want)
			}
		})
	}
}
