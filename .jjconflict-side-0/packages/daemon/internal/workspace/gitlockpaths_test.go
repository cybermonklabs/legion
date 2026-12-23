package workspace

import (
	"slices"
	"strings"
	"testing"
)

// All 22 rows (P1–P13 and C1–C9) are adversarial synthetic inputs, not captured git or jj fixtures.

func TestLockPathsReadEachCaptureOfAReport(t *testing.T) {
	t.Parallel()
	git := lockReport{"Unable to create '", "': File exists"}
	jj := lockReport{"The lockfile at '", "' might need manual deletion"}
	for _, tc := range []struct {
		name   string
		output string
		report lockReport
		want   []string
	}{
		{"P1", "fatal: not a git repository", git, nil},
		{"P2", "fatal: Unable to create '", git, nil},
		{"P3", "fatal: Unable to create '/a': Permission denied", git, nil},
		{"P4", "Unable to create '': File exists.", git, nil},
		{"P5", "Unable to create '': File exists.': File exists.", git, []string{"': File exists."}},
		{"P6", "Unable to create '/a': File exists. Unable to create '/b': File exists.", git, []string{"/a", "/b"}},
		{"P7", "Unable to create '/a\nb': File exists.", git, []string{"/a\nb"}},
		{"P8", "Unable to create '/a\r\nb': File exists.\r\n", git, []string{"/a\r\nb"}},
		{"P9", "fatal: Unable to create '/cut off\nerror: Unable to create '/a': File exists.", git, []string{"/cut off\nerror: Unable to create '/a"}},
		{"P10", "Unable to create '/a': File exists. Unable to create '/b", git, []string{"/a"}},
		{"P11", "The lockfile at '/a' might need manual deletion.", jj, []string{"/a"}},
		{"P12", "The lockfile at '/a' might need manual deletion.", git, nil},
		{"P13", "Unable to create '🙂/é': File exists.", git, []string{"🙂/é"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := lockPaths(tc.output, tc.report); !slices.Equal(got, tc.want) {
				t.Errorf("lockPaths = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLockCandidatesTryTheCaptureThenEachSuffix(t *testing.T) {
	t.Parallel()
	const gitOpening = "Unable to create '"
	const jjOpening = "The lockfile at '"
	belowLimit := strings.Repeat("x", 4095)
	atLimit := strings.Repeat("x", 4096)
	gitSuffixes := make([]string, 228)
	for i := range gitSuffixes {
		gitSuffixes[i] = strings.Repeat(gitOpening, len(gitSuffixes)-1-i) + "a"
	}
	jjSuffixes := make([]string, 241)
	for i := range jjSuffixes {
		jjSuffixes[i] = strings.Repeat(jjOpening, len(jjSuffixes)-1-i) + "a"
	}
	for _, tc := range []struct {
		name       string
		capture    string
		opening    string
		want       []string
		firstBytes int
	}{
		{"C1", "/a/index.lock", gitOpening, []string{"/a/index.lock"}, 0},
		{"C2", "/x Unable to create '/y Unable to create '/z", gitOpening, []string{"/x Unable to create '/y Unable to create '/z", "/y Unable to create '/z", "/z"}, 0},
		{"C3", "/x Unable to create '", gitOpening, []string{"/x Unable to create '"}, 0},
		{"C4", belowLimit, gitOpening, []string{belowLimit}, 0},
		{"C5", atLimit, gitOpening, nil, 0},
		{"C6", atLimit + gitOpening + "/lock", gitOpening, []string{"/lock"}, 0},
		{"C7", strings.Repeat(gitOpening, 10000) + "a", gitOpening, gitSuffixes, 4087},
		{"C8", strings.Repeat(jjOpening, 10000) + "a", jjOpening, jjSuffixes, 4081},
		{"C9", strings.Repeat("é", 2048), gitOpening, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := lockCandidates(tc.capture, tc.opening)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("lockCandidates = %q, want %q", got, tc.want)
			}
			if tc.firstBytes != 0 && len(got[0]) != tc.firstBytes {
				t.Errorf("the first candidate has %d bytes, want %d", len(got[0]), tc.firstBytes)
			}
			for i, candidate := range got {
				if len(candidate) >= 4096 {
					t.Errorf("candidate %d has %d bytes, want fewer than 4096", i, len(candidate))
				}
			}
		})
	}
}
