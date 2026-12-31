package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestTheReleaserRecordsTheClusterItsBootRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	read := func(cluster string) *string { return &cluster }
	for _, tc := range []struct {
		name    string
		cluster *string
		want    string
	}{
		{name: "read", cluster: read("crd-a/legion"), want: "crd-a/legion"},
		{name: "read none", cluster: read(""), want: ""},
		{name: "no Kubernetes runtime", want: ""},
	} {
		s := &supervision{cfg: config.Config{Project: "LEGION"}, plan: plan{project: "legion", cluster: tc.cluster},
			supervisor: &supervisor{}, log: quietLogger()}
		release, _, err := newProjectReleaser(s, st, nil).store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
		if err != nil || release.Cluster != tc.want {
			t.Fatalf("%s: the release recorded cluster %q (%v), want %q", tc.name, release.Cluster, err, tc.want)
		}
	}
}
