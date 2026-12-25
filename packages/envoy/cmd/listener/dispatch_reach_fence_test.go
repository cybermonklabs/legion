package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFirstLegionAffiliationKeepsSessionReachUnreadUntilCanonicalWrite(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	useDispatchPrincipal(rig.deps, testDispatchPrincipal)
	read := dispatchReachTestReader(t, rig.identity, rig.issuer)
	const id = "ses_reach_legion_writer_cut"
	token := rig.personToken(id)
	requireStatus(t, rig.subscribe(t, token, id), http.StatusOK, "the authenticated registration")
	before := requireDispatchReach(t, read(id), id, nil, nil)
	var entry legionagents.Entry
	if err := json.Unmarshal([]byte(legionEntry(id, "INFRA-448", "architect", time.Now().UTC().Format(time.RFC3339))), &entry); err != nil {
		t.Fatal(err)
	}
	armed := make(chan struct{}, 1)
	continueWrite := make(chan struct{}, 1)
	result := make(chan error, 1)
	ctx := testwait.Context(t)
	go func() {
		_, err := rig.agents.Put(ctx, entry, func(ctx context.Context, sessionID, previousGeneration string, creating bool, write func(string) error) error {
			return guardLegionAffiliation(rig.deps)(ctx, sessionID, previousGeneration, creating, func(generation string) error {
				armed <- struct{}{}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-continueWrite:
					return write(generation)
				}
			})
		})
		result <- err
	}()
	testwait.Receive(t, "the first affiliation writer to arm its fence", armed)
	requireStatus(t, read(id), http.StatusServiceUnavailable, "scope read before the armed affiliation commits")
	continueWrite <- struct{}{}
	if err := testwait.Receive(t, "the affiliation writer to finish", result); err != nil {
		t.Fatal(err)
	}
	after := requireDispatchReach(t, read(id), id, nil, []string{"legion-infra-infra-448-architect"})
	if after.Revision == before.Revision {
		t.Fatal("the first affiliation did not move the scope revision")
	}
}
