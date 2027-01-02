//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *restoreStand) startsRepair(t *testing.T, ctx context.Context, hub string, more ...string) (c *exec.Cmd, out, errout *bytes.Buffer) {
	t.Helper()
	c = exec.CommandContext(ctx, cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"}),
		slices.Concat([]string{"session", "repair"}, more, []string{"--servers", hub, "--sign-in-url", s.signIn, "--token-file", s.token, "--operator-token-file", s.operator})...)
	out, errout = &bytes.Buffer{}, &bytes.Buffer{}
	c.Stdout, c.Stderr = out, errout
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	return c, out, errout
}

func (s *restoreStand) runsRepair(t *testing.T, name string, bound time.Duration, hub string, more ...string) (string, int, time.Duration) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), bound)
	defer stop()
	began := time.Now()
	c, out, errout := s.startsRepair(t, ctx, hub, more...)
	_ = c.Wait()
	took := time.Since(began).Round(time.Millisecond)
	t.Logf("RESULT %s: repair %s: exit %d after %s: %s", name, strings.Join(more, " "), c.ProcessState.ExitCode(), took, oneLine(out.String()))
	t.Logf("%s: progress: %.3000s", name, oneLine(errout.String()))
	return out.String(), c.ProcessState.ExitCode(), took
}

func (s *restoreStand) damages(t *testing.T, id string) {
	t.Helper()
	if _, err := s.js.Publish(movesRecords+id, []byte("{")); err != nil {
		t.Fatal(err)
	}
}

func (s *restoreStand) rawRecord(t *testing.T, id string) string {
	t.Helper()
	stored, err := s.js.GetLastMsg("KV_"+native.TransfersBucket, movesRecords+id)
	if err != nil {
		return err.Error()
	}
	return string(stored.Data)
}

func TestZALetterWhileTheConsumerChanges(t *testing.T) {
	s := newRestoreStand(t, newMoveStand(t))
	s.at("").KeepsLists(t)
	for _, name := range []string{"changing", "quiet"} {
		s.loses(t, name, "legacy", 0, "")
		s.damages(t, "ses_"+name)
	}
	if _, err := s.js.KeyValue(consumernames.SessionBucket); err != nil {
		if _, err := s.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: consumernames.SessionBucket}); err != nil {
			t.Fatal(err)
		}
	}
	fixed, _ := bus.SessionConsumerName("ses_changing")
	s.at("ses_changing").Put(t, consumernames.SessionBucket, consumernames.Record{
		Key: "ses_changing", Current: fixed + "-2", Op: &consumernames.Op{Kind: consumernames.OpDelete, ReservedAt: time.Now(), Old: fixed + "-2"},
	})
	out, code, _ := s.runsRepair(t, "while its consumer changes", 8*time.Minute, s.moveStand.hub, "ses_changing")
	if code != 0 || !strings.Contains(out, "may never have been sent") {
		t.Errorf("while its consumer changes the repair ended with %d and names no letter:\n%s", code, out)
	}
	out, code, _ = s.runsRepair(t, "without a consumer", 8*time.Minute, s.moveStand.hub, "ses_quiet")
	if code != 0 || strings.Contains(out, "may never have been sent") {
		t.Errorf("without a consumer the repair ended with %d:\n%s", code, out)
	}
}

func TestZStoppedBeforeItsReads(t *testing.T) {
	const damaged, names, stops = 50, 60_000, 120
	s := newRestoreStand(t, newMoveStand(t))
	s.at("").KeepsLists(t)
	for i := range names {
		if _, err := s.js.PublishMsgAsync(&nats.Msg{Subject: fmt.Sprintf("%sses_n%05d", native.SessionListPrefix, i), Data: []byte("{")}); err != nil {
			t.Fatal(err)
		}
	}
	<-s.js.PublishAsyncComplete()
	stillDamaged := func() (count int) {
		for i := range damaged {
			if s.rawRecord(t, fmt.Sprintf("ses_%05d", i)) == "{" {
				count++
			}
		}
		return count
	}
	for _, more := range [][]string{{"--all", "--check"}, {"--all"}} {
		ends, lies := map[string]int{}, 0
		for k := range stops {
			for i := range damaged {
				s.damages(t, fmt.Sprintf("ses_%05d", i))
			}
			after := time.Duration(k) * 15 * time.Millisecond
			c, out, _ := s.startsRepair(t, t.Context(), s.moveStand.hub, more...)
			testwait.Pause(after)
			_ = c.Process.Signal(os.Interrupt)
			_ = c.Wait()
			code, said, left := c.ProcessState.ExitCode(), out.String(), stillDamaged()
			first, _, _ := strings.Cut(said, "\n")
			ends[fmt.Sprintf("%d: %s", code, first)]++
			if code == 0 && left > 0 && !strings.Contains(said, fmt.Sprintf("would repair: %d records", left)) {
				if lies++; lies <= 3 {
					t.Errorf("%s, stopped after %s, ended with 0, and %d records are damaged: %s", strings.Join(more, " "), after, left, oneLine(said))
				}
			}
		}
		t.Logf("RESULT %s: %d of %d stopped runs ended with 0 and did not name the %d damaged records", strings.Join(more, " "), lies, stops, damaged)
		for end, count := range ends {
			t.Logf("RESULT %s, stopped: %d times %s", strings.Join(more, " "), count, end)
		}
	}
}

func TestZTheHubTakesNoWrite(t *testing.T) {
	s := newRestoreStand(t, newMoveStand(t))
	s.at("").KeepsLists(t)
	for _, name := range []string{"silent", "beside"} {
		s.loses(t, name, "legacy", 0, "")
		s.damages(t, "ses_"+name)
	}
	relay := testnats.StartUnansweredRelayOn(t, s.moveStand.hub, movesRecords+"ses_silent")
	relay.Arm(1 << 30)
	out, code, took := s.runsRepair(t, "one alone, and the hub answers no write", 8*time.Minute, relay.URL(), "ses_silent")
	if code == 0 || took > 7*time.Minute {
		t.Errorf("one alone ended with %d after %s:\n%s", code, took, out)
	}
	if raw := s.rawRecord(t, "ses_silent"); raw != "{" {
		t.Errorf("it wrote %s", raw)
	}
	out, code, took = s.runsRepair(t, "all, and the hub answers no write for one", 8*time.Minute, relay.URL(), "--all")
	if code == 0 || took > 7*time.Minute || !strings.Contains(out, "left ses_silent") {
		t.Errorf("all ended with %d after %s:\n%s", code, took, out)
	}
	if raw := s.rawRecord(t, "ses_beside"); raw == "{" {
		t.Errorf("the session beside it is not repaired")
	}
	relay.Arm(0)
	if out, code, _ = s.runsRepair(t, "the same command once the hub answers", 8*time.Minute, relay.URL(), "--all"); code != 0 {
		t.Errorf("once the hub answers it ended with %d:\n%s", code, out)
	}
}

func (s *restoreStand) lastOfItsList(t *testing.T, id string) (seq uint64, ended bool) {
	t.Helper()
	last, err := s.js.GetLastMsg(bus.Stream, native.SessionListPrefix+id)
	if err != nil {
		t.Fatal(err)
	}
	return last.Sequence, bytes.Contains(last.Data, []byte(`"move"`))
}

func losesTheEndOfAList(t *testing.T) (s *restoreStand, id string) {
	t.Helper()
	s = newRestoreStand(t, newMoveStand(t))
	goesBack := s.loses(t, "goes_back", "native", 1, moveID(6)).movedAtTheSignIn(t).hasARecord(t, s.log)
	back := s.moverOf(goesBack.login)
	if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), `update session_path_changes set from_path_ends = now() where session = $1`, back.id); err != nil {
		t.Fatal(err)
	}
	goesBack.hub.KeepsLists(t)
	side := goesBack.hub.NewSide(t, s.log)
	side.SessionRecords(t)
	side.Draws("", 0)
	first := uint64(1)
	list := side.States(1, 0, listentry.List{Topics: []string{back.follows}, CameBy: &first, From: &listentry.Position{LogID: side.LogName(), LogSeq: 1}})
	side.ServesSince(list, back.mail(t, "finished on native"), back.mail(t, "waits for the way back"))
	var older testnats.StreamSnapshot
	var copied sync.Once
	side.EndsItsList(list, func() {
		copied.Do(func() {
			var err error
			if older, err = testnats.SnapshotStream(t.Context(), s.admin, bus.Stream); err != nil {
				t.Errorf("the copy of the log: %v", err)
			}
		})
	})
	back.to = "legacy"
	run := back.run(t)
	testwait.Until(t, "the way back to close", func() (string, bool) {
		record, err := s.recordOf(back.id)
		if err != nil {
			return err.Error(), false
		}
		return string(record.State), record.State == native.TransferClosed && record.Change != nil && record.Change.Side == native.SideLegacy
	})
	back.client = listenertest.StartStandIn(t, s.admin, back.id, listenertest.Done)
	back.servedOnLegacy(t, "waits for the way back")
	if out, code := run.end(t); code != 0 {
		t.Fatalf("the way back ended with %d: %s", code, out)
	}
	whole, ended := s.lastOfItsList(t, back.id)
	if !ended {
		t.Fatalf("the list of %s has no end after the way back", back.id)
	}
	if out, code, _ := s.runsRepair(t, "nothing is lost yet", 5*time.Minute, s.moveStand.hub, back.id, "--check"); code != 0 || !strings.Contains(out, "in order") {
		t.Fatalf("before the loss the dry run ended with %d: %s", code, out)
	}
	if err := s.js.DeleteStream(bus.Stream); err != nil {
		t.Fatal(err)
	}
	if err := testnats.RestoreStream(t.Context(), s.admin, bus.Stream, older); err != nil {
		t.Fatal(err)
	}
	left, ended := s.lastOfItsList(t, back.id)
	if ended || left >= whole {
		t.Fatalf("the older copy still has the end: %d of %d", left, whole)
	}
	answer := back.registers(t)
	t.Logf("RESULT the log is an older copy: the last entry of the list is %d, it was %d; a registration answers %d %.200s", left, whole, answer.status, answer.body)
	return s, back.id
}

func TestZTheEndOfAListIsLost(t *testing.T) {
	t.Run("one alone", func(t *testing.T) {
		s, id := losesTheEndOfAList(t)
		out, code, _ := s.runsRepair(t, "the dry run of one", 5*time.Minute, s.moveStand.hub, id, "--check")
		if code != 0 || strings.Contains(out, "in order") {
			t.Errorf("the dry run of one does not show that the end is lost: exit %d\n%s", code, out)
		}
		if _, ended := s.lastOfItsList(t, id); ended {
			t.Errorf("the dry run of one wrote the end")
		}
		if out, code, _ = s.runsRepair(t, "one alone", 5*time.Minute, s.moveStand.hub, id); code != 0 {
			t.Errorf("the repair of one ended with %d\n%s", code, out)
		}
		if _, ended := s.lastOfItsList(t, id); !ended {
			t.Errorf("after the repair of one the list has no end")
		}
	})
	t.Run("all", func(t *testing.T) {
		s, id := losesTheEndOfAList(t)
		out, code, _ := s.runsRepair(t, "the dry run for all", 5*time.Minute, s.moveStand.hub, "--all", "--check")
		if code != 0 || !strings.Contains(out, "would repair: 1 record") {
			t.Errorf("the dry run for all does not show that the end is lost: exit %d\n%s", code, out)
		}
		if out, code, _ = s.runsRepair(t, "the run for all", 5*time.Minute, s.moveStand.hub, "--all"); code != 0 || !strings.Contains(out, "repaired: 1 record") {
			t.Errorf("the run for all ended with %d\n%s", code, out)
		}
		if _, ended := s.lastOfItsList(t, id); !ended {
			t.Errorf("after the run for all the list has no end")
		}
		if out, code, _ = s.runsRepair(t, "the same again", 5*time.Minute, s.moveStand.hub, "--all"); code != 0 || !strings.Contains(out, "repaired: 0 records. Nothing is left.") {
			t.Errorf("the same again ended with %d\n%s", code, out)
		}
	})
}
