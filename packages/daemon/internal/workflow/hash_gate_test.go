package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDispatchDigestDoesNotUpdateTheLegacyGate(t *testing.T) {
	t.Parallel()
	pool, apply := askRig(t)
	root := askRoot()
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 3,
		ApprovedVersion: new(2), ApprovedMark: record.EventMark{Seq: 7},
		Verdict: &record.GateVerdict{Version: 2, Current: true, Mark: record.EventMark{Seq: 7}}, ToldOpen: new(true)})
	before := gateState(t, pool, root.Key)
	apply("digest", intake.DispatchArtifact{Key: root.Key, ArtifactID: gateDoc, Kind: intake.DispatchArtifactDigest,
		Version: 3, Mark: record.EventMark{Seq: 10}, Verdict: new(false)})
	if after := gateState(t, pool, root.Key); !reflect.DeepEqual(after, before) {
		t.Fatalf("legacy gate changed: before %+v, after %+v", before, after)
	}
}

func assertNoticeCount(t *testing.T, pool *pgxpool.Pool, kind record.NoticeKind, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'notice' and payload->>'kind' = $1`, string(kind)).Scan(&got); err != nil {
		t.Fatalf("count notices of kind %s: %v", kind, err)
	}
	if got != want {
		t.Fatalf("outbox holds %d notices of kind %s, want %d", got, kind, want)
	}
}
