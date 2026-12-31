package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	dispatchstore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	dispatchstoretest "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var startWatch = flag.Duration("startwatch", 0, "watch the durable-refusal and JetStream-unavailable listeners stay live and unready for this duration after their first refusal or answer (0 disables)")

const rigHuman = "alice"

func TestMain(m *testing.M) {
	codelessRefusals.Lock()
	codelessRefusals.recording = true
	codelessRefusals.Unlock()
	if err := flag.Set("test.parallel", strconv.Itoa(listenerTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Run(func() int {
		return dispatchstoretest.RunProcesses(0, 0, func(int) int { return failOnCodelessRefusals(testwait.Run(m)) }, false)
	}))
}

// failOnCodelessRefusals fails a run in which any test drove the listener to a 503 refusal that
// names no listenerwire code (requireRefusalCode), whichever test it was and whether or not that
// test read the answer, and prints the first such bodies with the stacks that wrote them.
func failOnCodelessRefusals(code int) int {
	codelessRefusals.Lock()
	seen := append([]string(nil), codelessRefusals.seen...)
	codelessRefusals.Unlock()
	if len(seen) == 0 {
		return code
	}
	for _, refusal := range seen[:min(len(seen), 10)] {
		fmt.Fprintf(os.Stderr, "a 503 refusal named no listenerwire code:\n%s\n", refusal)
	}
	fmt.Fprintf(os.Stderr, "FAIL: %d 503 refusals named no listenerwire code\n", len(seen))
	return max(code, 1)
}

func migratedDispatchDatabase(t *testing.T) *dispatchstore.Store {
	t.Helper()
	ctx := context.Background()
	database := dispatchstoretest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, rigHuman); err != nil {
		t.Fatalf("record %s as having signed in: %v", rigHuman, err)
	}
	return database
}
