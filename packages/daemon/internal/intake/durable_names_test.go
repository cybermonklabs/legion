package intake

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsversion"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon's durables on fresh names (ConsumerSpec.Names, durable_names.go): the compatibility
// rows of the fixed names, the refusals of the fresh ones, and the readers, the checkpoints and
// the operator's cleanup on the selection record. The race regressions are in
// durable_names_race_test.go and, on the hooked server, durable_names_forced_order_test.go.

// On fixed names, the default and "fixed" alike, OpenConsumers is main's: it creates the three
// fixed names, updates them at the next boot, and writes nothing to intake_consumers, whose
// sentinel is all it reads (TestFixedNamesRefuseADatabaseTheCutoverConverted): with the table gone
// it opens the same.
func TestFixedNamesAreTodaysNamesAndReadNoSelectionRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mode    consumernames.Mode
		noTable bool
	}{
		{name: "the default"},
		{name: "fixed", mode: consumernames.ModeFixed},
		{name: "fixed with no selection table", mode: consumernames.ModeFixed, noTable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.noTable {
				if _, err := pool.Exec(context.Background(), `drop table intake_consumers`); err != nil {
					t.Fatalf("drop the selection table: %v", err)
				}
			}
			js, stream := testJetStream(t)
			calls := watchConsumerCalls(t, js.Conn())
			spec := consumerSpec(&lockedBuffer{})
			spec.Names = tc.mode
			fixed := fixedNames(spec.Project)

			openIntake(t, js, pool, spec)
			if created := calls.created(t); !slices.Equal(created, fixed) {
				t.Fatalf("the first boot created %v, want the fixed names %v", created, fixed)
			}
			openIntake(t, js, pool, spec)
			if created := calls.created(t); !slices.Equal(created, fixed) {
				t.Fatalf("after the second boot the creates are %v, want the first boot's alone, %v", created, fixed)
			}
			want := slices.Sorted(slices.Values(fixed))
			if names := consumerNames(t, stream); !slices.Equal(names, want) {
				t.Fatalf("the stream holds %v, want %v", names, want)
			}
			if !tc.noTable {
				if rows := selectionRows(t, pool); rows != 0 {
					t.Fatalf("intake_consumers holds %d rows after two boots on fixed names, want none", rows)
				}
			}
		})
	}
}

// On fresh names each durable's consumer is reached on a NATS connection of its own, named for its
// generation, <logical>/<generation> (GenerationConnection), which a grant held to the daemon's
// projects admits that one consumer on: the boot opens one for each current, a consumer made again
// gets its own and the gone one's is closed, and Close closes them all. The control is the fixed
// names, which open no connection beside the daemon's own.
func TestEachFreshNameIsReachedOnAConnectionOfItsOwn(t *testing.T) {
	t.Parallel()
	connections := func(t *testing.T, project string) []string {
		t.Helper()
		var names []string
		for _, connection := range testnats.Connections(t) {
			if strings.HasPrefix(connection.Name, "legion-go-"+project+"-") {
				names = append(names, connection.Name)
			}
		}
		slices.Sort(names)
		return names
	}
	t.Run("control: fixed names", func(t *testing.T) {
		pool := migratedPool(t)
		js, _ := testJetStream(t)
		spec := consumerSpec(&lockedBuffer{})
		openIntake(t, js, pool, spec)
		if names := connections(t, spec.Project); len(names) != 0 {
			t.Fatalf("fixed names opened the connections %v, want none beside the daemon's own", names)
		}
	})
	t.Run("fresh names", func(t *testing.T) {
		pool := migratedPool(t)
		cutover(t, pool, consumernames.CutoverDone)
		js, stream, _ := freshJetStream(t)
		spec := freshSpec(t, &lockedBuffer{}, js)
		want := func() []string {
			var names []string
			for _, logical := range fixedNames(spec.Project) {
				names = append(names, GenerationConnection(currentName(t, pool, logical)))
			}
			slices.Sort(names)
			return names
		}
		awaitConnections := func(what string, want []string) {
			t.Helper()
			testwait.Eventually(t, what, func() bool { return slices.Equal(connections(t, spec.Project), want) })
		}
		first := openIntake(t, js, pool, spec)
		awaitConnections("one connection for each current, named for its generation", want())
		wake := WakeConsumerName(spec.Project)
		gone := currentName(t, pool, wake)
		if GenerationConnection(gone) != wake+"/"+strings.TrimPrefix(gone, wake+"~") {
			t.Fatalf("GenerationConnection(%s) = %s, want the logical name, '/' and the generation", gone, GenerationConnection(gone))
		}
		// The auth service's grant (natsgrant's DaemonGenerationConnection and its held scope)
		// tests this very pair, so a change to either side's rule fails its own test.
		if got, want := GenerationConnection("legion-go-PUB-github~RFuDfoOI3HLgXUdIZvZnZx"), "legion-go-PUB-github/RFuDfoOI3HLgXUdIZvZnZx"; got != want {
			t.Fatalf("GenerationConnection = %s, want %s, the name the grant reads a generation from", got, want)
		}
		first.Close()
		awaitConnections("no connection once the consumers are closed", nil)

		if err := stream.DeleteConsumer(context.Background(), gone); err != nil {
			t.Fatalf("delete %s outside the daemon: %v", gone, err)
		}
		second := openIntake(t, js, pool, spec)
		if again := currentName(t, pool, wake); again == gone {
			t.Fatalf("the boot after %s went selected it again", gone)
		}
		awaitConnections("the gone consumer's connection closed and its successor's open", want())
		second.Close()
		awaitConnections("no connection once the consumers are closed", nil)
	})
}

// On fixed names the daemon reads its database's cutover marker at the boot and refuses to start
// once the operator's convert has written "done", naming consumer_names: the fixed names it would
// create are the ones the cutover converted away, so creating them again would run today's race on
// a converted store. With no marker, before any cutover, and after a rollback, which restores the
// fixed names, it opens them as main does.
func TestFixedNamesRefuseADatabaseTheCutoverConverted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		marker  string
		write   bool
		refused bool
	}{
		{name: "the cutover done", marker: consumernames.CutoverDone, write: true, refused: true},
		{name: "control: no sentinel"},
		{name: "control: a sentinel before the cutover", write: true},
		{name: "control: after a rollback", marker: consumernames.CutoverRolledBack, write: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.write {
				cutover(t, pool, tc.marker)
			}
			js, stream := testJetStream(t)
			calls := watchConsumerCalls(t, js.Conn())
			spec := consumerSpec(&lockedBuffer{})
			spec.Names = consumernames.ModeFixed

			consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
			if !tc.refused {
				if err != nil {
					t.Fatalf("OpenConsumers = %v, want the fixed names opened", err)
				}
				if created := calls.created(t); !slices.Equal(created, fixedNames(spec.Project)) {
					t.Fatalf("the boot created %v, want the fixed names", created)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "consumer_names") || !strings.Contains(err.Error(), "fresh") {
				t.Fatalf("OpenConsumers = %v, %v; want a refusal naming consumer_names and fresh", consumers, err)
			}
			if touched := calls.touched(t); len(touched) != 0 {
				t.Fatalf("the refused boot sent the server %v, want no consumer call", touched)
			}
			if names := consumerNames(t, stream); len(names) != 0 {
				t.Fatalf("the stream holds %v after the refused boot, want no consumer", names)
			}
		})
	}
}

// On fixed names the daemon reads its cutover marker again at every reconnect of its NATS
// connection, not only at its boot: a daemon whose connection comes back after the operator's
// convert, with no restart, stops at that reconnect, naming consumer_names, and never creates the
// fixed name the convert removed. The control is today's start-only build, which goes on and
// creates legion-go-<P>-github again at its next repositories change.
func TestFixedNamesStopAtTheFirstReconnectAfterTheCutover(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Names = consumernames.ModeFixed
	consumers := openIntake(t, js, pool, spec)
	ran := make(chan error, 1)
	running, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	go func() { ran <- consumers.Run(running, factMarks()) }()
	github := githubConsumerName(spec.Project)

	// The operator's convert: the marker done, the fixed names deleted.
	cutover(t, pool, consumernames.CutoverDone)
	for _, name := range fixedNames(spec.Project) {
		if err := stream.DeleteConsumer(context.Background(), name); err != nil {
			t.Fatalf("delete %s as the convert does: %v", name, err)
		}
	}
	before := js.Conn().Stats().Reconnects
	if err := js.Conn().ForceReconnect(); err != nil {
		t.Fatalf("force the daemon's connection to reconnect: %v", err)
	}
	testwait.Eventually(t, "the daemon's connection reconnected", func() bool {
		return js.Conn().Stats().Reconnects > before && js.Conn().IsConnected()
	})
	// The repositories change that comes right after the reconnect: the start-only build creates
	// the fixed GitHub name again here.
	widgets := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}
	if err := consumers.SetRepositories(context.Background(), widgets); err == nil || !strings.Contains(err.Error(), "consumer_names") {
		t.Errorf("SetRepositories after the reconnect = %v, want the refusal naming consumer_names", err)
	}
	if heldInfo(t, stream, github) != nil {
		t.Errorf("the stream holds %s again after the cutover", github)
	}
	// Run ends: on the refusal, or on its consumers the convert deleted, whichever it meets first;
	// either way the daemon restarts, and its boot refuses the converted store.
	select {
	case err := <-ran:
		if err == nil {
			t.Fatal("Run after a reconnect past the cutover ended with no error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run goes on after a reconnect past the cutover, want it stopped")
	}
}

// The watch beside Run alone ends a fixed daemon at a reconnect past the cutover: the marker reads
// done, the fixed consumers stay on the stream (so no consumer of Run's ends), no repositories
// change comes, and Run still ends with the refusal naming consumer_names. The control is Run with
// no watch, which goes on consuming.
func TestAFixedRunEndsAtAReconnectPastTheCutoverWithNoOtherCause(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, _ := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Names = consumernames.ModeFixed
	consumers := openIntake(t, js, pool, spec)
	ran := make(chan error, 1)
	running, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	go func() { ran <- consumers.Run(running, factMarks()) }()

	cutover(t, pool, consumernames.CutoverDone)
	select {
	case err := <-ran:
		t.Fatalf("Run ended before any reconnect: %v", err)
	case <-time.After(2 * markerCheckEvery):
	}
	before := js.Conn().Stats().Reconnects
	if err := js.Conn().ForceReconnect(); err != nil {
		t.Fatalf("force the daemon's connection to reconnect: %v", err)
	}
	testwait.Eventually(t, "the daemon's connection reconnected", func() bool {
		return js.Conn().Stats().Reconnects > before && js.Conn().IsConnected()
	})
	select {
	case err := <-ran:
		if !errors.Is(err, errStoreConverted) || !strings.Contains(err.Error(), "consumer_names") {
			t.Fatalf("Run after a reconnect past the cutover = %v, want the refusal naming consumer_names", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run goes on after a reconnect past the cutover, want it ended by the marker's refusal")
	}
}

// A fresh daemon creates each durable under a fresh name of its logical one, carrying the logical
// name in its metadata, at the native policy a new project has today (DeliverNew) even under the
// sentinel's boundary, with the record's start the created consumer's own delivered sequence + 1
// and its last floor written, tagged with the sentinel's stream identity; no fixed name is made.
// The next boot keeps each consumer and writes its floor again. The daemon's checkpoint stays keyed
// by the logical name across the two boots, so a fact applied once is applied once (family 8).
func TestAFreshDaemonCreatesEachDurableAtAFreshNameAndKeepsItAcrossBoots(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	calls := watchConsumerCalls(t, js.Conn())
	spec := freshSpec(t, &lockedBuffer{}, js)
	spec.CheckpointEvery = 100 * time.Millisecond
	before := publishWakes(t, js, 2)

	stop := startConsume(t, js, spec, pool, factMarks())
	logicals := fixedNames(spec.Project)
	currents := map[string]string{}
	for _, logical := range logicals {
		rec := selectionOf(t, pool, logical)
		if !isFresh(logical, rec.Current) || rec.Op != nil {
			t.Fatalf("the record of %s = %+v, want a fresh name of it selected and no operation open", logical, rec)
		}
		info := heldInfo(t, stream, rec.Current)
		if info == nil {
			t.Fatalf("the stream does not hold %s, the current of %s", rec.Current, logical)
		}
		if info.Config.Metadata[consumernames.LogicalMetadataKey] != logical || info.Config.DeliverPolicy != jetstream.DeliverNewPolicy {
			t.Fatalf("%s is %v with metadata %v, want DeliverNew and %s=%s", rec.Current, info.Config.DeliverPolicy, info.Config.Metadata, consumernames.LogicalMetadataKey, logical)
		}
		if rec.Start != info.Delivered.Stream+1 || rec.Start != before[1]+1 {
			t.Fatalf("the record of %s saves start %d, want the created consumer's own delivered sequence + 1, %d (the stream's end at its create, %d)", logical, rec.Start, info.Delivered.Stream+1, before[1]+1)
		}
		if lf := rec.LastFloor; lf == nil || lf.Name != rec.Current || lf.StreamID != sentinelStreamID || lf.Floor != info.AckFloor.Stream {
			t.Fatalf("the record of %s holds the last floor %+v, want %s's floor %d tagged %s", logical, rec.LastFloor, rec.Current, info.AckFloor.Stream, sentinelStreamID)
		}
		currents[logical] = rec.Current
	}
	github := githubConsumerName(spec.Project)
	first := publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	assertAcknowledgedThrough(t, stream, currents[github], first)
	testwait.Eventually(t, "the first event applied", func() bool { return slices.Equal(writeHandlers(t, pool), []string{"pr-1"}) })
	testwait.Eventually(t, "the first event was checkpointed", func() bool { return storedStreamSeq(t, pool, github) == int64(first.Sequence) })
	stop()
	if seq := storedStreamSeq(t, pool, github); seq != int64(first.Sequence) {
		t.Fatalf("the checkpoint of %s is at %d, want the applied message's %d, kept under the logical name", github, seq, first.Sequence)
	}

	stop = startConsume(t, js, spec, pool, factMarks())
	for _, logical := range logicals {
		if rec := selectionOf(t, pool, logical); rec.Current != currents[logical] {
			t.Fatalf("the second boot selected %s for %s, want %s kept", rec.Current, logical, currents[logical])
		}
	}
	if lf := selectionOf(t, pool, github).LastFloor; lf == nil || lf.Floor != first.Sequence {
		t.Fatalf("the second boot wrote the last floor %+v of %s, want %d", lf, github, first.Sequence)
	}
	second := publish(t, js, "notifications.github.sjawhar.legion.pr.2", pullRequestOpenedEnvelope(t, 2))
	assertAcknowledgedThrough(t, stream, currents[github], second)
	testwait.Eventually(t, "the second event applied", func() bool { return len(writeHandlers(t, pool)) >= 2 })
	testwait.Eventually(t, "the second event was checkpointed", func() bool { return storedStreamSeq(t, pool, github) == int64(second.Sequence) })
	stop()
	if got := writeHandlers(t, pool); !slices.Equal(got, []string{"pr-1", "pr-2"}) {
		t.Fatalf("applied %q across two boots, want each event once", got)
	}
	if seq := storedStreamSeq(t, pool, github); seq != int64(second.Sequence) {
		t.Fatalf("the checkpoint of %s is at %d after the second boot, want %d", github, seq, second.Sequence)
	}
	var physicalRows int
	if err := pool.QueryRow(context.Background(), `select count(*) from intake_epochs where consumer like '%~%'`).Scan(&physicalRows); err != nil {
		t.Fatalf("count the checkpoints kept under a physical name: %v", err)
	}
	if physicalRows != 0 {
		t.Fatalf("%d checkpoints are kept under a physical name, want every one under its logical name", physicalRows)
	}
	if created := calls.created(t); len(created) != len(logicals) {
		t.Fatalf("two boots created %v, want one consumer for each of %v", created, logicals)
	}
	calls.noNameCreatedTwice(t, spec.Project)
}

// At the stream's consumer cap a fresh daemon's create is refused, and the daemon dials no
// connection for its retired names: it cannot delete them (its grant has no consumer delete), so
// reading each one first would open a connection per retired name for nothing (consumernames'
// NoDelete). The boot stops with the cap's refusal, and the operator's cleanup frees the slots.
func TestAFreshDaemonAtTheConsumerCapDialsNoRetiredName(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, MaxConsumers: 2})
	spec := freshSpec(t, &lockedBuffer{}, js)
	dispatch := dispatchConsumerName(spec.Project)
	retired := consumernames.FreshName(dispatch)
	for _, name := range []string{retired, "a-consumer-of-someone-else"} {
		if _, err := stream.CreateConsumer(context.Background(), jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
			t.Fatalf("create %s to fill the cap: %v", name, err)
		}
	}
	putRecord(t, pool, dispatch, consumernames.Record{Retired: []string{retired}})
	var dialled []string
	var dialMu sync.Mutex
	connect := spec.Connect
	spec.Connect = func(ctx context.Context, name string) (*nats.Conn, error) {
		dialMu.Lock()
		dialled = append(dialled, name)
		dialMu.Unlock()
		return connect(ctx, name)
	}

	if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); !errors.Is(err, consumernames.ErrConsumerLimit) {
		t.Fatalf("OpenConsumers at the cap = %v, want the cap's refusal", err)
	}
	dialMu.Lock()
	defer dialMu.Unlock()
	if slices.Contains(dialled, GenerationConnection(retired)) {
		t.Fatalf("the daemon dialled %v, %s among them, the connection of a name it retired", dialled, GenerationConnection(retired))
	}
	if heldInfo(t, stream, retired) == nil {
		t.Fatalf("%s is gone: the daemon deleted a retired name", retired)
	}
}

// A create refused at the stream's consumer cap leaves no connection open. Each try reserves a
// fresh candidate and dials its connection (consumernames.Config.Reserved), the refusal leaves
// that candidate open for Step 0, and the next try retires it and reserves another. A
// repositories change retries the open of the durable it serves (SetRepositories), so a daemon
// at the cap would otherwise hold one connection more per try. After each refused try the daemon
// holds no connection of the logical name. The control is the code before this row, which closed
// none on a failed Ensure: one connection more per try.
func TestACreateRefusedAtTheCapLeavesNoConnectionOpen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, MaxConsumers: 1})
	if _, err := stream.CreateConsumer(context.Background(), jetstream.ConsumerConfig{Durable: "a-consumer-of-someone-else", AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
		t.Fatalf("create a consumer to fill the cap: %v", err)
	}
	spec := freshSpec(t, &lockedBuffer{}, js)
	d, err := newDurableNames(js, testpg.ForProject(pool).(Pool), spec, &remadeFailures{})
	if err != nil {
		t.Fatalf("the daemon's creator: %v", err)
	}
	defer d.close()
	github := githubConsumerConfig(spec, spec.Repositories)
	const tries = 4
	for try := 1; try <= tries; try++ {
		if _, err := d.open(context.Background(), github); !errors.Is(err, consumernames.ErrConsumerLimit) {
			t.Fatalf("try %d: open %s at the cap = %v, want the cap's refusal", try, github.Durable, err)
		}
		d.mu.Lock()
		held := slices.Collect(maps.Keys(d.generations))
		d.mu.Unlock()
		if len(held) != 0 {
			t.Fatalf("after %d refused tries the daemon holds %d connections, of %v; want none", try, len(held), held)
		}
	}
}

// A reader's Select leaves no connection open either. The state route and the boot's reconcile
// read a record through info, whose Step 0 abandons a create another boot left open: it reads the
// candidate on the candidate's own connection, finds it gone, and retires it. The daemon then
// closes the connections of the names the record retired, never the current's nor an open
// candidate's, which a repositories change settling beside it may still create. The control is the
// code before this row, under which the abandoned candidate's connection stayed open.
func TestAReadThatAbandonsACreateLeavesNoConnectionOpen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, _, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	d, err := newDurableNames(js, pool, spec, &remadeFailures{})
	if err != nil {
		t.Fatalf("the daemon's creator: %v", err)
	}
	defer d.close()
	dispatch := dispatchConsumerName(spec.Project)
	abandoned := consumernames.FreshName(dispatch)
	putRecord(t, pool, dispatch, consumernames.Record{Op: &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another boot", Candidate: abandoned, Native: consumernames.NativeNew, ReservedAt: time.Now().Add(-time.Hour)}})

	if _, err := d.info(context.Background(), dispatch); err == nil {
		t.Fatalf("info of %s, whose record selects no consumer, answered", dispatch)
	}
	if retired := selectionOf(t, pool, dispatch).Retired; !slices.Contains(retired, abandoned) {
		t.Fatalf("the record retired %v, want the abandoned candidate %s among them: the row abandoned nothing", retired, abandoned)
	}
	d.mu.Lock()
	held := slices.Collect(maps.Keys(d.generations))
	d.mu.Unlock()
	if len(held) != 0 {
		t.Fatalf("after the read the daemon holds %d connections, of %v; want none", len(held), held)
	}
}

// A convert's replace left open, its candidate the current and its old the fixed name, is
// settled by the fresh boot's Step 0: the daemon reads the fixed name on its own connection, whose
// grant holds the fixed names' info, never on a generation's, which no fixed name has. A fixed name
// the stream no longer holds closes the replace and the boot opens. One the stream still holds
// stops the boot naming the delete the daemon cannot make, and the replace stays open for the
// operator, who deletes the fixed name. The control is the code before this row, which read the
// fixed name through a generation's connection and stopped every such boot, the fixed name gone or
// not.
func TestAFreshBootSettlesAConvertsReplaceOnItsOwnConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the fixed name gone"},
		{name: "the fixed name still held", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			cutover(t, pool, consumernames.CutoverDone)
			js, stream, _ := freshJetStream(t)
			spec := freshSpec(t, &lockedBuffer{}, js)
			dispatch := dispatchConsumerName(spec.Project)
			d, err := newDurableNames(js, pool, spec, &remadeFailures{})
			if err != nil {
				t.Fatalf("the daemon's creator: %v", err)
			}
			fresh := consumernames.FreshName(dispatch)
			created := d.physicalConfig(jetstream.ConsumerConfig{Durable: dispatch, FilterSubjects: []string{"notifications.dispatch.issue.>"}, AckPolicy: jetstream.AckExplicitPolicy}, fresh)
			if _, err := stream.CreateConsumer(context.Background(), created); err != nil {
				t.Fatalf("create the convert's candidate %s: %v", fresh, err)
			}
			if tc.held {
				if _, err := stream.CreateConsumer(context.Background(), jetstream.ConsumerConfig{Durable: dispatch, AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
					t.Fatalf("create the fixed name %s: %v", dispatch, err)
				}
			}
			putRecord(t, pool, dispatch, consumernames.Record{Current: fresh, Start: 1, Op: &consumernames.Op{Kind: consumernames.OpReplace, Owner: "the operator's convert", Old: dispatch, Candidate: fresh, ReservedAt: time.Now()}})

			consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
			if !tc.held {
				if err != nil {
					t.Fatalf("the fresh boot over a convert's replace whose fixed name is gone = %v, want it open", err)
				}
				consumers.Close()
				if op := selectionOf(t, pool, dispatch).Op; op != nil {
					t.Fatalf("the replace is still open after the boot: %+v", op)
				}
				return
			}
			if err == nil {
				consumers.Close()
				t.Fatal("the fresh boot opened over a convert's replace whose fixed name the stream still holds")
			}
			if !strings.Contains(err.Error(), "no consumer delete") {
				t.Fatalf("the fresh boot over a held fixed name = %v, want it to name the delete the daemon cannot make", err)
			}
			if op := selectionOf(t, pool, dispatch).Op; op == nil || op.Old != dispatch {
				t.Fatalf("the replace is %+v after the refused boot, want it still open naming %s", op, dispatch)
			}
		})
	}
}

// A failed read is labelled with its own step on the ERROR line, not as a create: a boot whose dial
// of the current's connection fails names op connect and the current, and nothing is created.
func TestAFailedDialIsLabelledConnect(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	openIntake(t, js, pool, spec).Close()
	dispatch := dispatchConsumerName(spec.Project)
	current := currentName(t, pool, dispatch)

	logs := &lockedBuffer{}
	refused := freshSpec(t, logs, js)
	refused.Connect = func(context.Context, string) (*nats.Conn, error) {
		return nil, errors.New("the auth service refused the connection")
	}
	if _, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), refused); err == nil {
		t.Fatal("OpenConsumers with every dial refused opened")
	}
	line := oneErrorLine(t, logs, dispatch, operationConnect)
	if line["physical"] != current {
		t.Fatalf("the ERROR line names %v, want the current %s whose dial failed", line["physical"], current)
	}
	if names := consumerNames(t, stream); len(names) != 3 {
		t.Fatalf("the stream holds %v, want the first boot's three consumers and nothing created", names)
	}
}

// A dial of a fresh name's connection is bounded by the caller's context, even when the dialer
// ignores it, as natsauth's connect does: the boot stops when its context ends, names op connect,
// and the connection that arrives late is closed, never kept.
//
//nolint:paralleltest // its boot must reach the dial inside a 200 ms context and return before `waited > time.Second`, wall-clock bounds the load of tests beside it can cross.
func TestADialEndsWithItsContext(t *testing.T) {
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, _, _ := freshJetStream(t)
	logs := &lockedBuffer{}
	spec := freshSpec(t, logs, js)
	late := make(chan *nats.Conn, 1)
	connect := spec.Connect
	spec.Connect = func(_ context.Context, name string) (*nats.Conn, error) {
		time.Sleep(2 * time.Second)
		conn, err := connect(context.Background(), name)
		late <- conn
		return conn, err
	}
	bounded, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := OpenConsumers(bounded, js, testpg.ForProject(pool), spec)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("OpenConsumers with a dial slower than its context = %v, want the context's deadline", err)
	}
	if waited := time.Since(began); waited > time.Second {
		t.Fatalf("OpenConsumers returned after %s, want it at its context's deadline, not the dial's end", waited)
	}
	oneErrorLine(t, logs, dispatchConsumerName(spec.Project), operationConnect)
	conn := <-late
	testwait.Eventually(t, "the late connection closed", func() bool { return conn != nil && conn.IsClosed() })
}

// The fixed-name spy (`TestNoConsumerNameIsCreatedTwice`): across a project's first boot, a second
// boot, a repositories change, a consumer deleted outside the daemon and the boot that makes it
// again, and two daemons booting at once on one database and stream, the server is sent no create
// of one name twice, no fixed name at all, and no delete from the daemon but each start's delete of
// an earlier release's consumer (deletePreviousConsumers), which names none of its durables.
func TestNoConsumerNameIsCreatedTwice(t *testing.T) {
	t.Parallel()
	t.Run("boots, a repositories change and a missing current", func(t *testing.T) {
		pool := migratedPool(t)
		cutover(t, pool, consumernames.CutoverDone)
		js, stream, _ := freshJetStream(t)
		calls := watchConsumerCalls(t, js.Conn())
		spec := freshSpec(t, &lockedBuffer{}, js)
		github := githubConsumerName(spec.Project)

		openIntake(t, js, pool, spec)
		consumers := openIntake(t, js, pool, spec)
		if err := consumers.SetRepositories(context.Background(), []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("sjawhar/other")}); err != nil {
			t.Fatalf("SetRepositories: %v", err)
		}
		gone := currentName(t, pool, github)
		if err := stream.DeleteConsumer(context.Background(), gone); err != nil {
			t.Fatalf("delete %s outside the daemon: %v", gone, err)
		}
		openIntake(t, js, pool, spec)
		if again := currentName(t, pool, github); again == gone || !isFresh(github, again) {
			t.Fatalf("the boot after %s went selected %s, want another fresh name", gone, again)
		}
		calls.noNameCreatedTwice(t, spec.Project)
		if deleted := calls.deletedBeyondEarlier(t, spec.Project); !slices.Equal(deleted, []string{gone}) {
			t.Fatalf("the server was sent deletes of %v beyond the earlier releases' consumers, want only the test's own of %s", deleted, gone)
		}
	})
	t.Run("two daemons booting at once", func(t *testing.T) {
		pool := migratedPool(t)
		cutover(t, pool, consumernames.CutoverDone)
		js, stream, _ := freshJetStream(t)
		calls := watchConsumerCalls(t, js.Conn())
		spec := freshSpec(t, &lockedBuffer{}, js)

		var boots sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			boots.Go(func() { _, errs[i] = OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec) })
		}
		boots.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("daemon %d: OpenConsumers = %v", i+1, err)
			}
		}
		var currents []string
		for _, logical := range fixedNames(spec.Project) {
			currents = append(currents, currentName(t, pool, logical))
		}
		slices.Sort(currents)
		if names := consumerNames(t, stream); !slices.Equal(names, currents) {
			t.Fatalf("the stream holds %v, want the three currents %v and nothing else", names, currents)
		}
		calls.noNameCreatedTwice(t, spec.Project)
		if deleted := calls.deletedBeyondEarlier(t, spec.Project); len(deleted) != 0 {
			t.Fatalf("the daemons sent deletes of %v beyond the earlier releases' consumers, want none: the daemon deletes none of its own names", deleted)
		}
	})
}

// On fresh names, as on fixed ones (TestAFailedSetRepositoriesChangesNothing), a repositories
// change that fails at its first read of the selection store changes nothing and stops nothing: the
// GitHub consumer Run reads from keeps its connection, and an event published after the failure is
// still applied, so the caller retries the change on a running daemon.
func TestAFailedFreshSetRepositoriesKeepsTheConsumerRunReads(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	consumers := openIntake(t, js, pool, spec)
	stop := runConsumers(t, consumers, factMarks())
	defer stop()
	github := githubConsumerName(spec.Project)
	current := currentName(t, pool, github)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	widgets := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}
	if err := consumers.SetRepositories(canceled, widgets); err == nil {
		t.Fatal("SetRepositories on a cancelled context reported no failure")
	}
	if got := consumers.repositories(); !slices.Equal(got, capturedRepositories) {
		t.Fatalf("the decoder's set after a failed change = %v, want it unchanged, %v", got, capturedRepositories)
	}
	event := publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	assertAcknowledgedThrough(t, stream, current, event)
	testwait.Eventually(t, "the event published after the failed change applied", func() bool {
		return slices.Equal(writeHandlers(t, pool), []string{"pr-1"})
	})
}

// Every reader of a daemon durable finds it through the record (`TestEveryReaderFindsTheCurrentName`),
// with every fixed name gone from the stream: the boot's reconcile reads DispatchPosition, the state
// route reads Lag, a mapping refresh updates the GitHub consumer's filters, and Run consumes. Lag
// keeps the logical names for display.
//
//nolint:paralleltest // it requires every consumer's Lag and failure-sweep read answered within consumerLagBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestEveryReaderFindsTheCurrentName(t *testing.T) {
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream, _ := freshJetStream(t)
	fixedSpec := consumerSpec(&lockedBuffer{})
	ctx := t.Context()
	openIntake(t, js, pool, fixedSpec)
	for _, name := range fixedNames(fixedSpec.Project) {
		info := heldInfo(t, stream, name)
		if info == nil {
			t.Fatalf("the fixed boot did not create %s", name)
		}
		// Convert creates a selected fresh name at the successor of the fixed name's
		// floor, then removes the fixed one. The sentinel alone is not a conversion.
		physical, start := consumernames.FreshName(name), info.AckFloor.Stream+1
		config := info.Config
		config.Name, config.Durable = physical, physical
		config.Metadata = map[string]string{consumernames.LogicalMetadataKey: name}
		config.DeliverPolicy, config.OptStartSeq, config.OptStartTime = jetstream.DeliverByStartSequencePolicy, start, nil
		if _, err := stream.CreateConsumer(ctx, config); err != nil {
			t.Fatalf("create the converted consumer %s: %v", physical, err)
		}
		putRecord(t, pool, name, consumernames.Record{Current: physical, Start: start})
		if err := stream.DeleteConsumer(ctx, name); err != nil {
			t.Fatalf("delete the fixed name %s, as the cutover's convert does: %v", name, err)
		}
	}
	cutover(t, pool, consumernames.CutoverDone)
	spec := freshSpec(t, &lockedBuffer{}, js)
	consumers := openIntake(t, js, pool, spec)
	github := githubConsumerName(spec.Project)

	waiting := publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	position, err := consumers.DispatchPosition(ctx)
	if err != nil {
		t.Fatalf("DispatchPosition: %v", err)
	}
	if !position.Idle {
		t.Fatalf("DispatchPosition = %+v, want the Dispatch consumer idle: nothing was published on its filter", position)
	}
	lags := consumers.Lag(ctx)
	var names []string
	for _, lag := range lags {
		names = append(names, lag.Name)
		if lag.Unavailable != "" {
			t.Fatalf("Lag of %s is unavailable: %s", lag.Name, lag.Unavailable)
		}
	}
	if want := fixedNames(spec.Project); !slices.Equal(names, want) {
		t.Fatalf("Lag names %v, want the logical names %v", names, want)
	}
	if lags[1].Waiting != 1 {
		t.Fatalf("Lag of %s waits %d, want the one message published", github, lags[1].Waiting)
	}

	repositories := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("sjawhar/other")}
	if err := consumers.SetRepositories(ctx, repositories); err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	current := currentName(t, pool, github)
	if info := heldInfo(t, stream, current); info == nil || !slices.Equal(info.Config.FilterSubjects, githubFilters(repositories)) {
		t.Fatalf("%s, the GitHub current, filters on %v after the repositories change, want %v", current, info, githubFilters(repositories))
	}
	stop := runConsumers(t, consumers, factMarks())
	defer stop()
	assertAcknowledgedThrough(t, stream, current, waiting)
	testwait.Eventually(t, "the event applied through the current", func() bool { return slices.Equal(writeHandlers(t, pool), []string{"pr-1"}) })
	for _, name := range fixedNames(spec.Project) {
		if heldInfo(t, stream, name) != nil {
			t.Fatalf("the fixed name %s exists again: a reader made it", name)
		}
	}
}

// A missing current is created again at the start its record proves, by start sequence: the last
// floor of that very consumer on this stream + 1; else the saved start, when the last floor was read
// on another stream, or from the predecessor, whose later floor never raises the saved start
// (family 3).
func TestAMissingCurrentIsCreatedAgainAtTheStartItsRecordProves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// record is the wake consumer's record with gone as its current, on the stream id, over
		// messages 1 to 5.
		record func(gone, id string) consumernames.Record
		start  uint64
	}{
		{name: "its own last floor on this stream", start: 4, record: func(gone, id string) consumernames.Record {
			return consumernames.Record{Current: gone, Start: 2, LastFloor: &consumernames.Floor{Floor: 3, Name: gone, StreamID: id}}
		}},
		{name: "a last floor read on another stream", start: 2, record: func(gone, _ string) consumernames.Record {
			return consumernames.Record{Current: gone, Start: 2, LastFloor: &consumernames.Floor{Floor: 3, Name: gone, StreamID: "a stream since recreated"}}
		}},
		{name: "the predecessor's later floor", start: 2, record: func(gone, id string) consumernames.Record {
			return consumernames.Record{Current: gone, Start: 2, LastFloor: &consumernames.Floor{Floor: 4, Name: consumernames.FreshName("predecessor"), StreamID: id}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			cutover(t, pool, consumernames.CutoverDone)
			js, stream, _ := freshJetStream(t)
			logs := &lockedBuffer{}
			spec := freshSpec(t, logs, js)
			wake := WakeConsumerName(spec.Project)
			seqs := publishWakes(t, js, 5)
			gone := consumernames.FreshName(wake)
			putRecord(t, pool, wake, tc.record(gone, sentinelStreamID))

			openIntake(t, js, pool, spec)
			rec := selectionOf(t, pool, wake)
			if rec.Current == gone || !isFresh(wake, rec.Current) {
				t.Fatalf("the boot selected %s, want a fresh name in place of %s", rec.Current, gone)
			}
			info := heldInfo(t, stream, rec.Current)
			if info.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || info.Config.OptStartSeq != tc.start {
				t.Fatalf("%s starts %v at %d, want by start sequence at %d", rec.Current, info.Config.DeliverPolicy, info.Config.OptStartSeq, tc.start)
			}
			if got, want := fetchSeqs(t, stream, rec.Current), seqs[tc.start-1:]; !slices.Equal(got, want) {
				t.Fatalf("the consumer made again delivered %v, want %v", got, want)
			}
			if lines := errorLines(t, logs); len(lines) != 0 {
				t.Fatalf("a settled missing current logged %v, want no ERROR line", lines)
			}
		})
	}
}

// Step 0 at a boot settles a create another daemon left open (family 2): a candidate the server
// holds is adopted with no create; a candidate that lands while the boot waits out the settle age
// is adopted too; one that never lands is retired once its reservation is two seconds old on this
// boot's clock, and a fresh one is created at the saved start.
//
//nolint:paralleltest // its row of a candidate that lands during the boot lands it 300 ms in and requires it adopted before the reservation passes the 2 s settle age, a margin the load of tests beside it can eat.
func TestABootSettlesTheCreateAnotherDaemonLeftOpen(t *testing.T) {
	for _, tc := range []struct {
		name string
		// lands is when the candidate reaches the server: before the boot, during it, or never.
		lands   string
		adopted bool
	}{
		{name: "killed after its create, before its publish", lands: "before", adopted: true},
		{name: "a reservation younger than the settle age, whose candidate lands", lands: "during", adopted: true},
		{name: "a reservation younger than the settle age, whose candidate never lands", lands: "never"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			cutover(t, pool, consumernames.CutoverDone)
			js, stream, _ := freshJetStream(t)
			spec := freshSpec(t, &lockedBuffer{}, js)
			wake := WakeConsumerName(spec.Project)
			seqs := publishWakes(t, js, 3)
			candidate := consumernames.FreshName(wake)
			// The settle age is the reservation's on the boot's clock, so the never-lands row measures
			// from here, not from the boot's start.
			reserved := time.Now()
			putRecord(t, pool, wake, consumernames.Record{Start: seqs[1], Op: &consumernames.Op{
				Kind: consumernames.OpCreate, Owner: "another daemon", Candidate: candidate, ReservedAt: reserved,
			}})
			land := func() {
				if _, err := stream.CreateConsumer(context.Background(), jetstream.ConsumerConfig{
					Durable: candidate, FilterSubject: legionWakeSubject, AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait,
					DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: seqs[1],
					Metadata: map[string]string{consumernames.LogicalMetadataKey: wake},
				}); err != nil {
					t.Errorf("create the candidate %s as the other daemon did: %v", candidate, err)
				}
			}
			if tc.lands == "before" {
				land()
			}
			calls := watchConsumerCalls(t, js.Conn())
			if tc.lands == "during" {
				timer := time.AfterFunc(300*time.Millisecond, land)
				defer timer.Stop()
			}

			openIntake(t, js, pool, spec)
			rec := selectionOf(t, pool, wake)
			if tc.adopted {
				if rec.Current != candidate || slices.Contains(rec.Retired, candidate) {
					t.Fatalf("the record = %+v, want the candidate %s adopted", rec, candidate)
				}
				if slices.ContainsFunc(calls.created(t), func(name string) bool { return consumernames.LogicalOf(name) == wake && name != candidate }) {
					t.Fatalf("the boot created another wake consumer beside the adopted %s: %v", candidate, calls.created(t))
				}
			} else {
				if aged := time.Since(reserved); aged < 2*time.Second {
					t.Fatalf("the boot retired a candidate reserved %s before it returned, want at least the settle age, 2s", aged)
				}
				if rec.Current == candidate || !isFresh(wake, rec.Current) || !slices.Contains(rec.Retired, candidate) {
					t.Fatalf("the record = %+v, want %s retired and a fresh current", rec, candidate)
				}
				if info := heldInfo(t, stream, rec.Current); info.Config.OptStartSeq != seqs[1] {
					t.Fatalf("the fresh current starts at %d, want the saved start %d", info.Config.OptStartSeq, seqs[1])
				}
				if slices.Contains(calls.created(t), candidate) {
					t.Fatalf("the boot created the retired candidate %s", candidate)
				}
			}
			if got := fetchSeqs(t, stream, rec.Current); !slices.Equal(got, seqs[1:]) {
				t.Fatalf("the settled current delivered %v, want %v from the saved start", got, seqs[1:])
			}
			calls.noNameCreatedTwice(t, spec.Project)
		})
	}
}

// A daemon name is retired only after a create nobody answered, and the daemon itself never deletes
// it (its grant has no consumer delete, and its one delete at a start is of an earlier release's
// consumer, deletePreviousConsumers): the operator's status lists it from the daemon's records
// (pgstore.Store.List on the daemon's database) and judges each record by the family's
// naming (consumernames.CheckFamily), and its cleanup deletes it, once it has landed and the owner
// check by the same naming passes (consumernames.OwnsFamily), and touches nothing the record selects.
func TestARetiredDaemonNameIsListedByStatusAndDeletedByCleanup(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
	wake := WakeConsumerName(spec.Project)
	unanswered := consumernames.FreshName(wake)
	putRecord(t, pool, wake, consumernames.Record{Start: 1, Op: &consumernames.Op{
		Kind: consumernames.OpCreate, Owner: "a daemon whose create went unanswered", Candidate: unanswered, ReservedAt: time.Now().Add(-time.Minute),
	}})
	calls := watchConsumerCalls(t, js.Conn())
	openIntake(t, js, pool, spec)
	current := currentName(t, pool, wake)
	// The unanswered create lands after the boot retired it, as the daemon sent it: with the
	// logical name in its metadata, which the operator's cleanup checks before it deletes.
	if _, err := stream.CreateConsumer(context.Background(), jetstream.ConsumerConfig{Durable: unanswered, FilterSubject: legionWakeSubject, AckPolicy: jetstream.AckExplicitPolicy,
		Metadata: map[string]string{consumernames.LogicalMetadataKey: wake}}); err != nil {
		t.Fatalf("land the unanswered create: %v", err)
	}
	if deleted := calls.deletedBeyondEarlier(t, spec.Project); len(deleted) != 0 {
		t.Fatalf("the daemon sent deletes of %v beyond the earlier releases' consumers, want none", deleted)
	}

	listed, err := storeOf(t, rigFamily(), pool).List(context.Background())
	if err != nil {
		t.Fatalf("status: list the daemon's records: %v", err)
	}
	if rec, ok := listed[wake]; !ok || rec.Current != current || !slices.Equal(rec.Retired, []string{unanswered}) {
		t.Fatalf("status lists %s as %+v, want %s current and %s retired", wake, listed[wake], current, unanswered)
	}
	if err := consumernames.CheckFamily(rigFamily(), wake, listed[wake]); err != nil {
		t.Fatalf("status judges the record of %s by its family's naming: %v, want it served", wake, err)
	}
	if err := consumernames.OwnsFamily(rigFamily(), wake, heldInfo(t, stream, unanswered)); err != nil {
		t.Fatalf("the owner check of the landed %s by its family's naming: %v, want it %s's", unanswered, err, wake)
	}
	deleted, err := operatorCleanup(t, pool, stream, wake)
	if err != nil || deleted != 1 {
		t.Fatalf("cleanup = %d, %v; want the one retired name deleted", deleted, err)
	}
	if heldInfo(t, stream, unanswered) != nil {
		t.Fatalf("%s is still on the stream after cleanup", unanswered)
	}
	if heldInfo(t, stream, current) == nil {
		t.Fatalf("cleanup deleted %s, the current", current)
	}
}

// On fresh names as on fixed ones, the daemon opens nothing on a server that can skip a message on
// a consumer filtering on a wildcard and a literal at the same token (natsversion), and its refusal
// comes before any selection record is read or written. The server here announces v2.10.29, the
// release the hub ran before 2.15.1, to its clients (testnats.StartAnnouncing), as
// TestOpenConsumersRefusesAServerThatSkipsAFilter's does.
func TestFreshNamesRefuseAServerThatSkipsAFilterAsFixedNamesDo(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	_, url := testnats.StartAnnouncing(t, "2.10.29")
	conn := testnats.Connect(t, url)
	refused, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("JetStream on the server announcing v2.10.29: %v", err)
	}
	if _, err := refused.CreateStream(context.Background(), jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("create the stream on the server announcing v2.10.29: %v", err)
	}
	logs := &lockedBuffer{}
	consumers, err := OpenConsumers(context.Background(), refused, testpg.ForProject(pool), freshSpec(t, logs, refused))
	if err == nil || !strings.Contains(err.Error(), "2.10.29") || !strings.Contains(err.Error(), natsversion.FixedReleases) {
		t.Fatalf("OpenConsumers on nats:2.10 on fresh names = %v, %v; want the refusal naming 2.10.29 and %q", consumers, err, natsversion.FixedReleases)
	}
	if rows := selectionRows(t, pool); rows != 1 {
		t.Fatalf("intake_consumers holds %d rows after the refusal, want the sentinel alone", rows)
	}
	if lines := errorLines(t, logs); len(lines) != 0 {
		t.Fatalf("the version refusal logged %v, want no name step: none ran", lines)
	}
}

// The hand-off consumer is the daemon's fourth durable and takes the same naming as the other
// three. On fresh names its first open creates a fresh name of legion-go-<token>-answers, which its
// selection record selects, and creates no fixed name; on a converted store the fixed names refuse
// it as they refuse OpenConsumers.
func TestTheHandoffConsumerTakesTheIntakesNaming(t *testing.T) {
	t.Parallel()
	logical := handoffConsumerName(captureToken)
	t.Run("fresh names", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		cutover(t, pool, consumernames.CutoverDone)
		js, stream, _ := freshJetStream(t)
		handoffs, err := OpenHandoffs(context.Background(), js, testpg.ForProject(pool), freshSpec(t, &lockedBuffer{}, js))
		if err != nil {
			t.Fatalf("OpenHandoffs on fresh names: %v", err)
		}
		defer handoffs.Close()
		current := currentName(t, pool, logical)
		if consumernames.LogicalOf(current) != logical || current == logical {
			t.Fatalf("the hand-off consumer's record selects %s, want a fresh name of %s", current, logical)
		}
		if heldInfo(t, stream, current) == nil {
			t.Fatalf("the stream does not hold %s, the hand-off consumer's current", current)
		}
		if heldInfo(t, stream, logical) != nil {
			t.Fatalf("the stream holds the fixed name %s on fresh names", logical)
		}
	})
	t.Run("fixed names over a converted store", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		cutover(t, pool, consumernames.CutoverDone)
		js, stream, _ := freshJetStream(t)
		if _, err := OpenHandoffs(context.Background(), js, testpg.ForProject(pool), consumerSpec(&lockedBuffer{})); !errors.Is(err, errStoreConverted) {
			t.Fatalf("OpenHandoffs on fixed names over a converted store = %v, want the converted store's refusal", err)
		}
		if heldInfo(t, stream, logical) != nil {
			t.Fatalf("the refused boot created the fixed name %s", logical)
		}
	})
}
