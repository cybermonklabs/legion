//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const manyOfAKind = 1143

func (s *restoreStand) runsAll(t *testing.T, bound time.Duration, more ...string) (out, errout string, code int, took time.Duration) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), bound)
	defer stop()
	command := exec.CommandContext(ctx, cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-admin", Dir: "../envoy-admin"}),
		append([]string{"session", "repair", "--all", "--servers", s.moveStand.hub, "--sign-in-url", s.signIn, "--token-file", s.token, "--operator-token-file", s.operator}, more...)...)
	var o, e bytes.Buffer
	command.Stdout, command.Stderr = &o, &e
	began := time.Now()
	_ = command.Run()
	return o.String(), e.String(), command.ProcessState.ExitCode(), time.Since(began)
}

func firstBytes(s string, n int) string { return s[:min(len(s), n)] }

func TestZManySessions(t *testing.T) {
	s := newRestoreStand(t, newMoveStand(t))
	s.at("").KeepsLists(t)
	s.copyPathTables(t, false)
	name := func(i int) string { return fmt.Sprintf("ses_%05d", i) }
	publishes := func(message *nats.Msg) {
		if _, err := s.js.PublishMsgAsync(message); err != nil {
			t.Fatal(err)
		}
	}
	record := func(i int, raw []byte) { publishes(&nats.Msg{Subject: movesRecords + name(i), Data: raw}) }
	opened := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	open := func(i int, asks bool) []byte {
		transfer := native.Transfer{
			State: native.TransferOpen, SessionID: name(i), TransferID: moveID(i), To: native.SideNative, OpenedAt: opened, Run: moveID(i), Log: s.log,
			Step: native.TransferStepLogins, StepSince: opened, PathLink: strings.Repeat("a", 64), Request: &native.TransferRequest{To: native.SideNative, After: strings.Repeat("a", 64)},
			Change: &native.TransferChange{TransferID: moveID(i), Place: 1, Link: strings.Repeat("b", 64), At: opened, Side: native.SideNative},
		}
		if asks {
			transfer.Step, transfer.Change = native.TransferStepAsk, nil
		}
		raw, err := native.EncodeTransfer(transfer)
		if err != nil {
			t.Fatalf("an open record: %v", err)
		}
		return raw
	}
	list := func(i int, cameBy, leftBy uint64, ended bool) {
		entry := listentry.Entry{Write: fmt.Sprintf("%032x", 1), Count: 1, List: listentry.List{
			ContextID: strings.Repeat("c", 64), ListID: "list-a", Scope: json.RawMessage("{}"), TakenOff: map[string][]string{}, Topics: []string{"notifications.team." + name(i)},
		}}
		if cameBy > 0 {
			entry.List.CameBy, entry.List.From = &cameBy, &listentry.Position{LogID: s.log + "." + strings.Repeat("3", 32), LogSeq: 1}
		}
		if ended {
			entry.List.Ended, entry.List.LeftBy = "move", &leftBy
		}
		header, body, err := listentry.Encode(entry)
		if err != nil {
			t.Fatalf("a list: %v", err)
		}
		publishes(&nats.Msg{Subject: native.SessionListPrefix + name(i), Header: header, Data: body})
	}
	total := 20 * manyOfAKind
	for i := range total {
		switch kind := i % 20; {
		case kind < 12:
			record(i, closedRecord(t, s.log, name(i), moveID(i), native.SideNative, 1))
			list(i, 1, 0, false)
		case kind < 14:
			list(i, 1, 0, false)
		case kind == 14:
			list(i, 0, 0, false)
		case kind == 15:
			record(i, closedRecord(t, s.log, name(i), moveID(i), native.SideLegacy, 2))
		case kind == 16:
			record(i, []byte("damaged"))
			list(i, 1, 2, true)
		case kind < 19:
			record(i, open(i, false))
			list(i, 0, 0, false)
		default:
			record(i, open(i, true))
		}
	}
	<-s.js.PublishAsyncComplete()
	named := 19 * manyOfAKind

	s.start(t, []string{restores}, []string{restores})
	s.copyPathTables(t, true)
	out, errout, code, took := s.runsAll(t, 20*time.Minute, "--check")
	t.Logf("RESULT the dry run for %d sessions ended with %d after %s: %s; %s", total, code, took, oneLine(firstBytes(out, 900)), oneLine(firstBytes(errout, 500)))
	out, errout, code, took = s.runsAll(t, 20*time.Minute)
	t.Logf("RESULT the run that gave %d paths ended with %d after %s: %s; %s", named, code, took, oneLine(firstBytes(out, 900)), oneLine(firstBytes(errout, 300)))
	if want := fmt.Sprintf("set and read back: %[1]d of %[1]d. None left.\n", named); code != 75 || !strings.Contains(out, want) || took > 5*time.Minute {
		t.Errorf("want %q within five minutes", want)
	}
	rows, err := connectTo(t, s.databaseURL).Query(t.Context(), `
		select p.path || ' ' || coalesce((select string_agg(c.place || ' ' || c.to_path, ',') from session_path_changes c where c.session = p.session), 'without a change'), count(*)
		from session_paths p group by 1 order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for rows.Next() {
		var path string
		var count int
		if err := rows.Scan(&path, &count); err != nil {
			t.Fatal(err)
		}
		got[path] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("RESULT the paths: %v", got)
	if got["native 1 native"] != 16*manyOfAKind || got["native without a change"] != manyOfAKind || got["legacy 2 legacy"] != 2*manyOfAKind || len(got) != 3 {
		t.Errorf("the paths are %v", got)
	}
	stale, standing := 0, 0
	for i := range total {
		if i%20 < 17 {
			continue
		}
		entry, err := s.recordOf(name(i))
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case i%20 == 19 && (entry.Step != native.TransferStepOldSide || entry.Change != nil):
			standing++
		case i%20 < 19 && (entry.Change == nil || entry.Change.Link == strings.Repeat("b", 64) || entry.State != native.TransferOpen):
			stale++
		}
	}
	t.Logf("RESULT of the open moves, %d have no new link, and of those that had changed nothing, %d are not given up", stale, standing)
	if stale+standing > 0 {
		t.Errorf("%d open moves have no new link, and %d are not given up", stale, standing)
	}
	out, _, code, took = s.runsAll(t, 20*time.Minute)
	t.Logf("RESULT the same run again ended with %d after %s: %s", code, took, oneLine(firstBytes(out, 400)))

	s.start(t, []string{offersLegacy}, []string{offersLegacy})
	out, errout, code, took = s.runsAll(t, 20*time.Minute, "--served-roles", "all")
	t.Logf("RESULT the run that repairs the records ended with %d after %s: %s", code, took, oneLine(firstBytes(out, 1500)))
	t.Logf("RESULT its progress: %s", oneLine(firstBytes(errout, 1500)))
}

func TestZRestoreWithoutTheOldPath(t *testing.T) {
	r := newRepairs(t)
	r.copyPathTables(t, false)
	began := time.Now()
	named := map[string]*repairAgent{}
	var all []*repairAgent
	over := []string{"moved0", "moved1", "damaged", "missing", "askback", "gone", "cutback"}
	for _, name := range append(slices.Clone(over), "never", "askover", "askalone", "cutover") {
		named[name] = r.agent(name)
		all = append(all, named[name])
	}
	testwait.Pause(time.Until(began.Add(75 * time.Second)))
	r.enters("1 over to native")
	r.together(over, func(name string) { r.moves("the first move", named[name], "native"); named[name].isOn(t, "native") })
	var begun []*repairAgent
	for _, name := range over {
		begun = append(begun, named[name])
	}
	r.begins(begun)
	testwait.Pause(10 * time.Second)
	r.enters("2 one goes back, and moves are cut")
	r.together([]string{"gone"}, func(name string) { r.moves("the way back", named[name], "legacy"); named[name].isOn(t, "legacy") })
	cuts := map[string]struct {
		to string
		at cut
	}{
		"askback": {"legacy", cut{"request", 1, false, true}}, "cutback": {"legacy", cut{"write", 3, true, true}},
		"askover": {"native", cut{"request", 1, false, true}}, "askalone": {"native", cut{"request", 1, false, true}}, "cutover": {"native", cut{"write", 3, true, true}},
	}
	r.together([]string{"askback", "askover", "askalone", "cutback", "cutover"}, func(name string) {
		r.cutMoveAt(named[name], cuts[name].to, cuts[name].at).isReached("before the restore, " + name)
	})
	testwait.Pause(10 * time.Second)

	r.enters("3 the sign-in service is restored without the old path")
	r.restarts(restores, startsOnNative)
	r.copyPathTables(t, true)
	r.damage(named["damaged"].id, "damaged")
	r.damage(named["missing"].id, "missing")
	for _, a := range all {
		t.Logf("RESULT after the restore %s: %s; %s", a.id, r.state(a.id), r.raw(a.id))
	}
	r.run("the dry run", "--all", "--old-path-ended", "--check")
	r.run("the run that names whom to set aside", "--all", "--old-path-ended")
	aside := []string{"--all", "--old-path-ended", "--without", named["gone"].id, "--without", named["cutback"].id}
	r.wants("the run that gives the paths", r.run("the run that gives the paths", aside...), 75, "None left.")
	for _, a := range all {
		t.Logf("RESULT after the run that gives the paths %s: %s; %s", a.id, r.state(a.id), r.raw(a.id))
	}
	signedIn := time.Now()
	r.enters("4 sessions may sign in again")
	r.restarts(startsOnNative)
	testwait.Pause(20 * time.Second)
	r.wants("the one alone", r.run("the one alone", named["askalone"].id, "--old-path-ended"), 0, "repaired: native serves ")
	r.wants("the one alone, again", r.run("the one alone, again", named["askalone"].id, "--old-path-ended"), 0, "in order: native serves ")
	r.wants("the run that repairs the records", r.run("the run that repairs the records", aside...), 0, "Nothing is left.")
	r.wants("the same again", r.run("the same again", aside...), 0, "repaired: 0 records. Nothing is left.")
	testwait.Pause(60 * time.Second)
	for _, a := range all {
		mail, gaps, letters := a.count(signedIn)
		t.Logf("RESULT at the end %s: its program is on %s, told %q; %d messages, %d gaps and %d letters since sessions may sign in; %s; %s", a.id, a.side, r.told(a), mail, gaps, letters, r.state(a.id), r.raw(a.id))
	}
	for _, name := range []string{"moved0", "moved1", "damaged", "missing", "askback", "cutover", "never", "askover", "askalone"} {
		if path := fmt.Sprint(r.readPath(t, r.brokers[0], named[name].id)["path"]); path != "native" {
			t.Errorf("%s has the path %s, want native", name, path)
		}
		named[name].isOn(t, "native")
		run := r.run(name+" afterwards", named[name].id, "--old-path-ended")
		r.wants(name+" afterwards", run, 0, "in order: native serves ")
	}
	r.ends(slices.DeleteFunc(slices.Clone(all), func(a *repairAgent) bool {
		return slices.Contains([]*repairAgent{named["gone"], named["cutback"], named["never"], named["askover"], named["askalone"]}, a)
	}))
	for _, name := range []string{"never", "askover", "askalone", "gone", "cutback"} {
		n, examples := named[name].totals()
		t.Logf("RESULT mail of %s: %+v\n%s", named[name].id, n, strings.Join(examples, "\n"))
	}
}

func (r *repairs) owed(id string) string {
	raw, _ := r.record(id)
	record, err := native.DecodeTransfer(raw)
	if err != nil {
		return err.Error()
	}
	if record.Change == nil || record.Change.Start == nil || record.Change.Start.Back == nil {
		return fmt.Sprintf("%s, and nothing is owed", record.State)
	}
	back := record.Change.Start.Back
	return fmt.Sprintf("%s, the end of its list is owed: %t, a comparison is owed: %t", record.State, back.EndOwed != nil, back.Places != nil)
}

func (r *repairs) backWithoutItsEnd(a *repairAgent, until string) {
	relay := testnats.StartPublishRewriteRelayOn(r.t, r.urls[0], native.CatchupMoveEndPrefix+a.id, func(data []byte) ([]byte, error) {
		request, err := native.DecodeMoveEndRequest(data)
		if err != nil || request.CountOnly || until == "a comparison is owed: true" {
			return data, nil
		}
		return []byte("{"), nil
	})
	c := exec.CommandContext(r.t.Context(), r.admin, append([]string{"session", "move", a.id, "--servers", relay.URL(), "--sign-in-url", r.signIn, "--token-file", r.token}, moveTo("legacy")...)...)
	var out, errout bytes.Buffer
	c.Stdout, c.Stderr = &out, &errout
	if err := c.Start(); err != nil {
		r.t.Error(err)
		return
	}
	for began := time.Now(); time.Since(began) < 25*time.Minute; time.Sleep(20 * time.Millisecond) {
		if now := r.owed(a.id); strings.HasPrefix(now, "closed") && strings.Contains(now, until) {
			break
		}
	}
	_ = c.Process.Kill()
	_ = c.Wait()
	r.t.Logf("RESULT %s: its way back was killed once it was closed: %s; %s; progress %s", a.id, r.owed(a.id), oneLine(out.String()), oneLine(errout.String()))
	if !strings.Contains(r.owed(a.id), until) {
		r.t.Errorf("%s: the way back did not leave what this tests: want %q", a.id, until)
	}
}

func TestZOwed(t *testing.T) {
	r := newRepairs(t)
	began := time.Now()
	named := map[string]*repairAgent{}
	var all []*repairAgent
	names := []string{"endall", "endone", "placesall", "placesone", "stays", "goneall"}
	for _, name := range names {
		named[name] = r.agent(name)
		all = append(all, named[name])
	}
	testwait.Pause(time.Until(began.Add(75 * time.Second)))
	r.enters("1 over to native")
	r.together(names, func(name string) { r.moves("the first move", named[name], "native"); named[name].isOn(t, "native") })
	r.begins(all)
	testwait.Pause(20 * time.Second)
	r.enters("2 ways back that still owe something")
	r.together([]string{"endall", "endone", "placesall", "placesone", "goneall"}, func(name string) {
		switch {
		case strings.HasPrefix(name, "end"):
			r.backWithoutItsEnd(named[name], "the end of its list is owed: true")
		case strings.HasPrefix(name, "places"):
			r.backWithoutItsEnd(named[name], "a comparison is owed: true")
		default:
			r.moves("the way back", named[name], "legacy")
			named[name].isOn(t, "legacy")
		}
	})
	r.enters("3 one of each alone")
	for _, name := range []string{"endone", "placesone"} {
		r.run(name+", the dry run", named[name].id, "--check")
		began := time.Now()
		run := r.run(name, named[name].id)
		r.noteWhatItTells(name, named[name], began, run.out)
		if owed := r.owed(named[name].id); run.code != 0 || !strings.HasPrefix(owed, "closed") || strings.Contains(owed, "owed: true") {
			t.Errorf("%s: the repair ended with %d, and %s", name, run.code, owed)
		}
	}
	r.enters("4 the others with --all")
	r.damage(named["goneall"].id, "damaged")
	testwait.Pause(3 * time.Second)
	for _, consumer := range r.consumersOf(named["goneall"]) {
		if err := r.js.DeleteConsumer(bus.Stream, consumer); err != nil {
			t.Error(err)
		}
	}
	repairBegan := time.Now()
	dry := r.run("the dry run for all", "--all", "--check")
	last := r.run("the run for all", "--all")
	r.wants("the run for all", last, 0, "repaired: ", "Nothing is left.")
	for _, name := range []string{"endall", "placesall"} {
		if owed := r.owed(named[name].id); !strings.HasPrefix(owed, "closed") || strings.Contains(owed, "owed: true") || !strings.Contains(dry.out, named[name].id) {
			t.Errorf("%s: after the run for all %s; the dry run said:\n%s", name, owed, dry.out)
		}
	}
	r.noteWhatItTells("goneall", named["goneall"], repairBegan, "legacy serves, and the agent is told")
	r.wants("the same again", r.run("the same again", "--all"), 0, "repaired: 0 records. Nothing is left.")
	testwait.Pause(45 * time.Second)
	r.ends(all, append(r.wasTold(all), named["goneall"])...)
}
