package launcher

// The whole way of an agent whose pod was replaced, by a tester of INFRA-8609: the real launcher, its
// PostgreSQL copy of the conversation and the stand-in of the agent program. The file builds with and
// without the commit under test, so it names the sentence itself.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	djSentenceAt = "Your workspace was made anew at "
	djSentenceOn = ". The files and commits that you had not pushed before are gone, whatever this conversation says of them. Look at what is there before you go on."
)

// djDisk is the disk of a pod: the agent's state directory and its workspace, at the same paths in each pod.
type djDisk struct {
	t                 *testing.T
	dsnFile           string
	conn              *ompsessions.Conn
	state, work, told string
	project           string
	recreated         map[uint64]string
}

type djLauncher struct {
	g *rig
	a *agentLive
}

func (d *djDisk) launcher() *djLauncher {
	g := newSessionRigWith(d.t, Config{}, shimwire.LauncherHelloAck{AgentRuns: true})
	return &djLauncher{g: g, a: &agentLive{conn: g.roleConn, log: g.stderr, private: g.private, roleView: g.private,
		state: d.state, work: d.work, self: ownExecutable(d.t)}}
}

func (l *djLauncher) leave(t *testing.T) {
	t.Helper()
	l.g.cancel()
	select {
	case <-l.g.result:
	case <-time.After(waitBound(t)):
		t.Fatalf("the launcher did not leave after its context ended; its log:\n%s", l.a.log.String())
	}
}

// alias lets the stand-in, which keeps each conversation under projects/-scripted, use the directory in which
// the launcher keeps an ordered conversation. The launcher follows no symlink, so it sees only the real one.
func (d *djDisk) alias() {
	d.t.Helper()
	projects := filepath.Join(d.state, agentConfigDir, "projects")
	if err := os.MkdirAll(filepath.Join(projects, d.project), 0o700); err != nil {
		d.t.Fatal(err)
	}
	if err := os.Symlink(d.project, filepath.Join(projects, "-scripted")); err != nil {
		d.t.Fatal(err)
	}
}

// renew is a new pod: the state directory is empty, and the workspace is made anew at made.
func (d *djDisk) renew(made time.Time) {
	d.t.Helper()
	for _, dir := range []string{d.state, d.work} {
		if err := os.RemoveAll(dir); err != nil {
			d.t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			d.t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(d.work, ".jj"), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := workspace.RecordCreated(d.work, made); err != nil {
		d.t.Fatal(err)
	}
	d.alias()
}

func (d *djDisk) transcript(conversation string) string {
	return filepath.Join(d.state, agentConfigDir, "projects", d.project, conversation+".jsonl")
}

func (d *djDisk) order(l *djLauncher, generation uint64, conversation string) shimwire.LauncherStart {
	order := l.a.order("tester", generation)
	order.Env = append(order.Env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+d.dsnFile,
		"DJ_TOLD="+filepath.Join(d.told, "recreated-"+strconv.FormatUint(generation, 10)))
	order.Argv = append([]string{"/bin/sh", "-c", `printf '%s' "$LEGION_WORKSPACE_RECREATED" > "$DJ_TOLD.tmp" && mv "$DJ_TOLD.tmp" "$DJ_TOLD"; exec "$0" "$@"`}, order.Argv...)
	order.Agent.Conversation = conversation
	return order
}

func (d *djDisk) start(l *djLauncher, generation uint64, conversation string) string {
	d.t.Helper()
	if result := l.a.conn.start(d.order(l, generation, conversation)); !result.OK {
		d.t.Fatalf("the start of generation %d: %q; the launcher's log:\n%s", generation, result.Error, l.a.log.String())
	}
	got := l.a.conversation(d.t)
	if conversation != "" && got != conversation {
		d.t.Fatalf("generation %d goes on with the conversation %s, want %s", generation, got, conversation)
	}
	told := filepath.Join(d.told, "recreated-"+strconv.FormatUint(generation, 10))
	if !testwait.Holds(waitBound(d.t), testwait.Poll, func() bool {
		body, err := os.ReadFile(told)
		if err == nil {
			d.recreated[generation] = string(body)
		}
		return err == nil
	}) {
		d.t.Fatalf("the program of generation %d never said its %s", generation, WorkspaceRecreatedVariable)
	}
	return got
}

func (d *djDisk) prompt(l *djLauncher, generation uint64, conversation, text string) {
	d.t.Helper()
	if answer, ok := l.a.prompt(d.t, generation, conversation, text).(launcherwire.TurnStarted); !ok {
		d.t.Fatalf("the prompt %q got %#v, want a started turn; the launcher's log:\n%s", text, answer, l.a.log.String())
	}
	if ended := l.a.turnEnd(d.t); ended.End.Reason != "completed" {
		d.t.Fatalf("the turn of %q ended as %q, want completed; the launcher's log:\n%s", text, ended.End.Reason, l.a.log.String())
	}
}

func (d *djDisk) stop(l *djLauncher, generation uint64) {
	d.t.Helper()
	id := "stop-" + strconv.FormatUint(generation, 10)
	grace := int((saveTimeout + sessionDrain).Milliseconds())
	if got, ok := l.a.conn.answer(shimwire.LauncherStop{ID: id, Generation: generation, GraceMs: grace}).(shimwire.LauncherStopResult); !ok || !got.OK || got.ID != id {
		d.t.Fatalf("the stop of generation %d = %#v; the launcher's log:\n%s", generation, got, l.a.log.String())
	}
}

func (d *djDisk) written(conversation string) time.Time {
	d.t.Helper()
	var at time.Time
	if !testwait.Holds(waitBound(d.t), testwait.Poll, func() bool {
		written, ok, err := ompsessions.Written(context.Background(), d.conn, d.transcript(conversation))
		at = written
		return err == nil && ok
	}) {
		d.t.Fatalf("the table holds no copy of %s", d.transcript(conversation))
	}
	return at
}

// prompts gives the text blocks of each prompt that the program wrote into the conversation, oldest first.
func (d *djDisk) prompts(conversation string) [][]string {
	d.t.Helper()
	data, err := os.ReadFile(d.transcript(conversation))
	if err != nil {
		d.t.Fatal(err)
	}
	var prompts [][]string
	for _, line := range strings.Split(string(data), "\n") {
		var row struct {
			Type   string `json:"type"`
			Origin struct {
				Kind string `json:"kind"`
			} `json:"origin"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Type != "user" || row.Origin.Kind != "human" {
			continue
		}
		var parts []struct{ Type, Text string }
		if json.Unmarshal(row.Message.Content, &parts) != nil {
			continue
		}
		texts := []string{}
		for _, part := range parts {
			if part.Type == "text" {
				texts = append(texts, part.Text)
			}
		}
		prompts = append(prompts, texts)
	}
	return prompts
}

type djWay struct {
	newer  bool // the workspace was made after the last line of the conversation
	silent bool // the launcher of the new disk gets no prompt before it stops
}

func djWholeWay(t *testing.T, way djWay) {
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_djwhole")
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	work := realTempDir(t)
	d := &djDisk{t: t, dsnFile: dsnFile, conn: conn, state: realTempDir(t), work: work, told: t.TempDir(),
		project: projectOf(work), recreated: map[uint64]string{}}
	if err := os.Mkdir(filepath.Join(work, ".jj"), 0o755); err != nil {
		t.Fatal(err)
	}
	d.alias()

	first := d.launcher()
	conversation := d.start(first, 1, "")
	d.prompt(first, 1, conversation, "Earlier work.")
	d.stop(first, 1)
	first.leave(t)
	written := d.written(conversation)

	time.Sleep(10 * time.Millisecond)
	made := time.Now()
	if !way.newer {
		made = written.Add(-time.Hour)
	}
	d.renew(made)
	second := d.launcher()
	d.start(second, 2, conversation)
	if !way.silent {
		d.prompt(second, 2, conversation, "First after the new disk.")
		d.prompt(second, 2, conversation, "Second after the new disk.")
	}
	d.stop(second, 2)
	second.leave(t)

	secondWritten := d.written(conversation)
	created, _, createdErr := workspace.Created(d.work)
	claims, claimsErr := os.ReadFile(filepath.Join(filepath.Dir(filepath.Join(d.state, agentJournalDir)), "writers.jsonl"))
	if claimsErr != nil {
		claims = []byte(claimsErr.Error())
	}
	third := d.launcher()
	d.start(third, 3, conversation)
	d.prompt(third, 3, conversation, "First of the third start.")
	d.prompt(third, 3, conversation, "Second of the third start.")
	d.stop(third, 3)
	third.leave(t)

	sentence := djSentenceAt + made.UTC().Format(time.RFC3339) + djSentenceOn
	want := [][]string{{"Earlier work."}}
	heard := !way.newer
	say := func(text string) {
		if heard {
			want = append(want, []string{text})
			return
		}
		want = append(want, []string{sentence, text})
		heard = true
	}
	if !way.silent {
		say("First after the new disk.")
		say("Second after the new disk.")
	}
	say("First of the third start.")
	say("Second of the third start.")
	got := d.prompts(conversation)
	line, err := json.Marshal(map[string]any{"way": fmt.Sprintf("%+v", way), "written": written.UTC().Format(time.RFC3339Nano),
		"made": made.UTC().Format(time.RFC3339Nano), "prompts": got, "recreated": d.recreated,
		"second_written": secondWritten.UTC().Format(time.RFC3339Nano), "created": created.UTC().Format(time.RFC3339Nano),
		"created_error": fmt.Sprint(createdErr), "claims": string(claims)})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DJWHOLE %s", line)
	if fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
		t.Errorf("the program got the prompts\n%q\nwant\n%q\nthe second launcher's log:\n%s\nthe third launcher's log:\n%s", got, want,
			second.a.log.String(), third.a.log.String())
	}
}

func TestDJWholeWayOfANewWorkspace(t *testing.T) {
	t.Parallel()
	for name, way := range map[string]djWay{
		"a workspace newer than the last line":                     {newer: true},
		"a workspace newer than the last line, no prompt at first": {newer: true, silent: true},
		"a workspace older than the last line":                     {newer: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			djWholeWay(t, way)
		})
	}
}
