package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func seedRunningRoot(t *testing.T, store *Store, generation int) {
	t.Helper()
	seedRunningRootAt(t, store, generation, phase.Implementing)
}

const keptPodProject = "infra"

func keptPodStore(t *testing.T) *Store {
	t.Helper()
	s := migratedStore(t)
	putKeptPodIssue(t, s, "INFRA-945", "A")
	return s
}

func putKeptPodIssue(t *testing.T, s *Store, key, rank string) {
	t.Helper()
	putRunIssue(t, s, record.Issue{Key: key, Tree: key, Project: claim.ProjectOfKey(key), Title: "root", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: rank, LastDispatchSeq: 1})
}

func podDisks(t *testing.T, s *Store, issue string) []string {
	t.Helper()
	return rowsAsText(t, s, `select pod_uid || '/'
		|| to_char(kept_since at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') || '/'
		|| case when holds_earlier_work then 'marked' else 'unmarked' end
		from issue_pod_disks where issue = '`+issue+`' order by pod_uid`)
}

func keptVolume(made time.Time) string { return made.UTC().Format(time.RFC3339) }

func wantPodDisks(t *testing.T, s *Store, issue, when string, want []string, other ...string) {
	t.Helper()
	if got := podDisks(t, s, issue); !slices.Equal(got, want) {
		t.Fatalf("%s the disks of the pods of %s are %v, want %v", when, issue, got, want)
	}
	read := func(pod string, marked bool) {
		t.Helper()
		if holds, err := s.PodHoldsEarlierWork(context.Background(), issue, pod); err != nil || holds != marked {
			t.Fatalf("%s the read of whether the disk of %s of %s holds work from before it answered %t (%v), want %t", when, pod, issue, holds, err, marked)
		}
	}
	for _, row := range want {
		pod, _, _ := strings.Cut(row, "/")
		read(pod, strings.HasSuffix(row, "/marked"))
	}
	for _, pod := range other {
		read(pod, false)
	}
}

func TestEachPodOfAKeptVolumeIsMarkedWhereAnEarlierPodOfTheIssueMountedIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := keptPodStore(t)
	putKeptPodIssue(t, s, "INFRA-946", "B")
	first := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	second := first.Add(3 * time.Hour)
	starts := func(issue, pod string, kept time.Time) {
		t.Helper()
		if err := s.StartKeptPod(ctx, keptPodProject, issue, pod, kept); err != nil {
			t.Fatalf("a role's start in %s of %s, on the kept volume made %s: %v", pod, issue, kept, err)
		}
	}
	starts("INFRA-945", "pod-a", first)
	starts("INFRA-945", "pod-a", first)
	wantPodDisks(t, s, "INFRA-945", "after two starts in the first pod of a volume,", []string{"pod-a/" + keptVolume(first) + "/unmarked"})
	starts("INFRA-945", "pod-b", first)
	starts("INFRA-945", "pod-c", second)
	starts("INFRA-946", "pod-x", first)
	wantPodDisks(t, s, "INFRA-945", "after the starts in the next pods,", []string{
		"pod-a/" + keptVolume(first) + "/unmarked",
		"pod-b/" + keptVolume(first) + "/marked",
		"pod-c/" + keptVolume(second) + "/unmarked",
	})
	wantPodDisks(t, s, "INFRA-946", "after a start in a pod of another issue,", []string{"pod-x/" + keptVolume(first) + "/unmarked"})
	starts("INFRA-945", "pod-b", first)
	wantPodDisks(t, s, "INFRA-945", "after a later start in the marked pod,", []string{
		"pod-a/" + keptVolume(first) + "/unmarked",
		"pod-b/" + keptVolume(first) + "/marked",
		"pod-c/" + keptVolume(second) + "/unmarked",
	})
}

func TestAKeptPodIsRecordedOnlyForAnIssueItsProjectRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := keptPodStore(t)
	putKeptPodIssue(t, s, "OTHER-8", "A")
	kept := time.Date(2026, 11, 23, 9, 30, 0, 0, time.UTC)
	if err := s.StartKeptPod(ctx, "legion", "INFRA-945", "pod-of-legions-spawn", kept); err != nil {
		t.Fatalf("legion's start in a pod of INFRA-945: %v", err)
	}
	for _, issue := range []string{"OTHER-8", "NOBODY-3"} {
		if err := s.StartKeptPod(ctx, keptPodProject, issue, "pod-of-infras-spawn", kept); err != nil {
			t.Fatalf("INFRA's start in a pod of %s: %v", issue, err)
		}
		wantPodDisks(t, s, issue, "after INFRA's start,", nil, "pod-of-infras-spawn")
	}
	for _, refused := range []struct {
		what, project, pod string
		kept               time.Time
	}{
		{"a start that named no project", "", "pod-after-the-release", kept},
		{"a start that named no pod", keptPodProject, "", kept},
		{"a start that named no creation of the Sandbox", keptPodProject, "pod-after-the-release", time.Time{}},
	} {
		if err := s.StartKeptPod(ctx, refused.project, "INFRA-945", refused.pod, refused.kept); err == nil {
			t.Fatalf("%s was answered nil, want it refused", refused.what)
		}
	}
	wantPodDisks(t, s, "INFRA-945", "after the starts that are not INFRA's and the refused starts,", nil,
		"pod-of-legions-spawn", "pod-after-the-release")

	if err := s.StartKeptPod(ctx, keptPodProject, "INFRA-945", "pod-after-the-release", kept); err != nil {
		t.Fatalf("INFRA's start in a pod of INFRA-945: %v", err)
	}
	wantPodDisks(t, s, "INFRA-945", "after INFRA's start,", []string{"pod-after-the-release/" + keptVolume(kept) + "/unmarked"}, "pod-of-legions-spawn")
}

func TestTheDisksOfAnIssuesPodsStayRecordedUntilTheIssuesWorkIsOver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := keptPodStore(t)
	seedRunningRoot(t, s, 1)
	kept := time.Date(2026, 11, 23, 9, 30, 0, 0, time.UTC)
	starts := func(project, issue, pod string) {
		t.Helper()
		if err := s.StartKeptPod(ctx, project, issue, pod, kept); err != nil {
			t.Fatalf("a role's start in %s of %s: %v", pod, issue, err)
		}
	}
	starts(keptPodProject, "INFRA-945", "pod-a")
	starts(keptPodProject, "INFRA-945", "pod-b")
	starts("legion", rootIssue, "pod-a")
	starts("legion", rootIssue, "pod-b")
	both := []string{"pod-a/" + keptVolume(kept) + "/unmarked", "pod-b/" + keptVolume(kept) + "/marked"}
	wantPodDisks(t, s, "INFRA-945", "after the starts,", both)

	for range 2 {
		if err := s.DeleteIssuePodDisks(ctx, "INFRA-945"); err != nil {
			t.Fatalf("delete the record of the disks of the pods of INFRA-945: %v", err)
		}
		wantPodDisks(t, s, "INFRA-945", "after the issue's work is over,", nil, "pod-a", "pod-b")
		wantPodDisks(t, s, rootIssue, "after the work of another issue is over,", both)
	}
}
