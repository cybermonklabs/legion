//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// This file is part of the driver of scripts/e2e/legion-state-snapshot.sh
// (legion_state_snapshot_live_test.go): the issues a check creates and the moves it makes of them on
// a daemon, and its reads of a project's state lane on the admin connection, the drop of a message
// among them.

// ---- the issues and their moves -----------------------------------------------------------------

// createIssue creates a root of project as a session, carrying the legion label, which the person
// then hands to Legion (admitToPlanning), and keeps it under name.
func (r *snapshotRun) createIssue(tr *snapshotTranscript, name, project, title string) scratchIssue {
	r.t.Helper()
	var created scratchIssue
	dispatchCallAs(r.t, r.disp.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": personHandoverSpec, "labels": []string{"legion"}, "force": true,
	}, &created, asSession)
	if created.Key == "" || created.PrimaryArtifactID == "" {
		r.t.Fatalf("Dispatch created %q as %+v; want a key and a primary document", title, created)
	}
	r.issues[name] = created
	tr.say("created %s (%q) in triage, labelled legion, as a session", created.Key, title)
	return created
}

// snapshotMover is a daemon a check moves issues on: one of this checkout in this process, or one
// of the base commit in the base driver's.
type snapshotMover interface {
	admitToPlanning(key, artifact string)
	hold(key string)
	release(key string)
	api() *daemon
	name() string
}

// move makes one move of key on m, records the phase m's state route shows after it among key's
// moves, and says so. kind is admit (the admission and the planning its architect's registration
// starts, two moves), hold or release.
func (r *snapshotRun) move(tr *snapshotTranscript, m snapshotMover, kind, key string) {
	r.t.Helper()
	switch kind {
	case "admit":
		issue := r.issueByKey(key)
		m.admitToPlanning(key, issue.PrimaryArtifactID)
		r.moves[key] = append(r.moves[key], snapshotPhaseAdmitted, snapshotPhasePlanning)
		tr.say("the person set %s todo; %s admitted it and launched its architect, whose registration of its design (the design gate off) started its planning: %s moved admitted, then planning", key, m.name(), key)
		return
	case "hold", "release":
	default:
		r.t.Fatalf("no move %q", kind)
	}
	shown := r.step(m, kind, key)
	how := "the planner's failure (intake.ClaimFailed) held it"
	if kind == "release" {
		how = "the operator's retry of the planner (intake.RestartPhase) gave it its phase back"
	}
	tr.say("%s on %s: %s moved to %s; its moves so far %v", how, m.name(), key, shown, r.moves[key])
}

// step makes one hold or one release of key on m and records the phase m's state route shows after
// it among key's moves, which it answers.
func (r *snapshotRun) step(m snapshotMover, kind, key string) string {
	r.t.Helper()
	if kind == "release" {
		m.release(key)
	} else {
		m.hold(key)
	}
	shown := string(m.api().state().Issues[key].Phase)
	r.moves[key] = append(r.moves[key], shown)
	return shown
}

// toggle makes n moves of key on m, holding it where its last move left it at planning and giving
// it its planning back where it is held, records each among key's moves, and says so once.
func (r *snapshotRun) toggle(tr *snapshotTranscript, m snapshotMover, key string, n int) {
	r.t.Helper()
	from := len(r.moves[key])
	for range n {
		kind := "hold"
		if moves := r.moves[key]; len(moves) > 0 && moves[len(moves)-1] == snapshotPhaseHeld {
			kind = "release"
		}
		r.step(m, kind, key)
	}
	tr.say("%d moves of %s on %s, the planner's failure (intake.ClaimFailed) holding it and the operator's retry of the planner (intake.RestartPhase) giving it its planning back in turn: %s moved %v",
		n, key, m.name(), key, r.moves[key][from:])
}

func (r *snapshotRun) issueByKey(key string) scratchIssue {
	for _, issue := range r.issues {
		if issue.Key == key {
			return issue
		}
	}
	r.t.Fatalf("no issue %s was created by the run", key)
	return scratchIssue{}
}

// ---- the state lane on the admin connection -----------------------------------------------------

// snapshotLaneMessage is one message of a project's state lane, as the stream holds it: its stream
// sequence and the daemon's message the envelope carries, events or a snapshot part.
type snapshotLaneMessage struct {
	StreamSeq uint64          `json:"-"`
	Project   string          `json:"project"`
	Run       string          `json:"run"`
	StateID   string          `json:"stateId"`
	FirstSeq  int64           `json:"firstSeq"`
	Seq       int64           `json:"seq"`
	Events    []snapshotEvent `json:"events"`
	Snapshot  *struct {
		RequestID string `json:"requestId"`
		Part      int    `json:"part"`
		Parts     int    `json:"parts"`
		Error     string `json:"error"`
	} `json:"snapshot"`
}

type snapshotEvent struct {
	Seq     int64  `json:"seq"`
	Kind    string `json:"kind"`
	Issue   string `json:"issue"`
	Changes []struct {
		Field string          `json:"field"`
		Role  string          `json:"role"`
		Old   json.RawMessage `json:"old"`
		New   json.RawMessage `json:"new"`
	} `json:"changes"`
}

// movesPhase says whether the message moves issue's phase to to.
func (m snapshotLaneMessage) movesPhase(issue, to string) bool {
	for _, event := range m.Events {
		for _, change := range event.Changes {
			if event.Issue == issue && change.Field == "phase" && string(change.New) == strconv.Quote(to) {
				return true
			}
		}
	}
	return false
}

// boots says whether the message carries a boot event.
func (m snapshotLaneMessage) boots() bool {
	return slices.ContainsFunc(m.Events, func(event snapshotEvent) bool { return event.Kind == "boot" })
}

// describe is the message as a line: its sequences and each change it carries.
func (m snapshotLaneMessage) describe() string {
	if m.Snapshot != nil {
		if m.Snapshot.Error != "" {
			return fmt.Sprintf("stream %d: the error %q answering request %s", m.StreamSeq, m.Snapshot.Error, m.Snapshot.RequestID)
		}
		if m.Snapshot.Part == 0 {
			return fmt.Sprintf("stream %d: snapshot part 0, the acceptance of request %s", m.StreamSeq, m.Snapshot.RequestID)
		}
		return fmt.Sprintf("stream %d: snapshot part %d of %d of request %s", m.StreamSeq, m.Snapshot.Part, m.Snapshot.Parts, m.Snapshot.RequestID)
	}
	var changes []string
	for _, event := range m.Events {
		if event.Kind != "change" {
			changes = append(changes, event.Kind)
			continue
		}
		for _, change := range event.Changes {
			field := change.Field
			if change.Role != "" {
				field += "(" + change.Role + ")"
			}
			changes = append(changes, fmt.Sprintf("%s %s %s→%s", event.Issue, field, change.Old, change.New))
		}
	}
	return fmt.Sprintf("stream %d: run %s, seq %d-%d: %s", m.StreamSeq, m.Run, m.FirstSeq, m.Seq, strings.Join(changes, "; "))
}

// snapshotLane is project's state lane, as its daemon publishes it (notify.StateTopic of the
// project's token).
func snapshotLane(t *testing.T, project string) string {
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", project, err)
	}
	return notify.StateTopic(token)
}

func (r *snapshotRun) stream() jetstream.Stream {
	r.t.Helper()
	stream, err := r.admin.Stream(r.t.Context(), snapshotStream)
	if err != nil {
		r.t.Fatalf("read the stream %s: %v", snapshotStream, err)
	}
	return stream
}

// laneEnd is the stream sequence of project's newest state-lane message, 0 for none.
func (r *snapshotRun) laneEnd(project string) uint64 {
	r.t.Helper()
	message, err := r.stream().GetLastMsgForSubject(r.t.Context(), snapshotLane(r.t, project))
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return 0
	}
	if err != nil {
		r.t.Fatalf("read the newest message of %s's state lane: %v", project, err)
	}
	return message.Sequence
}

// laneMessages is every message of project's state lane after the stream sequence after, in order.
func (r *snapshotRun) laneMessages(project string, after uint64) []snapshotLaneMessage {
	r.t.Helper()
	stream, subject := r.stream(), snapshotLane(r.t, project)
	var found []snapshotLaneMessage
	for next := after + 1; ; {
		raw, err := stream.GetMsg(r.t.Context(), next, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return found
		}
		if err != nil {
			r.t.Fatalf("read %s's state lane from stream sequence %d: %v", project, next, err)
		}
		found = append(found, snapshotDecode(r.t, raw.Sequence, raw.Data))
		next = raw.Sequence + 1
	}
}

// laneMessage is the message at stream sequence seq.
func (r *snapshotRun) laneMessage(seq uint64) snapshotLaneMessage {
	r.t.Helper()
	raw, err := r.stream().GetMsg(r.t.Context(), seq)
	if err != nil {
		r.t.Fatalf("read stream message %d: %v", seq, err)
	}
	return snapshotDecode(r.t, raw.Sequence, raw.Data)
}

func snapshotDecode(t *testing.T, seq uint64, data []byte) snapshotLaneMessage {
	var envelope struct {
		Payload string `json:"payload"`
	}
	var message snapshotLaneMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode the envelope of stream message %d: %v", seq, err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil {
		t.Fatalf("decode the state message of stream message %d: %v", seq, err)
	}
	message.StreamSeq = seq
	return message
}

// drop waits for the message after the stream sequence after that moves issue's phase to to, and
// deletes it from the stream on the admin connection, as a bus that lost it would leave Dispatch
// to meet the next message of the project. Dispatch is stopped while it runs.
func (r *snapshotRun) drop(tr *snapshotTranscript, project, issue, to string, after uint64) snapshotLaneMessage {
	r.t.Helper()
	var found snapshotLaneMessage
	r.within(time.Minute, fmt.Sprintf("%s's state lane to hold the message of %s's move to %s", project, issue, to), func() (string, bool) {
		messages := r.laneMessages(project, after)
		for _, message := range messages {
			if message.movesPhase(issue, to) {
				found = message
				return message.describe(), true
			}
		}
		return fmt.Sprintf("%d messages after stream sequence %d, none of them it", len(messages), after), false
	})
	if err := r.stream().DeleteMsg(r.t.Context(), found.StreamSeq); err != nil {
		r.t.Fatalf("delete stream message %d: %v", found.StreamSeq, err)
	}
	tr.say("dropped one state message: deleted %s from %s on the admin connection while Dispatch was stopped", found.describe(), snapshotStream)
	return found
}
