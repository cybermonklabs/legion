//go:build unix

package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/testwait"
)

func testerSpread(took []time.Duration) string {
	slices.Sort(took)
	if len(took) == 0 {
		return "none"
	}
	return fmt.Sprintf("first %s, median %s, last %s of %d", took[0].Round(time.Millisecond), took[len(took)/2].Round(time.Millisecond), took[len(took)-1].Round(time.Millisecond), len(took))
}

func testerCuts(t *testing.T, what string, lost time.Time, bound time.Duration, sessions []inside) {
	t.Helper()
	var took []time.Duration
	open := slices.Clone(sessions)
	for len(open) > 0 && time.Since(lost) < bound+5*time.Second {
		open = slices.DeleteFunc(open, func(session inside) bool {
			if session.conn.IsClosed() {
				took = append(took, time.Since(lost))
				return true
			}
			return false
		})
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("SEEN | %s: cut after: %s", what, testerSpread(took))
	if len(open) > 0 {
		t.Errorf("UNMET | %s: %d of %d connections still stand %s after the loss", what, len(open), len(sessions), time.Since(lost).Round(time.Millisecond))
	} else if took[len(took)-1] > bound {
		t.Errorf("UNMET | %s: the last connection was cut %s after the loss, want %s at most", what, took[len(took)-1], bound)
	}
}

func (s *lossStand) testerErrors(t *testing.T, what string) {
	t.Helper()
	for i, broker := range s.brokers {
		said := map[string]int{}
		for line := range strings.Lines(broker.loggedErrors()) {
			if record, ok := logRecord(line); ok {
				said[fmt.Sprintf("%v: %.200v", record["message"], record["error"])]++
			}
		}
		for line, times := range said {
			t.Logf("SEEN | %s: broker %d logged %d times an error: %s", what, i, times, line)
		}
	}
}

func TestTesterABigProjectTurnsPrivate(t *testing.T) {
	s := newLossStand(t)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	s.sendNotesTo(t, s.brokers[0])
	const ofThem = 40
	members := make([]member, 8)
	for i := range members {
		members[i] = s.member(t, fmt.Sprintf("big%d", i))
	}
	small := s.member(t, "small-loses")
	for round, tokens := range []int{0, 2_000, 20_000, 60_000} {
		what := fmt.Sprintf("%d MORE TOKENS", tokens)
		project := s.publicProject(t)
		var there []inside
		for i := range ofThem {
			there = append(there, members[i%len(members)].enters(t, fmt.Sprintf("ses_big_%d_%d", round, i), s.entrance(i), project))
		}
		stays := members[0].enters(t, fmt.Sprintf("ses_elsewhere_%d", round), s.entrance(1), s.publicProject(t))
		if tokens > 0 {
			made, err := s.db.Exec(t.Context(), `insert into oauth_access_tokens
				select (jsonb_populate_record(t, jsonb_build_object('signature', 'tester-'||$2::text||'-'||i, 'request_id', gen_random_uuid()::text))).*
				from oauth_access_tokens t, generate_series(1, $1::int) i
				where t.signature = (select signature from oauth_access_tokens where request #>> '{session,extra,session}' = $3 and active limit 1)`, tokens, fmt.Sprint(round), there[0].name)
			if err != nil {
				t.Fatalf("UNKNOWN: make %d more tokens: %v", tokens, err)
			}
			if made.RowsAffected() != int64(tokens) {
				t.Fatalf("UNKNOWN: made %d more tokens, want %d", made.RowsAffected(), tokens)
			}
			if _, err := s.db.Exec(t.Context(), `analyze oauth_access_tokens`); err != nil {
				t.Fatal(err)
			}
		}
		privates := []string{s.privateProject(t, small), s.privateProject(t, small), s.privateProject(t, small)}
		var few []inside
		for i, private := range privates {
			few = append(few, small.enters(t, fmt.Sprintf("ses_small_%d_%d", round, i), s.entrance(i), private))
		}
		rows := valueOf[int](t, s.cutStand, `select count(*) from nats_cuts`)

		at := s.dispatch.MakePrivate(t, project)
		first := s.dispatch.RemovePerson(t, privates[0], small.name)
		s.dispatch.AwaitTold(t)
		t.Logf("SEEN | %s: the auth service had said yes to both notes %s after the loss", what, time.Since(at).Round(time.Millisecond))
		testerCuts(t, what, at, cutBound, there)
		testerCuts(t, what+", another loss right behind it", first, cutBound, few[:1])
		second := s.dispatch.RemovePerson(t, privates[1], small.name)
		testerCuts(t, what+", another loss after its cut", second, cutBound, few[1:2])
		testwait.WithinPolling(t, 2*time.Minute, 100*time.Millisecond, "the names of the tokens to be forgotten", func() bool {
			return valueOf[int](t, s.cutStand, `select count(*) from access_losses where tokens <> '{}'`) == 0
		})
		written := valueOf[int](t, s.cutStand, `select count(*) from nats_cuts`) - rows
		t.Logf("SEEN | %s: %d rows of ends were written for %d ended tokens", what, written, tokens+ofThem+2)
		if written > 2*(tokens+ofThem+2)+10 {
			t.Errorf("UNMET | %s: %d rows of ends were written for %d ended tokens", what, written, tokens+ofThem+2)
		}
		testwait.WithinPolling(t, 2*time.Minute, 100*time.Millisecond, "the ends to be finished", func() bool {
			return valueOf[int](t, s.cutStand, `select count(*) from nats_cuts where finished_at is null`) == 0
		})
		t.Logf("SEEN | %s: every end was finished %s after the loss", what, time.Since(at).Round(time.Millisecond))
		third := s.dispatch.RemovePerson(t, privates[2], small.name)
		testerCuts(t, what+", another loss once all is finished", third, cutBound, few[2:])
		s.requireStays(t, stays.conn, stays.since, stays.name)
		s.testerErrors(t, what)
	}
}

func TestTesterBothBrokersDieAroundALoss(t *testing.T) {
	s := newLossStand(t)
	settings := [][]string{{offersNative, startsOnNative}, {offersNative, startsOnNative}}
	s.startCutting(t, settings...)
	s.sendNotesTo(t, s.brokers[0])
	loses, keeps := s.member(t, "killed-loses"), s.member(t, "killed-keeps")
	for round, after := range []time.Duration{0, 100, 300, 600, 900, 1200, 1500, 1800, 2100, 2600, 4000} {
		after *= time.Millisecond
		what := fmt.Sprintf("BOTH BROKERS KILLED %s AFTER A LOSS", after)
		private := s.privateProject(t, loses, keeps)
		var there []inside
		for i := range 6 {
			there = append(there, loses.enters(t, fmt.Sprintf("ses_killed_%d_%d", round, i), s.entrance(i), private))
		}
		stays := keeps.enters(t, fmt.Sprintf("ses_killed_stays_%d", round), s.entrance(round), private)

		at := s.dispatch.RemovePerson(t, private, loses.name)
		time.Sleep(time.Until(at.Add(after)))
		for _, broker := range s.brokers {
			_ = broker.Cmd.Process.Kill()
		}
		for _, broker := range s.brokers {
			<-broker.Exited
		}
		stood := 0
		for _, session := range there {
			if !session.conn.IsClosed() {
				stood++
			}
		}
		var known, named, written int
		if err := s.db.QueryRow(t.Context(), `select count(*), coalesce(sum(cardinality(tokens)), 0), (select count(*) from nats_cuts where finished_at is null)
			from access_losses where id = (select id from access_losses order by received_at desc limit 1) and person = $1 and project = $2`, loses.name, private).Scan(&known, &named, &written); err != nil {
			t.Fatal(err)
		}
		s.brokers = nil
		s.startCutting(t, settings...)
		back := time.Now()
		s.sendNotesTo(t, s.brokers[0])
		t.Logf("SEEN | %s: the note was stored: %t, names not written down yet: %d, ends open: %d, %d of 6 connections stood; the brokers were back %s after the loss", what, known == 1, named, written, stood, back.Sub(at).Round(time.Millisecond))
		testerCuts(t, what+", from their return", back, cutBound, there)
		if stood > 0 {
			s.requireOut(t, there[0])
		}
		s.requireStay(t, there, stays)
		if left := valueOf[int](t, s.cutStand, `select count(*) from access_losses where tokens <> '{}'`); left != 0 {
			t.Errorf("UNMET | %s: %d losses still hold names once every end is finished", what, left)
		}
	}
}

func TestTesterAReplacedOwnerAndAHeldMachine(t *testing.T) {
	s := newLossStand(t)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	s.sendNotesTo(t, s.brokers[0])
	t.Run("owner", func(t *testing.T) {
		old, other, next := s.member(t, "owner-old"), s.member(t, "owner-colleague"), s.member(t, "owner-next")
		s.dispatch.AddProject(t, "OWNED", old.name)
		s.dispatch.AddPerson(t, "OWNED", other.name)
		s.dispatch.MakePrivate(t, "OWNED")
		s.dispatch.AwaitTold(t)
		lost := old.enters(t, "ses_of_the_old_owner", s.entrance(0), "OWNED")
		stays := other.enters(t, "ses_of_a_colleague", s.entrance(3), "OWNED")
		at := s.dispatch.SetOwner(t, "OWNED", next.name)
		testerCuts(t, "OWNER REPLACED", at, cutBound, []inside{lost})
		s.requireOut(t, lost)
		old.requireNoToken(t, lost.name, "OWNED")
		s.requireStay(t, []inside{lost}, stays)
		next.enters(t, "ses_of_the_new_owner", s.entrance(1), "OWNED")
		t.Logf("SEEN | OWNER REPLACED: the old owner is out and gets no token, a colleague stays, and the new owner is in: %t", !t.Failed())
	})
	t.Run("machine", func(t *testing.T) {
		held, other := s.member(t, "held-person"), s.member(t, "held-colleague")
		const name = "ses_of_a_held_machine"
		public := s.publicProject(t)
		held.token(t, held.session(name), "native", public)
		box := proofKey(t)
		thumbprint, err := proof.Thumbprint(&box.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		credential := uuid.NewString()
		if _, err := s.db.Exec(t.Context(), `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
			values ($1,$2,'tester-box',$3,'{}'::jsonb, now() + interval '30 days')`, credential, held.name, uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(t.Context(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at, session_id, carry_principal)
			values ($1,'session','session-'||$5,$2,$3,$4, now() + interval '1 hour', $5, (select principal from oauth_session_bindings where session = $5))`,
			uuid.NewString(), held.name, thumbprint, credential, name); err != nil {
			t.Fatal(err)
		}
		p := pathSession{pathStand: held.pathStand, name: name, proof: box}
		ask := func() (int, map[string]any) {
			form := with(machineForm(mintMachineToken(t, s.google, s.googleKey, poolFleetAccount, machineAudience, true, "", ""), name), oauthwire.FormPaths, "legacy native")
			form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
			return newLiveBroker(s.nextCopy().Addr, box).exchange(t, form)
		}
		status, answer := ask()
		token, _ := answer["access_token"].(string)
		if status != http.StatusOK || token == "" {
			t.Fatalf("UNKNOWN: the machine's trade = %d %v", status, answer)
		}
		holder := valueOf[string](t, s.cutStand, `select coalesce(request #>> '{session,extra,held_for}', '') || '|' || coalesce(request #>> '{session,extra,person}', '')
			from oauth_access_tokens where request #>> '{session,extra,session}' = $1 order by (request #>> '{session,extra,held_for}') is null limit 1`, name)
		if holder != held.name+"|" {
			t.Fatalf("UNKNOWN: the machine's token is held for and names %q, want it held for %s and naming nobody", holder, held.name)
		}
		path, _ := answer["envoy_path"].(string)
		machine := s.enter(t, p, s.entrance(2), token, path)
		private := s.privateProject(t, held)
		stays := other.enters(t, "ses_beside_a_held_machine", s.entrance(5), public)
		s.dispatch.RemovePerson(t, private, held.name)
		s.dispatch.AwaitTold(t)
		time.Sleep(9 * time.Second)
		s.requireStays(t, machine.conn, machine.since, "a machine held for a person who lost one project")
		at := s.dispatch.Limit(t, held.name)
		testerCuts(t, "HELD MACHINE", at, cutBound, []inside{machine})
		s.requireOut(t, machine)
		s.requireStay(t, []inside{machine}, stays)
		status, answer = ask()
		t.Logf("SEEN | HELD MACHINE (%s): it stayed while its person lost one project, was cut as they became limited, and its next trade = %d, error %v", path, status, answer["error"])
	})
	s.testerErrors(t, "OWNER AND MACHINE")
}

func TestTesterTheRealClientComesBack(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-tester-host"
	s := newLossStand(t)
	entry := map[string]listEntry{account: {oauthwire.ProjectScopeNamed, "HOSTED", "host-keeps@example.com"}}
	s.startCutting(t, s.withEntries(entry, entry)...)
	s.sendNotesTo(t, s.brokers[0])
	s.dispatch.AddPeople(t, "host-keeps@example.com")
	s.dispatch.AddProject(t, "HOSTED", projectOwner)
	s.dispatch.AddPerson(t, "HOSTED", "host-keeps@example.com")
	session, keeping := s.sessionOf(t, account, "ses_real_host"), s.sessionOf(t, account, "ses_real_host_keeping")
	host, control := session.startHost(t, s.brokers[1], false), keeping.startHost(t, s.brokers[1], true)
	t.Cleanup(func() {
		t.Logf("the host said:\n%s", host.Output.String())
		t.Logf("the host that keeps its refused token said:\n%s", control.Output.String())
	})
	first, _ := host.admittedOn(t, "native", -1)
	controlFirst, _ := control.admittedOn(t, "native", -1)
	time.Sleep(3 * time.Second)

	at := s.dispatch.MakePrivate(t, "HOSTED")
	found, events := host.await(t, "the hub to refuse the host's dead token", func(events []pathHostEvent) int {
		return slices.IndexFunc(events, func(e pathHostEvent) bool { return e.Event == "refused" })
	})
	out := time.Since(at)
	in, events := host.admittedOn(t, "native", found)
	took := time.Since(at)
	t.Logf("SEEN | REAL CLIENT: its project turned private and it may stay: its dead token was refused first %s after that, and it was back %s after that by itself, with token %d (before: %d), after %d refusals",
		out.Round(time.Millisecond), took.Round(time.Millisecond), events[in].Trade, events[first].Trade, in-first-1)
	if took > cutBound+15*time.Second {
		t.Errorf("UNMET | REAL CLIENT: back %s after the loss", took)
	}
	time.Sleep(10 * time.Second)
	refusals := 0
	for _, event := range pathHostEvents(t, control.Output.String())[controlFirst+1:] {
		if event.admitted() {
			t.Errorf("UNKNOWN: the host that keeps its refused token came back")
		}
		if event.Event == "refused" {
			refusals++
		}
	}
	t.Logf("SEEN | REAL CLIENT, control: a client that keeps its refused token was refused %d times in %s and never came back", refusals, time.Since(at).Round(time.Second))
	s.dispatch.RemovePerson(t, "HOSTED", "host-keeps@example.com")
	gone := time.Now()
	last := len(pathHostEvents(t, host.Output.String()))
	time.Sleep(25 * time.Second)
	said := pathHostEvents(t, host.Output.String())[last:]
	if slices.ContainsFunc(said, pathHostEvent.admitted) || len(said) == 0 {
		t.Errorf("UNMET | REAL CLIENT: after its person was taken off the project the host said %+v within %s, want refusals alone", said, time.Since(gone))
	} else {
		t.Logf("SEEN | REAL CLIENT: once its person is taken off the project it is refused, and does not come back in 25 s (%d events)", len(said))
	}
}
