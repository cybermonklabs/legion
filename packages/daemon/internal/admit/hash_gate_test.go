package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestReadmissionDoesNotCopyLegacyHashVerdicts(t *testing.T) {
	t.Parallel()
	m10 := record.EventMark{Seq: 10, At: fixedNow.Add(-2 * time.Hour)}
	m20 := record.EventMark{Seq: 20, At: fixedNow.Add(-time.Hour)}
	verdict := func(version int, current bool) *record.GateVerdict {
		return &record.GateVerdict{Version: version, Current: current, Digest: "sha256:content", Mark: m20}
	}

	t.Run("handover", func(t *testing.T) {
		hash := func(latest int, at *record.GateVerdict, told *bool) record.DesignGate {
			return record.DesignGate{Issue: carryRoot, ArtifactID: carryRootDoc, LatestVersion: latest, ApprovedVersion: new(7),
				ApprovedMark: m10, ApprovedDigest: "sha256:approved", Verdict: at, ToldOpen: told}
		}
		for _, tc := range []struct {
			name string
			old  record.DesignGate
		}{
			{"current for a later version", hash(8, verdict(8, true), new(true))},
			{"not current for a later version", hash(8, verdict(8, false), new(false))},
			{"latest version owes its digest", hash(9, verdict(8, true), new(true))},
			{"version mode", hash(7, nil, nil)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
				seedCarry(t, pool, nil, tc.old)
				var old record.DesignGate
				inTx(t, pool, func(tx pgx.Tx) {
					gates, err := record.NewStore().GatesOf(context.Background(), tx, carryRoot)
					if err != nil || len(gates) != 1 {
						t.Fatalf("the old root's gates = %#v, %v; want its one spec step", gates, err)
					}
					old = gates[record.DesignStepSpec]
				})
				if !reflect.DeepEqual(old.Verdict, tc.old.Verdict) || !reflect.DeepEqual(old.ToldOpen, tc.old.ToldOpen) ||
					old.ApprovedDigest != tc.old.ApprovedDigest || old.Carried {
					t.Fatalf("the old root's step reads %#v, want it as written: %#v", old, tc.old)
				}

				handOver(t, pool, admission)

				if gates := childGates(t, pool); len(gates) != 0 {
					t.Fatalf("the replacement root's legacy gates = %#v; want none", gates)
				}
				if after := storedGate(t, pool, carryRoot); !reflect.DeepEqual(*after, old) {
					t.Fatalf("the original legacy row changed: %#v; want %#v", after, old)
				}
			})
		}
	})
}
