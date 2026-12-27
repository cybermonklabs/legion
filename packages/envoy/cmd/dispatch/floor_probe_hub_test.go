package main

import "testing"

func TestTheFloorProbesHubIsItsFirstServerWithoutACredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		urls []string
		want string
	}{
		{[]string{"nats://hub.example:4222"}, "hub.example:4222"},
		{[]string{"nats://example-user:example-secret@hub.example:4222", "nats://other.example:4222"}, "hub.example:4222"},
		{[]string{"hub.example:4222"}, "hub.example:4222"},
		{[]string{"wss://hub.example/nats"}, "hub.example"},
		{nil, "127.0.0.1:4222"},
	} {
		if got := natsHub(tc.urls); got != tc.want {
			t.Errorf("natsHub(%q) = %q, want %q", tc.urls, got, tc.want)
		}
	}
}
