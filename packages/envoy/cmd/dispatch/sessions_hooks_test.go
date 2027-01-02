//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheStandInForSessionsKeepsEachMemberOfAPresenceRecord(t *testing.T) {
	t.Parallel()
	session := envoytest.Live("s1", "planner", "btw", "steer")
	session.Dir, session.Plugin, session.PluginVersion = "/srv/work", "a-plugin", "1.2.3"
	session.MachineID, session.Host, session.MachineLabel = "a-machine", "a-host", "the build machine"
	session.TmuxPlace = &native.TmuxPlace{
		Socket: "/tmp/tmux-1000/default", ServerPID: "4242", SessionName: "work", WindowID: "@1", WindowIndex: 2,
		WindowName: "agents", PaneID: "%3", PaneIndex: 1, Zoomed: true,
	}
	want, _ := session.Record()
	front := apitest.NewSessionsFront(t, envoytest.New(t, session).Sessions(nil))
	standIn := &standInSessions{url: front.URL + "/__envoy/"}
	held, err := standIn.Present(testwait.Context(t), []string{"s1"})
	if err != nil {
		t.Fatalf("read the presence of s1: %v", err)
	}
	if entries := held["s1"].Entries; len(entries) != 1 || entries[0].Record == nil || !reflect.DeepEqual(*entries[0].Record, want) {
		t.Errorf("the presence of s1 = %+v, want the one record %+v", held["s1"], want)
	}
}

func TestTheStandInForSessionsNamesTheSessionOfARecordItCannotRead(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"s1","stored_at":1,"record":{"SessionID":"s1"}}]`))
	}))
	testcleanup.Add(t, server.Close)
	standIn := &standInSessions{url: server.URL + "/__envoy/"}
	if _, err := standIn.EverySession(testwait.Context(t)); err == nil || !strings.Contains(err.Error(), "the presence record of session s1") {
		t.Errorf("a record with no name that the wire uses: %v, want an error that names s1", err)
	}
}
