package gateway

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestPeerUsersNeedOneListedPersonEach(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{"alice": true, "bob": true}
	good := map[uint32]PeerUser{
		1001: {Name: "alice", Actor: event.Person("alice@example.com")},
		1002: {Name: "bob", Actor: event.Person("bob@example.com")},
	}
	if err := validatePeerUsers(allowed, good); err != nil {
		t.Fatalf("a complete table was refused: %v", err)
	}
	for name, peers := range map[string]map[uint32]PeerUser{
		"missing tool user": {1001: {Name: "alice", Actor: event.Person("alice@example.com")}},
		"unlisted account": {
			1001: {Name: "alice", Actor: event.Person("alice@example.com")},
			1002: {Name: "bob", Actor: event.Person("bob@example.com")},
			1003: {Name: "carol", Actor: event.Person("carol@example.com")},
		},
		"shared person": {
			1001: {Name: "alice", Actor: event.Person("alice@example.com")},
			1002: {Name: "bob", Actor: event.Person("alice@example.com")},
		},
		"two uids for one account": {
			1001: {Name: "alice", Actor: event.Person("alice@example.com")},
			1002: {Name: "bob", Actor: event.Person("bob@example.com")},
			1003: {Name: "alice", Actor: event.Person("alice@example.com")},
		},
		"root": {
			0:    {Name: "alice", Actor: event.Person("alice@example.com")},
			1002: {Name: "bob", Actor: event.Person("bob@example.com")},
		},
		"no person": {
			1001: {Name: "alice", Actor: event.Person("")},
			1002: {Name: "bob", Actor: event.Person("bob@example.com")},
		},
		"session instead of a person": {
			1001: {Name: "alice", Actor: event.SessionActor(uuid.New())},
			1002: {Name: "bob", Actor: event.Person("bob@example.com")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validatePeerUsers(allowed, peers); err == nil {
				t.Fatalf("%s was accepted", name)
			}
		})
	}
	if err := validatePeerUsers(nil, good); err == nil {
		t.Fatal("peer users without a tool-user list were accepted")
	}
}

func TestAPeerSpeaksOnlyForItsOwnIdentity(t *testing.T) {
	t.Parallel()
	peers := map[uint32]PeerUser{
		1001: {Name: "alice", Actor: event.Person("alice@example.com")},
		1002: {Name: "bob", Actor: event.Person("bob@example.com")},
	}
	for uid, want := range map[uint32]PeerUser{1001: peers[1001], 1002: peers[1002]} {
		actor, toolUser, err := unixPeerActor(UnixPeer{UID: uid}, peers)
		if err != nil || actor != want.Actor || toolUser != want.Name {
			t.Fatalf("uid %d = %s, %q, %v; want %s, %q", uid, actor, toolUser, err, want.Actor, want.Name)
		}
	}
	if _, _, err := unixPeerActor(UnixPeer{UID: 1003}, peers); err == nil {
		t.Fatal("an unmapped uid was admitted")
	}
	if _, _, err := unixPeerActor(UnixPeer{UID: 0}, peers); err == nil {
		t.Fatal("root was admitted")
	}
	sid := uuid.New()
	actor, toolUser, err := unixPeerActor(UnixPeer{UID: 1003, IsTool: true, Session: sid}, peers)
	if err != nil || actor != event.SessionActor(sid) || toolUser != "" {
		t.Fatalf("tool peer = %s, %q, %v", actor, toolUser, err)
	}
	if _, _, err := unixPeerActor(UnixPeer{UID: 1001, IsTool: true}, peers); err == nil {
		t.Fatal("a tool peer without a session was admitted")
	}
}
