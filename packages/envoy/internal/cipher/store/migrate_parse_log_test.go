package store

import (
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The two lines a serving boot's switch from LoadBuilt to the parsing Load leaves, which
// cmd/cipherd's loader observation reads by these messages: the serving boot's own, naming the
// pending file of the closed numbered set that made the parse due, and the one every parsing
// pgmigrate.Load writes once it has returned a set.
const (
	servingSwitchMessage = "broker: the serving boot parsed the migration set, since a file of the closed numbered set is pending"
	setParsedMessage     = "pgmigrate: parsed each non-transactional migration of the set"
)

// loaderLines are the records of logs, a log of JSON lines, whose message is one of messages.
func loaderLines(t *testing.T, logs *logtest.Buffer, messages ...string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if message, _ := line["msg"].(string); slices.Contains(messages, message) {
			found = append(found, line)
		}
	}
	return found
}

// closedFixtureSet is closedSetFixture as LoadBuilt reads it, and its concurrent 0061.
func closedFixtureSet(t *testing.T) ([]pgmigrate.Migration, pgmigrate.Migration) {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(closedSetFixture, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 2 || migrations[1].Version != 61 || !migrations[1].NonTransactional {
		t.Fatalf("closedSetFixture reads as %+v, want 0001 and the concurrent 0061", migrations)
	}
	return migrations, migrations[1]
}

// A serving boot's log says which loader it ran: once the parsing Load has returned for a pending
// file of the closed numbered set, one line names that file. A boot that finds those files recorded
// parses nothing and writes no line, and neither does a parse Load refuses nor explicit migrate's,
// which parses for any pending concurrent file.
func TestTheServingBootLogsItsParseOnceLoadReturnsForAPendingClosedFile(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	migrations, closed := closedFixtureSet(t)
	shared := map[int]bool{closed.Version: true}
	loads := 0
	load := func(err error) func() error {
		return func() error {
			loads++
			return err
		}
	}

	recorded := servingPending(closedSetFixture, shared)
	recorded.load = load(nil)
	if pending := recorded.due(migrations, map[int]bool{1: true, closed.Version: true}); pending != nil || loads != 0 {
		t.Fatalf("with 0061 recorded the serving boot's parse is due for %v after %d loads, want none", pending, loads)
	}

	explicit := validatePending(closedSetFixture, func(pgmigrate.Migration) bool { return true })
	explicit.load = load(nil)
	pending := explicit.due(migrations, map[int]bool{1: true})
	if pending == nil || pending.Version != closed.Version {
		t.Fatalf("explicit migrate's parse is due for %v, want 0061", pending)
	}
	if err := explicit.parse(*pending); err != nil {
		t.Fatal(err)
	}

	refused := servingPending(closedSetFixture, shared)
	refused.load = load(errors.New("the parser refuses the set"))
	pending = refused.due(migrations, map[int]bool{1: true})
	if pending == nil || pending.Version != closed.Version {
		t.Fatalf("the serving boot's parse is due for %v, want 0061", pending)
	}
	if err := refused.parse(*pending); err == nil {
		t.Fatal("a parse Load refuses answered nil")
	}
	if lines := loaderLines(t, logs, servingSwitchMessage); len(lines) != 0 || loads != 2 {
		t.Fatalf("after explicit migrate's parse and a refused one (%d loads) the log holds %v, want no switch line", loads, lines)
	}

	boot := servingPending(closedSetFixture, shared)
	boot.load = load(nil)
	pending = boot.due(migrations, map[int]bool{1: true})
	if pending == nil || pending.Version != closed.Version {
		t.Fatalf("the serving boot's parse is due for %v, want 0061", pending)
	}
	if err := boot.parse(*pending); err != nil {
		t.Fatal(err)
	}
	lines := loaderLines(t, logs, servingSwitchMessage)
	if len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["migration"] != closed.Name {
		t.Fatalf("after the serving boot's parse for 0061 the log holds %v, want one INFO line naming %s", lines, closed.Name)
	}
	if again := boot.due(migrations, map[int]bool{1: true}); again != nil || loads != 3 {
		t.Fatalf("once parsed the serving boot's parse is due again for %v after %d loads, want none after 3", again, loads)
	}
}

// The serving boot's switch is the real parsing Load, which writes a line of its own once it has
// returned a set, naming the directory and each non-transactional file it parsed; LoadBuilt and a
// Load that refuses its set write none. So a boot that read its set with Load in place of LoadBuilt
// leaves that line too, with no switch line beside it.
func TestTheServingBootsSwitchLeavesTheParsingLoadsOwnLineFirst(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	migrations, closed := closedFixtureSet(t)
	if _, err := pgmigrate.Load(fstest.MapFS{"migrations/0001_select.up.sql": {Data: []byte("-- pgmigrate:non-transactional\nselect 1")}}, "migrations"); err == nil {
		t.Fatal("Load admitted a non-transactional file that builds no index")
	}
	if lines := loaderLines(t, logs, setParsedMessage, servingSwitchMessage); len(lines) != 0 {
		t.Fatalf("LoadBuilt and a refused Load logged %v, want no loader line", lines)
	}

	boot := servingPending(closedSetFixture, map[int]bool{closed.Version: true})
	pending := boot.due(migrations, map[int]bool{1: true})
	if pending == nil || pending.Version != closed.Version {
		t.Fatalf("the serving boot's parse is due for %v, want 0061", pending)
	}
	if err := boot.parse(*pending); err != nil {
		t.Fatal(err)
	}
	lines := loaderLines(t, logs, setParsedMessage, servingSwitchMessage)
	if len(lines) != 2 || lines[0]["msg"] != setParsedMessage || lines[0]["level"] != "INFO" || lines[0]["dir"] != "migrations" ||
		!reflect.DeepEqual(lines[0]["non_transactional"], []any{closed.Name}) || lines[1]["msg"] != servingSwitchMessage || lines[1]["migration"] != closed.Name {
		t.Fatalf("the serving boot's switch for 0061 logged %v, want Load's INFO line naming migrations and %s, then the switch line naming it", lines, closed.Name)
	}
}
