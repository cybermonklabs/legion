package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

func TestTheBinaryClearsADoubtInTheSignInListAndNoOtherStop(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	binary, databaseURL := buildBroker(t), storetest.URL(t)
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	schema, err := natslogin.MigratedSchema(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	list, service := signinlist.Store{Pool: st.Pool, Schema: schema, Source: "example-signin"}, signinendstest.New("h1")
	position := func() signinends.Position {
		t.Helper()
		start, _, err := list.Start(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return start.Position
	}
	read := func(want error) {
		t.Helper()
		start, _, err := list.Start(ctx)
		if err == nil {
			_, err = signinends.Reader{Client: service}.Read(ctx, start, list.Apply)
		}
		if !errors.Is(err, want) {
			t.Fatalf("the read of the list ended with %v, want %v", err, want)
		}
	}
	run := func(exit int, args ...string) string {
		t.Helper()
		return runBrokerCommand(t, binary, databaseURL, "http://127.0.0.1:9", exit, append([]string{clearSignInDoubtCommand}, args...)...)
	}
	service.End("token", "token-1")
	service.End("token", "token-2")
	read(nil)
	read(nil)
	if out := run(1, "example-signin"); !strings.Contains(out, "nothing was changed") || position() != service.Position() {
		t.Errorf("on a healthy list the command printed %q and left the position %v, want %v", out, position(), service.Position())
	}

	service.Rewind(1)
	read(signinends.ErrBroken)
	if out := run(1, "another-source"); !strings.Contains(out, "nothing was changed") {
		t.Errorf("for a source that has no list the command printed %q", out)
	}
	out := run(0, "example-signin")
	for _, want := range []string{
		"source: example-signin\n", "reason: the list has gone back from entry 2 to entry 1\n", "stopped since: 20", "applied up to: entry 2 of the history h1\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the command printed %q, want %q in it", out, want)
		}
	}
	if got := position(); got != (signinends.Position{}) {
		t.Errorf("after the command the position is %v, want none", got)
	}
	run(1, "example-signin")
	if out := run(2); !strings.Contains(out, "usage: broker "+clearSignInDoubtCommand+" <source>") {
		t.Errorf("without a source the command printed %q, want its usage", out)
	}
}
