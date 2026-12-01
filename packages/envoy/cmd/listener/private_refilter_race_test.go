package main

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/privatebucket"
)

// A project turns closing just after a session that sees it registered to follow one of its
// issues, and Dispatch stores the project's events in the private form from the moment it has put
// the key, with no wait for any listener: the first of them can reach the hub before this
// listener's view has applied the key, so before any write gives the session's consumer the
// project's private filters. Every event of the project stored after the key's put must still
// reach the session (the rewind rule, dispatch://INFRA-6179/comment/d3047ff5-7bf4-4c3c-982a-8e6fa81be10b),
// named by its public subject, whatever the order of the registration's own filter write, the
// event, the view's apply and the refilter. Each round is a project and a session of its own, so
// one listener sees the race several times.
func TestAPrivateEventStoredAsTheKeyArrivesReachesTheSessionThatSeesIt(t *testing.T) {
	t.Parallel()
	const member = "race-member@example.com"
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	for round := range 6 {
		project := fmt.Sprintf("RACE%d", round)
		session := fmt.Sprintf("ses_race_%d", round)
		issue := fmt.Sprintf("notifications.dispatch.issue.%s-1.>", project)
		event := fmt.Sprintf("notifications.dispatch.issue.%s.%s-1.comment.created", project, project)
		follower := rig.startSession(t, rig.token(session, member, project), session, issue)
		rig.putValue(t, privatebucket.NewProject(project, nil, []string{member}))
		var events []string
		for n := range 5 {
			item := newEnvelope("agent", event, fmt.Sprintf("event %d of %s, stored right after its key", n, project))
			storeAsDispatch(t, rig, contracts.PrivateSubject(project, event), item)
			events = append(events, item.EventID)
		}
		for n, id := range events {
			if subject := envoySubject(follower.awaitFrame(t, id)); subject != event {
				t.Fatalf("round %d: the frame of event %d names %q in Envoy-Subject, want the public %s", round, n, subject, event)
			}
		}
	}
}
