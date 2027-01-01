package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const stranger = "person:other@example.com"

type hiddenHandoverRig struct{ *gateRig }

func newHiddenHandoverRig(t *testing.T) hiddenHandoverRig {
	t.Helper()
	rig := hiddenHandoverRig{newGateRig(t)}
	countHandoversPending(rig.deps.delivery, rig.harness.metrics)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.listPrivate()
	t.Cleanup(rig.listenerClock.unpin)
	return rig
}

func (rig hiddenHandoverRig) listPrivate() {
	rig.deps.privateProjects = listedCopy("PRIV")
	rig.deps.privateProjects.stale = time.Hour
}

func (rig hiddenHandoverRig) loseList() {
	rig.deps.privateProjects = newPrivateProjects(nil, logging.New("test"))
}

func claimantOf(previous string) string { return previous + "_claimant" }

func handedRole(previous string) string { return "role-" + strings.ReplaceAll(previous, "_", "-") }

func (rig hiddenHandoverRig) awaitClaims(t *testing.T, previous ...string) {
	t.Helper()
	for _, id := range previous {
		rig.storeOn(t, contracts.LegacyAgentSubject(id))
		rig.registerOn(t, rig.personToken(claimantOf(id), gatePerson), claimantOf(id))
	}
}

func (rig hiddenHandoverRig) run(t *testing.T, project string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := rig.deps.sessions.Put(id, session.SessionEntry{MachineID: "shared-listener", SelfSubscribed: true, Projects: []string{project}, BrokerToken: true}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
}

func (rig hiddenHandoverRig) stop(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := rig.deps.sessions.Delete(testwait.Context(t), id); err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
	}
}

func (rig hiddenHandoverRig) hold(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, _, err := rig.deps.registry.SetRole(id, "shared-listener", handedRole(id), false); err != nil {
			t.Fatalf("give %s its role: %v", id, err)
		}
	}
}

func (rig hiddenHandoverRig) dropPrincipal(t *testing.T, id string) {
	t.Helper()
	rewriteWithout(t, rig.harness.client.JS(), bus.KnownSessionBucket, id, "principal", "principal_recorded")
	testwait.Eventually(t, "the leader's record of "+id+" with no principal", func() bool {
		record, found, err := rig.deps.known.Read(testwait.Context(t), id)
		return err == nil && found && !record.PrincipalRecorded
	})
}

func (rig hiddenHandoverRig) claimOf(t *testing.T, previous string) []string {
	t.Helper()
	return rig.claimNaming(t, rig.personToken(claimantOf(previous), gatePerson), claimantOf(previous), handedRole(previous), previous)
}

func (rig hiddenHandoverRig) told(t *testing.T, previous string, warnings []string) string {
	t.Helper()
	notice := rig.requireOneNoticeOf(t, claimantOf(previous), previous)
	if end := rig.listenerClock.Now().Add(handoverRecordLife).UTC().Format(time.RFC3339); !strings.Contains(notice, end) {
		t.Errorf("the notice of a claim that names %s is %q, want it to end at %s", previous, notice, end)
	}
	return strings.NewReplacer(claimantOf(previous), "<claimant>", handedRole(previous), "<role>", previous, "<previous>").
		Replace(utcTimes.ReplaceAllString(fmt.Sprintf("%q\n%s", warnings, notice), "<end>"))
}

func (rig hiddenHandoverRig) requireRecords(t *testing.T, want int, previous ...string) {
	t.Helper()
	for _, id := range previous {
		if n := rig.handoverRecords(t, handedRole(id), id, claimantOf(id)); n != want {
			t.Errorf("a claim that names %s leaves %d handover records, want %d", id, n, want)
		}
	}
}

func (rig hiddenHandoverRig) requireHandedOver(t *testing.T, want int, previous ...string) {
	t.Helper()
	for range 2 {
		rig.sweepPass()
	}
	for _, id := range previous {
		copied := 0
		for _, held := range rig.stored(t, contracts.LegacyAgentSubject(claimantOf(id))) {
			if held.item.Source != "envoy" {
				copied++
			}
		}
		if copied != want {
			t.Errorf("%s's own subject holds %d messages of %s, want %d", claimantOf(id), copied, id, want)
		}
	}
}

func (rig hiddenHandoverRig) requireNothingToldOf(t *testing.T, previous string) {
	t.Helper()
	for _, warning := range rig.claimOf(t, previous) {
		if strings.Contains(warning, previous) {
			t.Errorf("a claim that names %s, of the claimant's own principal, warns %q, want nothing of that session", previous, warning)
		}
	}
}

// TestAClaimThatNamesAHiddenSessionIsToldWhatOneThatNamesAMissingOneIs: a claim may name any session as
// the one it replaces. Where the private rule hides that session, the claim's warnings and the one notice
// are those of a session that no store knows, and the notice is there once the claim is answered. The claim
// writes the handover record that it writes where nothing is hidden: none for a session of another principal,
// or whose record names no principal, so a later claim that is rightful hands its messages over.
func TestAClaimThatNamesAHiddenSessionIsToldWhatOneThatNamesAMissingOneIs(t *testing.T) {
	t.Parallel()
	const missing, runningAlone, holderAlone = "ses_handover_missing", "ses_handover_running_alone", "ses_handover_holder_alone"
	const stopped, running, unrecorded, holder, own = "ses_handover_stopped", "ses_handover_running", "ses_handover_unrecorded", "ses_handover_holder", "ses_handover_own"
	pending, refused := []string{missing, runningAlone, holderAlone}, []string{stopped, running, unrecorded, holder}
	live := []string{runningAlone, holderAlone, running, holder}
	rig := newHiddenHandoverRig(t)
	registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, refused...)
	registerScoped(t, rig.deps.known, "person:"+gatePerson, []string{"PRIV"}, own)
	rig.dropPrincipal(t, unrecorded)
	rig.run(t, "PRIV", live...)
	rig.hold(t, holderAlone, holder)
	previous := slices.Concat(pending, refused)
	rig.awaitClaims(t, append([]string{own}, previous...)...)
	rig.listenerClock.pin(time.Now())

	told := map[string]string{}
	for _, id := range previous {
		told[id] = rig.told(t, id, rig.claimOf(t, id))
		if told[id] != told[missing] {
			t.Errorf("a claim that names %s is told\n%s\nwant what one that names a missing session is told\n%s", id, told[id], told[missing])
		}
	}
	rig.requireRecords(t, 1, pending...)
	rig.requireRecords(t, 0, refused...)
	rig.sweepPass()
	for _, id := range previous {
		rig.requireOneNoticeOf(t, claimantOf(id), id)
	}
	pages := handoverPendingRecords(t, rig.harness.logs.String())
	if n := handoversPendingOn(t, rig.harness); len(pages) == 0 || n != int64(len(pages)) {
		t.Errorf("the passes page %d times and count %d held handovers, want the same number, and one at least for the missing session, whose message waits", len(pages), n)
	}
	for _, page := range pages {
		if page.Previous != missing {
			t.Errorf("a pass pages for %s, which runs or has no handover record: %+v", page.Previous, page)
		}
	}

	rig.requireNothingToldOf(t, own)
	rig.requireHandedOver(t, 1, own)
	if notices := rig.envoyNotices(t, claimantOf(own)); len(notices) != 0 {
		t.Errorf("a claim that names a hidden session of its own principal leaves the notices %v, want none", notices)
	}
	rig.stop(t, live...)
	registerAs(t, rig.deps.known, "person:"+gatePerson, previous...)
	rig.requireHandedOver(t, 1, pending...)
	rig.requireHandedOver(t, 0, refused...)
	for _, id := range refused {
		rig.requireNothingToldOf(t, id)
	}
	rig.requireHandedOver(t, 1, refused...)
}

func TestARefusedClaimOfASessionNamedLikeAHandoverHandsNothingOver(t *testing.T) {
	t.Parallel()
	const previous, heir = "ses_handover_unclaimed", "ses_handover_heir"
	const claimant, role = "handover-" + heir, "role-handover-unclaimed"
	rig := newHiddenHandoverRig(t)
	client, ctx := rig.harness.client, testwait.Context(t)
	registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, previous, heir)
	rig.storeOn(t, contracts.LegacyAgentSubject(previous))
	token := rig.personToken(claimant, gatePerson)
	rig.registerOn(t, token, claimant)
	rig.listenerClock.pin(time.Now())
	rig.claimNaming(t, token, claimant, role, previous)
	ids := func() bus.StoredMessage {
		t.Helper()
		stored, err := client.LastStoredMessage(ctx, bus.HandoverNoticeSubject(role, previous, claimant))
		if err != nil {
			t.Fatalf("read the ids of the claim's notice: %v", err)
		}
		return stored
	}
	written := ids()
	for _, when := range []string{"before a sweep", "after a sweep"} {
		successors, err := client.HandoverSuccessors(ctx, previous)
		if err != nil || len(successors) != 0 {
			t.Errorf("%s the successors of %s = %v, %v; want none, since its one claim was refused", when, previous, successors, err)
		}
		records, err := client.TakeoverRecords(ctx, "")
		if err != nil || len(records) != 0 {
			t.Errorf("%s the refused claim leaves the handovers %+v, %v; want none", when, records, err)
		}
		rig.sweepPass()
	}
	if got := rig.stored(t, contracts.LegacyAgentSubject(heir)); len(got) != 0 {
		t.Errorf("%s, which claimed nothing, holds %d messages of %s", heir, len(got), previous)
	}
	if now := ids(); now.Sequence != written.Sequence || string(now.Data) != string(written.Data) {
		t.Errorf("a sweep changed the notice's ids from %s to %s", written.Data, now.Data)
	}
	rig.requireOneNoticeOf(t, claimant, previous)
}

// TestAHoldersConditionalClaimThatNamesAHiddenSessionIsToldWhatOneThatNamesAMissingOneIs: a session that holds
// its role claims it again on the conditional route, and names the session it replaces there.
func TestAHoldersConditionalClaimThatNamesAHiddenSessionIsToldWhatOneThatNamesAMissingOneIs(t *testing.T) {
	t.Parallel()
	const missing, hidden = "ses_conditional_missing", "ses_conditional_hidden"
	rig := newHiddenHandoverRig(t)
	registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, hidden)
	rig.run(t, "PRIV", hidden)
	rig.awaitClaims(t, missing, hidden)
	rig.listenerClock.pin(time.Now())
	told := map[string]string{}
	for _, id := range []string{missing, hidden} {
		token := rig.personToken(claimantOf(id), gatePerson)
		rig.claimNaming(t, token, claimantOf(id), handedRole(id), "")
		claim := rig.postOn(t, token, "/v1/roles/set-if-holder",
			fmt.Sprintf(`{"session_id":%[1]q,"role":%[2]q,"if_holder_session_id":%[1]q,"previous_session_id":%[3]q}`, claimantOf(id), handedRole(id), id))
		requireStatus(t, claim, http.StatusOK, "the conditional claim that names "+id)
		var answer roleSetResponse
		if err := json.Unmarshal(claim.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the claim's answer %s: %v", claim.Body.String(), err)
		}
		told[id] = rig.told(t, id, answer.Warnings)
	}
	if told[hidden] != told[missing] {
		t.Errorf("a conditional claim that names a hidden session is told\n%s\nwant what one that names a missing session is told\n%s", told[hidden], told[missing])
	}
	rig.requireRecords(t, 1, missing)
	rig.requireRecords(t, 0, hidden)
}

// TestAClaimantIsToldOfASessionForEachRole: a handover record is of one role, and so is its notice, which the
// stream then remembers for as long as the record lives. A claimant that names a session under a second role is
// told again at that claim, of a missing session and of a hidden one alike, and by no later pass.
func TestAClaimantIsToldOfASessionForEachRole(t *testing.T) {
	t.Parallel()
	const missing, hidden = "ses_two_roles_missing", "ses_two_roles_hidden"
	rig := newHiddenHandoverRig(t)
	registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, hidden)
	rig.awaitClaims(t, missing, hidden)
	start := time.Now()
	for claims, role := range []string{"first", "second"} {
		rig.listenerClock.pin(start.Add(time.Duration(claims) * 24 * time.Hour))
		for _, id := range []string{missing, hidden} {
			rig.claimNaming(t, rig.personToken(claimantOf(id), gatePerson), claimantOf(id), handedRole(id)+"-"+role, id)
			for _, when := range []string{"at the claim", "after a pass"} {
				if notices := rig.envoyNotices(t, claimantOf(id)); len(notices) != claims+1 {
					t.Errorf("%s of its %s role, a claimant that names %s holds %d notices, want one for each role", when, role, id, len(notices))
				}
				rig.sweepPass()
			}
		}
	}
}

// TestAClaimWaitsForANoticeThatIsInProcessAndAPassDoesNot: a pass can send the notice of a claim's record at the
// moment that the claim does. The stream then refuses the later one as in process. The claim sends its own again,
// and a pass, which has more records to go through, tries once and goes on.
func TestAClaimWaitsForANoticeThatIsInProcessAndAPassDoesNot(t *testing.T) {
	t.Parallel()
	const missing = "ses_in_process_missing"
	rig := newHiddenHandoverRig(t)
	rig.awaitClaims(t, missing)
	publish, sent := rig.deps.delivery.publishDeadLetter, 0
	rig.deps.delivery.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		if sent++; sent == 1 {
			return fmt.Errorf("the notice of %s: %w", missing, bus.ErrDuplicateInProcess)
		}
		return publish(ctx, subject, item, msgID)
	}
	rig.claimOf(t, missing)
	rig.requireOneNoticeOf(t, claimantOf(missing), missing)
	if sent != 2 {
		t.Errorf("the claim sent its notice %d times, want twice", sent)
	}
	sent = 0
	rig.deps.delivery.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
		sent++
		return fmt.Errorf("the notice of %s: %w", missing, bus.ErrDuplicateInProcess)
	}
	rig.sweepPass()
	if sent != 1 {
		t.Errorf("a pass sent the notice %d times, want once", sent)
	}
}

// TestASessionIDTooLongForAHandoverRecordIsRefusedAlikeForAHiddenSession: the record's subject holds the role
// and both sessions, so the longest ids of the session that a claim replaces leave none. A claim on either
// route says so of a session that no store knows, whose record it writes, and of a hidden one, for which it
// writes none.
func TestASessionIDTooLongForAHandoverRecordIsRefusedAlikeForAHiddenSession(t *testing.T) {
	t.Parallel()
	const missing, hidden = "ses_length_missing", "ses_length_hidden"
	longestRole := func(id string) string {
		return handedRole(id) + strings.Repeat("r", roles.NameMaxBytes-len(handedRole(id)))
	}
	replacedBy := func(id string, past int) string {
		previous := id
		for bus.CheckFilterSubject(bus.HandoverSubject(longestRole(id), previous+"x", claimantOf(id))) == nil {
			previous += "x"
		}
		return previous + strings.Repeat("x", past)
	}
	for _, route := range []struct{ path, holder string }{{"/v1/roles/set", ""}, {"/v1/roles/set-if-holder", `,"if_holder_session_id":%[1]q`}} {
		for _, row := range []struct {
			name    string
			past    int
			status  int
			notices int
		}{
			{"the longest subject", 0, http.StatusOK, 1},
			{"one byte more", 1, http.StatusServiceUnavailable, 0},
		} {
			t.Run(route.path+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newHiddenHandoverRig(t)
				registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, replacedBy(hidden, row.past))
				rig.awaitClaims(t, missing, hidden)
				rig.listenerClock.pin(time.Now())
				told := map[string]string{}
				for _, id := range []string{missing, hidden} {
					role, previous := longestRole(id), replacedBy(id, row.past)
					token := rig.personToken(claimantOf(id), gatePerson)
					rig.claimNaming(t, token, claimantOf(id), role, "")
					claim := rig.postOn(t, token, route.path,
						fmt.Sprintf(`{"session_id":%[1]q,"role":%[2]q,"previous_session_id":%[3]q`+route.holder+`}`, claimantOf(id), role, previous))
					var answer struct {
						Error    string   `json:"error"`
						Warnings []string `json:"warnings"`
					}
					if err := json.Unmarshal(claim.Body.Bytes(), &answer); err != nil {
						t.Fatalf("decode the claim's answer %s: %v", claim.Body.String(), err)
					}
					notices := rig.envoyNotices(t, claimantOf(id))
					if claim.Code != row.status || len(notices) != row.notices {
						t.Errorf("a claim that names %s, a session id of %d bytes, answers %d %q and sends %d notices, want %d and %d", id, len(previous), claim.Code, answer.Error, len(notices), row.status, row.notices)
					}
					told[id] = strings.NewReplacer(role, "<role>", claimantOf(id), "<claimant>", previous, "<previous>").Replace(fmt.Sprintf("%q %q", answer.Error, answer.Warnings))
				}
				if told[hidden] != told[missing] {
					t.Errorf("a claim that names a hidden session is told\n%s\nwant what one that names a missing session is told\n%s", told[hidden], told[missing])
				}
			})
		}
	}
}

// TestAHandoverRecordOrNoticeThatDoesNotStoreIsOneRefusal: the claim of a missing session writes a record and
// a notice, and the claim of a hidden one the notice alone. Whichever does not store, the answer is one text,
// the log says which it was, and the claim made again is told once. A record that was written stands.
func TestAHandoverRecordOrNoticeThatDoesNotStoreIsOneRefusal(t *testing.T) {
	t.Parallel()
	const unwritten, untold, hidden = "ses_unstored_record", "ses_unstored_notice", "ses_unstored_hidden"
	rig := newHiddenHandoverRig(t)
	registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, hidden)
	rig.awaitClaims(t, unwritten, untold, hidden)
	refusing := map[string]bool{unwritten: true, untold: true, hidden: true}
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		skipClaimHandover: func(string) bool { return true },
		handoverRecordWrite: func(_, previous, _ string) error {
			if previous == unwritten && refusing[previous] {
				return errors.New("the record of " + previous + " does not store")
			}
			return nil
		},
	})
	publish := rig.deps.delivery.publishDeadLetter
	rig.deps.delivery.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		for _, previous := range []string{untold, hidden} {
			if refusing[previous] && subject == contracts.LegacyAgentSubject(claimantOf(previous)) {
				return errors.New("the notice of " + previous + " does not store")
			}
		}
		return publish(ctx, subject, item, msgID)
	}
	for _, id := range []string{unwritten, untold, hidden} {
		claim := rig.postOn(t, rig.personToken(claimantOf(id), gatePerson), "/v1/roles/set",
			fmt.Sprintf(`{"session_id":%q,"role":%q,"previous_session_id":%q}`, claimantOf(id), handedRole(id), id))
		if body := claim.Body.String(); claim.Code != http.StatusServiceUnavailable || claim.Header().Get("Retry-After") != "1" || !strings.Contains(body, handoverRefusalText(errHandoverUnrecorded, handedRole(id))+`"`) {
			t.Errorf("a claim that names %s answers %d (Retry-After %q) %s, want 503 with Retry-After: 1 and %q alone", id, claim.Code, claim.Header().Get("Retry-After"), body, errHandoverUnrecorded)
		}
		if !strings.Contains(rig.harness.logs.String(), id+" does not store") {
			t.Errorf("no line says why the claim that names %s was refused", id)
		}
	}
	rig.requireRecords(t, 1, untold)
	rig.requireRecords(t, 0, unwritten, hidden)
	if notices := rig.envoyNotices(t, claimantOf(unwritten)); len(notices) != 0 {
		t.Errorf("a claim whose record did not store leaves the notices %v, want none before the record", notices)
	}
	clear(refusing)
	for _, id := range []string{unwritten, untold, hidden} {
		rig.claimOf(t, id)
		rig.requireOneNoticeOf(t, claimantOf(id), id)
	}
	rig.requireRecords(t, 1, unwritten, untold)
}

// TestAClaimMadeWithoutTheListOfPrivateProjectsLosesNoHandover: while the listener cannot read which
// projects are private, a claim that names a public session with no known-session record, a hidden one or a
// missing one gets one warning and one notice. The public session's message is handed over all the same
// once its record names the claimant's principal. A session of a project that the token names, and one of
// the claimant's own principal, need no list.
func TestAClaimMadeWithoutTheListOfPrivateProjectsLosesNoHandover(t *testing.T) {
	t.Parallel()
	const missing, public, hidden, hiddenAlone = "ses_unlisted_missing", "ses_unlisted_public", "ses_unlisted_hidden", "ses_unlisted_hidden_alone"
	const ownProject, ownPrincipal = "ses_unlisted_own_project", "ses_unlisted_own_principal"
	rig := newHiddenHandoverRig(t)
	registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, hidden)
	registerScoped(t, rig.deps.known, "person:"+gatePerson, []string{"PRIV"}, ownPrincipal)
	rig.run(t, "PUB", public)
	rig.run(t, "PRIV", hiddenAlone)
	rig.run(t, "INFRA", ownProject)
	unjudged := []string{missing, public, hidden, hiddenAlone}
	rig.awaitClaims(t, append([]string{ownPrincipal}, unjudged...)...)
	pod := rig.personPodToken(claimantOf(ownProject), gatePerson, "INFRA")
	rig.registerOn(t, pod, claimantOf(ownProject))
	rig.listenerClock.pin(time.Now())

	rig.loseList()
	told := map[string]string{}
	for _, id := range unjudged {
		told[id] = rig.told(t, id, rig.claimOf(t, id))
		if told[id] != told[missing] {
			t.Errorf("a claim that names %s is told\n%s\nwant what one that names a missing session is told\n%s", id, told[id], told[missing])
		}
	}
	rig.requireNothingToldOf(t, ownPrincipal)
	rig.claimNaming(t, pod, claimantOf(ownProject), handedRole(ownProject), ownProject)
	if notices := rig.envoyNotices(t, claimantOf(ownProject)); len(notices) != 0 {
		t.Errorf("a claim that names a running session of the token's own project leaves the notices %v, want none before that session stops", notices)
	}
	rig.requireRecords(t, 1, missing, public, hiddenAlone, ownPrincipal, ownProject)
	rig.requireRecords(t, 0, hidden)

	rig.stop(t, public)
	registerScoped(t, rig.deps.known, "person:"+gatePerson, []string{"PUB"}, public)
	rig.requireHandedOver(t, 1, public, ownPrincipal)
	rig.requireHandedOver(t, 0, missing, hidden, hiddenAlone)
}

// TestARightfulHandoverOutlivesAClaimThatNamedTheSessionWhileItWasHidden: each session is named while the
// private rule hides it, registers as the claimant's principal later, also once
// the life of a handover record is over, and stops. Its message is handed over, once.
func TestARightfulHandoverOutlivesAClaimThatNamedTheSessionWhileItWasHidden(t *testing.T) {
	t.Parallel()
	const previous = "ses_rightful"
	const pastLife = handoverRecordLife + time.Hour
	for _, row := range []struct {
		name      string
		project   string
		principal string
		meanwhile func(t *testing.T, rig hiddenHandoverRig)
		claims    bool
	}{
		{name: "a hidden session with no record", project: "PRIV"},
		{name: "a hidden session that is public at a second claim", project: "PRIV", meanwhile: func(t *testing.T, rig hiddenHandoverRig) { rig.run(t, "PUB", previous) }, claims: true},
		{name: "a hidden session of another principal, past the life of a record", project: "PRIV", principal: stranger, claims: true,
			meanwhile: func(_ *testing.T, rig hiddenHandoverRig) {
				rig.listenerClock.pin(rig.listenerClock.Now().Add(pastLife))
			}},
		{name: "a hidden session with no record that runs as another principal past the life of a record", project: "PRIV",
			meanwhile: func(t *testing.T, rig hiddenHandoverRig) {
				registerScoped(t, rig.deps.known, stranger, []string{"PRIV"}, previous)
				for range 2 {
					rig.listenerClock.pin(rig.listenerClock.Now().Add(pastLife / 2))
					rig.sweepPass()
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newHiddenHandoverRig(t)
			if row.principal != "" {
				registerScoped(t, rig.deps.known, row.principal, []string{row.project}, previous)
			}
			rig.run(t, row.project, previous)
			rig.awaitClaims(t, previous)
			rig.listenerClock.pin(time.Now())
			rig.claimOf(t, previous)
			rig.listPrivate()
			rig.sweepPass()
			if row.meanwhile != nil {
				row.meanwhile(t, rig)
				rig.sweepPass()
			}
			registerAs(t, rig.deps.known, "person:"+gatePerson, previous)
			if row.claims {
				rig.requireNothingToldOf(t, previous)
			}
			rig.stop(t, previous)
			rig.requireHandedOver(t, 1, previous)
			rig.requireNothingToldOf(t, previous)
			rig.requireHandedOver(t, 1, previous)
		})
	}
}
