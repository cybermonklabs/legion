//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *restoreStand) startsRepair(t *testing.T, ctx context.Context, hub string, more ...string) (c *exec.Cmd, out, errout *bytes.Buffer) {
	t.Helper()
	c = exec.CommandContext(ctx, cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"}),
		append([]string{"session", "repair", "--servers", hub, "--sign-in-url", s.signIn, "--token-file", s.token, "--operator-token-file", s.operator}, more...)...)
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
	const damaged = 3000
	s := newRestoreStand(t, newMoveStand(t))
	s.at("").KeepsLists(t)
	for i := range damaged {
		if _, err := s.js.PublishMsgAsync(&nats.Msg{Subject: fmt.Sprintf("%sses_%05d", movesRecords, i), Data: []byte("{")}); err != nil {
			t.Fatal(err)
		}
	}
	<-s.js.PublishAsyncComplete()
	whole, code, took := s.runsRepair(t, "the whole dry run", 5*time.Minute, s.moveStand.hub, "--all", "--check")
	all := fmt.Sprintf("would repair: %d records.", damaged)
	if code != 0 || !strings.Contains(whole, all) {
		t.Errorf("the whole dry run ended with %d and lacks %q", code, all)
	}
	for _, more := range [][]string{{"--all", "--check"}, {"--all"}} {
		ends := map[string]int{}
		for k := range 50 {
			after := took * time.Duration(k) / 50
			c, out, _ := s.startsRepair(t, t.Context(), s.moveStand.hub, more...)
			testwait.Pause(after)
			_ = c.Process.Signal(os.Interrupt)
			_ = c.Wait()
			code, said := c.ProcessState.ExitCode(), out.String()
			first, _, _ := strings.Cut(said, "\n")
			ends[fmt.Sprintf("%d: %s", code, first)]++
			if code == 0 && !strings.Contains(said, all) {
				t.Errorf("%s, stopped after %s, ended with 0, and %d records are damaged: %s", strings.Join(more, " "), after, damaged, oneLine(said))
			}
		}
		for end, count := range ends {
			t.Logf("RESULT %s, stopped within its first %s: %d times %s", strings.Join(more, " "), took, count, end)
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

func (r *repairs) losesTheEndOfItsList(a *repairAgent) {
	last, err := r.js.GetLastMsg(bus.Stream, native.SessionListPrefix+a.id)
	if err != nil {
		r.t.Error(err)
		return
	}
	if err := r.js.DeleteMsg(bus.Stream, last.Sequence); err != nil {
		r.t.Error(err)
	}
	before, err := r.js.GetLastMsg(bus.Stream, native.SessionListPrefix+a.id)
	if err != nil {
		r.t.Errorf("%s has no list before its end: %v", a.id, err)
		return
	}
	r.t.Logf("RESULT %s: the log lost message %d, the end of its list: %.300s; now its last is %d: %.300s", a.id, last.Sequence, last.Data, before.Sequence, before.Data)
}

func TestZTheEndOfAListIsLost(t *testing.T) {
	r := newRepairs(t)
	began := time.Now()
	named := map[string]*repairAgent{}
	var all []*repairAgent
	names := []string{"lostalone", "lostall", "stands"}
	for _, name := range names {
		named[name] = r.agent(name)
		all = append(all, named[name])
	}
	testwait.Pause(time.Until(began.Add(75 * time.Second)))
	r.enters("1 over to native, and back")
	r.together(names, func(name string) { r.moves("the first move", named[name], "native"); named[name].isOn(t, "native") })
	r.begins(all)
	testwait.Pause(10 * time.Second)
	r.together(names, func(name string) { r.moves("the way back", named[name], "legacy"); named[name].isOn(t, "legacy") })
	r.wants("nothing is lost yet", r.run("nothing is lost yet", "--all", "--check"), 0, "would repair: 0 records.")
	r.enters("2 the log loses the end of two lists")
	r.losesTheEndOfItsList(named["lostalone"])
	r.losesTheEndOfItsList(named["lostall"])
	alone := r.run("the dry run of one", named["lostalone"].id, "--check")
	if alone.code != 0 || strings.HasPrefix(alone.out, "in order") {
		t.Errorf("the dry run of one does not show that the end is lost:\n%s", alone.out)
	}
	r.wants("the dry run for all", r.run("the dry run for all", "--all", "--check"), 0, "would repair: 2 records.")
	r.wants("one alone", r.run("one alone", named["lostalone"].id), 0, "legacy serves ")
	r.wants("the run for all", r.run("the run for all", "--all"), 0, "repaired: 1 record. Nothing is left.")
	r.wants("the same again", r.run("the same again", "--all"), 0, "repaired: 0 records. Nothing is left.")
	for _, name := range []string{"lostalone", "lostall"} {
		if last, err := r.js.GetLastMsg(bus.Stream, native.SessionListPrefix+named[name].id); err != nil || !bytes.Contains(last.Data, []byte(`"move"`)) {
			t.Errorf("the last entry of %s is no end by a move: %v %s", name, err, last.Data)
		}
	}
	testwait.Pause(30 * time.Second)
	r.ends(all)
}
