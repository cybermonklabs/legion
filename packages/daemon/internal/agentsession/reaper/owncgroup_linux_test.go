package reaper

import (
	"os"
	"slices"
	"testing"
)

func TestCgroupDirsForJoinsOnlyMountsThatShowTheCgroup(t *testing.T) {
	t.Parallel()
	const (
		hostTree   = "35 24 0:30 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime shared:9 - cgroup2 cgroup2 rw,nsdelegate\n"
		remoteTree = "612 600 0:30 / /dev/cgroup ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup2 rw\n"
	)
	for _, tc := range []struct {
		name, membership, mountinfo string
		want                        []string
	}{{
		name:       "the runner's tree at /sys/fs/cgroup",
		membership: "0::/system.slice/hosted-compute-agent.service\n",
		mountinfo:  hostTree,
		want:       []string{"/sys/fs/cgroup/system.slice/hosted-compute-agent.service"},
	}, {
		name:       "a remote action's tree at /dev/cgroup and nothing at /sys/fs/cgroup",
		membership: "0::/\n",
		mountinfo:  "600 1 0:50 / / rw - overlay overlay rw\n" + remoteTree,
		want:       []string{"/dev/cgroup"},
	}, {
		name:       "a mount rooted at an ancestor",
		membership: "0::/kubepods/pod1/ctr\n",
		mountinfo:  "40 24 0:30 /kubepods /mnt/cg rw - cgroup2 cgroup2 rw\n",
		want:       []string{"/mnt/cg/pod1/ctr"},
	}, {
		name:       "a mount rooted at the cgroup itself",
		membership: "0::/kubepods/pod1/ctr\n",
		mountinfo:  "40 24 0:30 /kubepods/pod1/ctr /mnt/own rw - cgroup2 cgroup2 rw\n",
		want:       []string{"/mnt/own"},
	}, {
		name:       "a covered mount is still listed, so every candidate is pinned and checked",
		membership: "0::/\n",
		mountinfo:  hostTree + remoteTree,
		want:       []string{"/sys/fs/cgroup", "/dev/cgroup"},
	}, {
		name:       "the same directory twice is one candidate",
		membership: "0::/a\n",
		mountinfo:  hostTree + hostTree,
		want:       []string{"/sys/fs/cgroup/a"},
	}, {
		name:       "an escaped mount point",
		membership: "0::/a\n",
		mountinfo:  `41 24 0:30 / /run/with\040space rw - cgroup2 cgroup2 rw` + "\n",
		want:       []string{"/run/with space/a"},
	}, {
		name:       "a mount point with a nonbreaking space, which the kernel does not escape",
		membership: "0::/a\n",
		mountinfo:  "41 24 0:30 / /run/non\u00a0breaking rw - cgroup2 cgroup2 rw\n",
		want:       []string{"/run/non\u00a0breaking/a"},
	}, {
		name:       "cgroup v1 lines beside the unified one",
		membership: "12:memory:/elsewhere\n0::/a\n",
		mountinfo:  "30 24 0:27 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n" + hostTree,
		want:       []string{"/sys/fs/cgroup/a"},
	}, {
		name:       "a root whose name only extends into the path is not its ancestor",
		membership: "0::/kubepods/x\n",
		mountinfo:  "40 24 0:30 /kube /mnt/cg rw - cgroup2 cgroup2 rw\n",
	}, {
		name:       "a mount above the namespace's root shows nothing nameable",
		membership: "0::/\n",
		mountinfo:  "40 24 0:30 /.. /mnt/cg rw - cgroup2 cgroup2 rw\n",
	}, {
		name:       "no cgroup v2 mount",
		membership: "0::/a\n",
		mountinfo:  "30 24 0:27 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n31 24 0:28 / /sys/fs/cgroup rw - tmpfs tmpfs rw\n",
	}, {
		name:       "a cgroup outside the namespace",
		membership: "0::/../sibling\n",
		mountinfo:  hostTree,
	}, {
		name:       "no unified membership",
		membership: "12:memory:/a\n",
		mountinfo:  hostTree,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := cgroupDirsFor(tc.membership, tc.mountinfo)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("named %q; want a refusal", got)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// The executor's shared scope records this identity, so wherever these tests run — a remote
// action, Bazel's linux-sandbox or a dev pod — the kernel must give it by some route, and every
// other route that answers here must answer the same number.
func TestReadOwnCgroupAgreesWithEveryRouteThatAnswers(t *testing.T) {
	t.Parallel()
	own, err := ReadOwnCgroup()
	if err != nil {
		t.Fatalf("no route gave this process's cgroup: %v", err)
	}
	t.Logf("cgroup %d, read via %s", own.ID, own.Via)
	answered := 0
	if id, err := PidfdCgroupID(os.Getpid()); err != nil {
		t.Logf("the pidfd route does not answer here: %v", err)
	} else {
		answered++
		if id != own.ID {
			t.Errorf("PIDFD_GET_INFO gave cgroup %d; ReadOwnCgroup gave %d via %s", id, own.ID, own.Via)
		}
	}
	dirs, err := ownCgroupDirs()
	if err != nil {
		t.Logf("no mount shows this process's cgroup: %v", err)
	}
	for _, dir := range dirs {
		id, err := memberCgroupID(dir)
		if err != nil {
			t.Logf("%s does not answer: %v", dir, err)
			continue
		}
		answered++
		if id != own.ID {
			t.Errorf("%s is cgroup %d; ReadOwnCgroup gave %d via %s", dir, id, own.ID, own.Via)
		}
	}
	if answered == 0 {
		t.Fatalf("ReadOwnCgroup answered %d via %s, but no route answers when asked directly", own.ID, own.Via)
	}
}
