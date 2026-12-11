package heldstore

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/store"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The actual held command restores three-copy archives onto a three-member authenticated target
// and completes a real postcheck. Losing a record or adding a write after the immediate content
// proof must instead stop that same production callback, retain the signed change/id account,
// fence release/new-epoch/ordinary restore, and allow an intent-owned store restore-restart in
// the same journal to recover and discharge the fence.
func TestAHeldStorePostcheckVerifiesRealThreeCopyArchives(t *testing.T) {
	for _, fault := range []string{"exact records", "lost records", "extra write"} {
		t.Run(fault, func(t *testing.T) {
			h := startHeldStore(t)
			const bucket = bus.InterestBucket
			const name = "KV_" + bucket
			source := testnats.StartCluster(t, 3)
			run := archivesOn(t, h.fake, map[string]int{name: 3}, source.URL(), 3)
			op := writerhold.NewOperator(h.hub, h.host)
			var changed error
			plant := &atLine{line: `"event":"` + store.RestoreEvent + `","store":"` + name + `"`, do: func() {
				if fault == "exact records" {
					return
				}
				nc, err := h.s.ConnectOperator(h.ctx)
				if err != nil {
					changed = err
					return
				}
				defer nc.Close()
				if fault == "extra write" {
					js, err := nc.JetStream(testnats.MaxWait(t))
					if err != nil {
						changed = err
						return
					}
					_, changed = js.Publish("$KV."+bucket+".hold.barrier", []byte("unexpected write after restore"))
					return
				}
				// STREAM.UPDATE cannot plant a lost record without drifting from T_r's config:
				// restore strips _nats.* via bus.OwnMetadata and nats-server's STREAM.RESTORE
				// leaves _nats.req.level absent, whereas every STREAM.UPDATE unconditionally
				// writes _nats.req.level="0" (and KV_envoy_interests uses DiscardNew, so
				// lowering MaxMsgs alone would not evict). Temporarily allow the auth-service
				// static user on member 0 to send STREAM.PURGE {"seq":2}, which physically
				// evicts sequence 1 while keeping LastSeq=3 and T_r's exact api.StreamConfig.
				mgr, err := jsm.New(nc, jsm.WithTimeout(30*time.Second))
				if err != nil {
					changed = err
					return
				}
				stream, err := mgr.LoadStream(name)
				if err != nil {
					changed = err
					return
				}
				before, err := stream.LatestInformation()
				if err != nil {
					changed = err
					return
				}
				if err := purgeSequenceOne(t, h.s.Cluster.Servers[0], h.s.Keys, name); err != nil {
					changed = err
					return
				}
				after, err := stream.Information()
				if err != nil {
					changed = fmt.Errorf("read %s after purge: %w", name, err)
					return
				}
				if after.State.LastSeq != 3 || after.State.FirstSeq <= 1 || after.State.Msgs != 2 {
					changed = fmt.Errorf("purge did not evict sequence 1 while keeping last_seq 3: state=%+v", after.State)
					return
				}
				if !reflect.DeepEqual(before.Config, after.Config) {
					changed = fmt.Errorf("purge drifted %s api.StreamConfig: before=%+v after=%+v", name, before.Config, after.Config)
				}
			}}
			code, stdout, stderr := h.restoreWith(h.deps(op), plant, run, "--probe-token-file", h.hub.ProbeTokenFile)
			if !plant.ran || changed != nil {
				t.Fatalf("plant %s after the immediate verification: ran %v, error %v", fault, plant.ran, changed)
			}
			if fault == "exact records" {
				d := h.journal(h.row().HoldID)
				if code != 0 || !d.Complete || !strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
					t.Fatalf("control: exact three-copy archives failed the held postcheck: %d\n%s%s", code, stdout, stderr)
				}
				info := h.streamInfo(name)
				if info.Config.Replicas != 3 || info.State.LastSeq != 3 || info.State.Msgs != 3 {
					t.Fatalf("control did not restore three actual copies with their records: %+v", info)
				}
				return
			}
			want := "missing unexpired original record at sequence 1"
			if fault == "extra write" {
				want = "last_seq 4, and its archive's is 3"
			}
			if code != 1 || !strings.Contains(stderr, want) || strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
				t.Fatalf("postcheck missed %s or printed completion: %d\n%s%s", fault, code, stdout, stderr)
			}
			id := h.row().HoldID
			d := h.journal(id)
			stop := d.Ops[len(d.Ops)-1]
			if d.Complete || stop.State != holdrecord.StateStop || !strings.Contains(stop.Outputs["reason"], want) {
				t.Fatalf("verification failure was not recorded: %+v", d)
			}
			for _, stream := range store.BackedUpStores() {
				newID := h.streamInfo(stream).Config.Metadata[bus.StreamIDMetadataKey]
				if newID == "" || !strings.Contains(stop.Outputs["left"], stream+" restored under the new stream id "+newID) ||
					!strings.Contains(stop.Outputs["left"], stream+" restored with 0 writes") {
					t.Fatalf("postcheck failure lost %s's id/change account: %+v", stream, stop)
				}
			}
			h.requireReleaseRefused(id)
			operator := h.deps(writerhold.NewOperator(h.hub, h.host))
			if code, _, stderr := h.newEpoch(operator, id); code == 0 || !strings.Contains(stderr, "unresolved") {
				t.Fatalf("new-epoch after postcheck failure = %d, want fenced refusal: %s", code, stderr)
			}
			if code, _, stderr := h.restore(operator, run, "--hold", id); code == 0 || !strings.Contains(stderr, "unresolved") {
				t.Fatalf("ordinary restore after postcheck failure = %d, want fenced refusal: %s", code, stderr)
			}
			code, stdout, stderr = h.restoreRestart(operator, run, id)
			if code != 0 || !strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
				t.Fatalf("owned restore-restart after %s postcheck failure = %d:\n%s%s", fault, code, stdout, stderr)
			}
			d = h.journal(id)
			if !d.Complete || holdrecord.UnresolvedRestore(d.Ops) {
				t.Fatalf("restart after %s did not discharge journal: %+v", fault, d)
			}
			info := h.streamInfo(name)
			if info.Config.Replicas != 3 || info.State.LastSeq != 3 || info.State.Msgs != 3 {
				t.Fatalf("restarted three-copy %s missing verified records: %+v", name, info)
			}
			h.s.Release(t, id)
		})
	}
}

// purgeSequenceOne physically evicts sequence 1 from stream without updating its stream config
// by temporarily expanding the callout service's static user permissions on member to allow
// STREAM.PURGE for stream, sending {"seq":2}, and reloading member's original configuration.
func purgeSequenceOne(t *testing.T, member *testnats.Server, keys testnats.CalloutKeys, stream string) (err error) {
	t.Helper()
	origConfig := member.Config(t)
	serviceEntry := fmt.Sprintf(
		"{ nkey: %q, permissions: { publish: { allow: [%q] }, subscribe: { allow: [%q] } } }",
		keys.ServicePublic, "$SYS._INBOX.>", "$SYS.REQ.USER.AUTH",
	)
	purgeEntry := fmt.Sprintf(
		"{ nkey: %q, permissions: { publish: { allow: [%q, %q] }, subscribe: { allow: [%q, %q] } } }",
		keys.ServicePublic, "$SYS._INBOX.>", "$JS.API.STREAM.PURGE."+stream, "$SYS.REQ.USER.AUTH", "_INBOX.>",
	)
	reloadedConfig := strings.Replace(origConfig, serviceEntry, purgeEntry, 1)
	if reloadedConfig == origConfig {
		return fmt.Errorf("server config did not contain auth service user entry")
	}
	if err := member.Reload(t, reloadedConfig); err != nil {
		return fmt.Errorf("reload member %s with purge grant: %w", member.Name(), err)
	}
	defer func() {
		if rerr := member.Reload(t, origConfig); rerr != nil && err == nil {
			err = fmt.Errorf("restore member %s config: %w", member.Name(), rerr)
		}
	}()
	purgeNC, err := testnats.ConnectSeed(t, member.URL(), keys.ServiceSeed)
	if err != nil {
		return fmt.Errorf("connect static user for purge: %w", err)
	}
	defer purgeNC.Close()
	purgeJS, err := purgeNC.JetStream(testnats.MaxWait(t))
	if err != nil {
		return err
	}
	if err := purgeJS.PurgeStream(stream, &nats.StreamPurgeRequest{Sequence: 2}); err != nil {
		return fmt.Errorf("purge sequence 1 from %s: %w", stream, err)
	}
	return nil
}
