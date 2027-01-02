//go:build e2e

package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (p *liveProof) check(name string, body func()) {
	p.t.Helper()
	started := time.Now()
	fmt.Printf("== %s\n", name)
	defer func() {
		if p.t.Failed() {
			fmt.Printf("FAIL %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	}()
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

func ownerStepsReport(issue, head, note string) string {
	return fmt.Sprintf("{ \"schemaVersion\": 1,\n  \"phase\": \"implement\", \"issue\": %q,\n  \"head\": %q, \"note\": %q }", issue, head, note)
}

type ownerStepsHandoff struct {
	ID          string `json:"id"`
	Phase       string `json:"phase"`
	Version     int    `json:"version"`
	Body        string `json:"body"`
	StepSession string `json:"step_session"`
	Author      struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"author"`
}

func (l *ownerStepsRig) handoffRecorded(issue, word, session, report string) (ownerStepsHandoff, error) {
	t := l.t
	t.Helper()
	var listed []ownerStepsHandoff
	if err := l.personRead("/api/v1/issues/"+issue+"/handoffs", &listed); err != nil {
		t.Fatalf("read the handoffs of %s: %v", issue, err)
	}
	ofWord := slices.DeleteFunc(listed, func(record ownerStepsHandoff) bool { return record.Phase != word })
	if len(ofWord) != 1 {
		return ownerStepsHandoff{}, fmt.Errorf("%s holds %d %s records, want the one the completion wrote: %+v", issue, len(ofWord), word, ofWord)
	}
	var read ownerStepsHandoff
	if err := l.personRead("/api/v1/handoffs/"+ofWord[0].ID, &read); err != nil {
		t.Fatalf("read the %s record %s of %s: %v", word, ofWord[0].ID, issue, err)
	}
	if !writtenForStep(read.Author.Kind, read.Author.ID, read.StepSession, issue, session) {
		return ownerStepsHandoff{}, fmt.Errorf("%s's %s record %s was written by %+v for session %q, want %s for the session %s the claim registered",
			issue, word, read.ID, read.Author, read.StepSession, dispatch.DaemonSession(issue), session)
	}
	if read.Body != report {
		return ownerStepsHandoff{}, fmt.Errorf("%s's %s record %s holds the body %q, want the completion's report %q", issue, word, read.ID, read.Body, report)
	}
	return read, nil
}

func standingWait(s api.State, key string) *api.WaitView {
	for _, wait := range s.Issues[key].Waits {
		if wait != nil {
			return wait
		}
	}
	return nil
}

func (l *ownerStepsRig) awaitNoSlot(key string, declared api.WaitView) {
	t := l.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, key+" to give its admission slot back for its worker's declared wait "+declared.ID, l.d.stateMeets(func(s api.State) bool {
		stands := standingWait(s, key)
		return !slices.Contains(s.Admission.Active, key) && stands != nil && stands.ID == declared.ID
	}))
}

func (l *ownerStepsRig) awaitSlot(key string) {
	t := l.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, key+" to take its admission slot back once its worker's wait ended", l.d.stateMeets(func(s api.State) bool {
		return slices.Contains(s.Admission.Active, key) && standingWait(s, key) == nil
	}))
}

func (l *ownerStepsRig) settlementTold(c *stepClaimant, number int) []listenerPublish {
	l.t.Helper()
	named := fmt.Sprintf("%s#%d", liveRepo, number)
	var told []listenerPublish
	for _, published := range l.notices.acceptedOn(notify.RoleTopicPrefix + string(c.token)) {
		if strings.Contains(published.Payload, named) {
			told = append(told, published)
		}
	}
	return told
}

func (l *ownerStepsRig) awaitSettlementTold(c *stepClaimant, number int) listenerPublish {
	t := l.t
	t.Helper()
	var told []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, fmt.Sprintf("the settlement of %s#%d told to %s", liveRepo, number, c.token), func() bool {
		told = l.settlementTold(c, number)
		return len(told) > 0
	})
	return told[0]
}
