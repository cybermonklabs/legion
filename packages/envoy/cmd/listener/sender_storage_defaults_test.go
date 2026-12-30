package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASenderStampWithoutStorageAuthorizationContainsOnlyItsSessionID(t *testing.T) {
	t.Parallel()
	const sender = "ses_storage_defaults_sender"
	client := setupPublishTestClient(t)
	rig := openStampRig(t, client)
	rig.register(t, sender, session.SessionEntry{SelfSubscribed: true, MachineID: "private-machine", Dir: "/private/folder", Title: "private title", Projects: []string{"PRIV"}})
	for _, row := range []struct {
		name    string
		private *privateProjects
		auth    bool
		readers []string
		want    *contracts.EnvelopeSender
	}{
		{"no mail authorization", nil, false, []string{"PRIV"}, &contracts.EnvelopeSender{SessionID: sender}},
		{"an edge listener without a list", privateProjectsFor(config.Service{EdgeProjects: []string{"INFRA", "PRIV"}}, client, nil, nil), true, []string{"PRIV"}, &contracts.EnvelopeSender{SessionID: sender}},
		{"a listener without a consumer grant that has read no list", privateProjectsFor(config.Service{NoSessionConsumerGrant: true}, client, nil, func(string) (string, bool) { return "", false }), true, []string{"PRIV"}, &contracts.EnvelopeSender{SessionID: sender}},
		{"no destination projects", listedCopy("PRIV"), true, nil, &contracts.EnvelopeSender{SessionID: sender}},
		{"an explicit allowed destination", listedCopy("PRIV"), true, []string{"PRIV"}, &contracts.EnvelopeSender{SessionID: sender, Machine: "private-machine", Cwd: "/private/folder", Title: "private title", Roles: []string{}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			if row.auth {
				request := httptest.NewRequest(http.MethodPost, sendRoute, nil).WithContext(ctx)
				ctx = authorizeMailRequest(request, &listenerDeps{privateProjects: row.private, sessions: rig.sessions, registry: rig.registry}).Context()
			}
			stamp := senderStamp(ctx, clock.Real(), rig.registry, rig.sessions, sender, row.readers...)
			if !reflect.DeepEqual(stamp, row.want) {
				t.Fatalf("sender stamp = %+v, want %+v", stamp, row.want)
			}
		})
	}
	if stamp := senderStamp(context.Background(), clock.Real(), rig.registry, rig.sessions, ""); stamp != nil {
		t.Errorf("an empty source session produced %+v, want no stamp", stamp)
	}
}
