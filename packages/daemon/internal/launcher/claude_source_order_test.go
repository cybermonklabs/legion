package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claudelaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

func TestClaudeKeeperReadsTranscriptBytesBeforeSavingTheirSources(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_read_words_first")
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[]}\n"
	const late = "{\"session\":\"late\",\"complete\":true,\"sources\":[\"late-source\"]}\n"
	write(t, c.sources, first, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	appendTo(t, c.sources, second)
	appendTo(t, c.transcript, "{\"n\":2,\"text\":\"original\"}\n")
	old := c.k.appendRow
	changed := false
	c.k.appendRow = func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, at time.Time) error {
		if path == c.sources && !changed {
			changed = true
			appendTo(t, c.sources, late)
			file, err := os.OpenFile(c.transcript, os.O_WRONLY|os.O_TRUNC, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = file.WriteString("{\"n\":1}\n{\"source\":\"late-source\",\"n\":3,\"text\":\"rewritten content beyond the original length\"}\n")
			if err := errors.Join(err, file.Close()); err != nil {
				t.Fatal(err)
			}
		}
		return old(ctx, conn, path, saved, content, at)
	}
	c.save()
	c.wantConversation("after an in-place rewrite during the source save", `{"n":1}`, `{"n":2,"text":"original"}`)
	c.k.appendRow = old
	c.save()
	c.wantConversation("after the next words-then-sources read", `{"n":1}`, `{"source":"late-source","n":3,"text":"rewritten content beyond the original length"}`)
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !bytes.Contains(saved, []byte(late)) {
		t.Fatalf("the rewritten words lack their saved source declaration: %q, %v", saved, err)
	}
}

func TestClaudeKeeperRestoreRemembersGrowthBeforeTheLocalListIsCutBack(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_restore_seen_source_cut")
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"second-source\"]}\n"
	write(t, c.sources, first, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	k, err := newClaudeKeeper(c.env, c.transcript, "", c.log)
	if err != nil {
		t.Fatal(err)
	}
	k.own(c.k.fence.Claim, 2, claudelaunch.NewSessionID())
	if err := k.readLocals(); err != nil {
		t.Fatal(err)
	}
	if err := k.acquire(context.Background(), c.conn); err != nil {
		t.Fatal(err)
	}
	k.conn = c.conn
	t.Cleanup(k.interrupt)
	appendTo(t, c.sources, second)
	appendTo(t, c.transcript, "{\"source\":\"second-source\",\"n\":2}\n")
	if err := k.restore(context.Background(), k.sources); err != nil {
		t.Fatal(err)
	}
	if err := k.restore(context.Background(), k.transcript); err != nil {
		t.Fatal(err)
	}
	write(t, c.sources, first, time.Now())
	k.save(context.Background())
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !bytes.Contains(saved, []byte(second)) || !bytes.Contains(saved, []byte(`"complete":false`)) {
		t.Fatalf("a cut erased source evidence already read by restore: %q, %v", saved, err)
	}
}

func TestClaudeKeeperSettledEmptySourceRowCannotAdoptAnOlderWholeList(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_settled_empty_source_row")
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[\"source\"]}\n"
	write(t, c.sources, first, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	if err := ompsessions.Replace(context.Background(), c.conn, c.sources, c.k.sources.saved, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	c = c.next(t, dsnFile, 2)
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !bytes.Contains(saved, []byte(first)) || !strings.Contains(string(saved), `"complete":false`) {
		t.Fatalf("an older whole local list erased the settled row's loss: %q, %v", saved, err)
	}
}

func TestClaudeKeeperAdoptionRepeatsTheWordsThenSourcesRead(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_adopt_words_then_sources")
	c := newKeeperRig(t, dsnFile)
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
	const later = "{\"session\":\"later\",\"complete\":true,\"sources\":[\"later-source\"]}\n"
	write(t, c.sources, first, time.Now())
	write(t, c.transcript, "{\"n\":1}\n", time.Now())
	c.save()
	appendTo(t, c.transcript, "{\"n\":2}\n")
	c.fault = answerLost
	c.save()
	appendTo(t, c.transcript, "{\"n\":3}\n")
	old := c.k.appendRow
	changed := false
	c.k.appendRow = func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, at time.Time) error {
		err := old(ctx, conn, path, saved, content, at)
		var moved *ompsessions.MovedError
		if path == c.transcript && errors.As(err, &moved) && !changed {
			changed = true
			appendTo(t, c.sources, later)
			appendTo(t, c.transcript, "{\"source\":\"later-source\",\"n\":4}\n")
		}
		return err
	}
	c.save()
	if !changed {
		t.Fatal("the fixture did not reach the pending transcript adoption")
	}
	c.wantConversation("after adopting and repeating the entire read order", `{"n":1}`, `{"n":2}`, `{"n":3}`, `{"source":"later-source","n":4}`)
	saved, _, err := ompsessions.Read(context.Background(), c.conn, c.sources)
	if err != nil || !bytes.Contains(saved, []byte(later)) {
		t.Fatalf("the adopted transcript advanced without its newly read source declaration: %q, %v", saved, err)
	}
}

func TestClaudeKeeperFailedSourceSaveCannotRestoreTheOldPrefixAfterARewrite(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_rewrite_source_failure")
	for _, tc := range []struct {
		name          string
		fault         rowFault
		pendingAppend bool
	}{
		{fmt.Sprintf("source fault %d", connectionLost), connectionLost, false},
		{fmt.Sprintf("source fault %d", answerLost), answerLost, false},
		{"source connection lost after unanswered transcript append", connectionLost, true},
		{"source answer lost after unanswered transcript append", answerLost, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[]}\n"
			const a, b, last = "{\"n\":1}\n", "{\"n\":2}\n", "{\"n\":3}\n"
			long := "{\"text\":\"" + strings.Repeat("x", tailWindow+128) + "\"}\n"
			write(t, c.sources, first, time.Now())
			initial := a + long
			if tc.pendingAppend {
				initial = a
			}
			write(t, c.transcript, initial, time.Now())
			c.save()
			if tc.pendingAppend {
				appendTo(t, c.transcript, long)
				c.fault = answerLost
				c.save()
				if c.fault != noFault || len(c.k.transcript.pending) != 1 || len(c.k.sources.pending) != 0 {
					t.Fatal("the unanswered append did not leave only the transcript write pending")
				}
				c.wantConversation("after the long transcript append commits without an answer", strings.TrimSpace(a), strings.TrimSpace(long))
			}
			rewrite := func(content string) {
				t.Helper()
				file, err := os.OpenFile(c.transcript, os.O_WRONLY|os.O_TRUNC, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = file.WriteString(content)
				if err := errors.Join(err, file.Close()); err != nil {
					t.Fatal(err)
				}
			}
			rewrite(b)
			appendTo(t, c.sources, second)
			c.fault = tc.fault
			c.save()
			if c.fault != noFault || len(c.k.sources.pending) == 0 {
				t.Fatal("the source save did not consume its injected fault")
			}
			c.wantConversation("while the source save of a detected rewrite is unconfirmed", strings.TrimSpace(a), strings.TrimSpace(long))
			rewrite(b + long + last)
			adoptionReached := false
			if tc.pendingAppend {
				replace := c.k.replaceRow
				c.k.replaceRow = func(ctx context.Context, conn *ompsessions.Conn, path string, saved int64, content []byte, at time.Time) error {
					err := replace(ctx, conn, path, saved, content, at)
					var moved *ompsessions.MovedError
					if path == c.transcript && errors.As(err, &moved) {
						adoptionReached = true
					}
					return err
				}
			}
			c.save()
			if tc.pendingAppend && (!adoptionReached || len(c.k.transcript.pending) != 0) {
				t.Fatal("the rewrite did not reach and settle the pending transcript append")
			}
			c.wantConversation("after the rewrite grows across the old saved tail", strings.TrimSpace(b), strings.TrimSpace(long), strings.TrimSpace(last))
		})
	}
}

func TestClaudeKeeperAcquisitionMarksAnUnreadableLocalFileIncompleteBeforeRestore(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_keeper_unreadable_acquisition")
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[\"first-source\"]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[\"second-source\"]}\n"
	const incomplete = "{\"session\":\"" + claudeSession + "\",\"complete\":false,\"sources\":[]}\n"
	const original = "{\"n\":1}\n"
	const replacement = "{\"n\":2,\"text\":\"a newer different transcript\"}\n"
	for _, tc := range []struct {
		name       string
		unreadable func(*keeperRig) string
	}{
		{"unreadable transcript", func(c *keeperRig) string { return c.transcript }},
		{"unreadable list", func(c *keeperRig) string { return c.sources }},
		{"absent transcript", func(*keeperRig) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c := newKeeperRig(t, dsnFile)
			at := time.Unix(1700000000, 0)
			write(t, c.sources, first+second, at)
			write(t, c.transcript, original, at)
			c.save()
			saved, ok, err := ompsessions.Read(ctx, c.conn, c.sources)
			if err != nil || !ok || semanticTranscript(string(saved)) != semanticTranscript(first+second) {
				t.Fatalf("the initial saved source list is not known complete: %q, row %t, %v", saved, ok, err)
			}
			if err := os.Remove(c.transcript); err != nil {
				t.Fatal(err)
			}
			unreadable := tc.unreadable(c)
			if unreadable != "" {
				if err := os.Remove(unreadable); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				if err := os.Mkdir(unreadable, 0o700); err != nil {
					t.Fatal(err)
				}
				if _, _, err := readHead(unreadable, 1); err == nil || errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the read of %s = %v, want a failure other than a missing file", unreadable, err)
				}
			}
			if _, _, err := readHead(c.transcript, 1); unreadable != c.transcript && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the transcript read = %v, want a missing file", err)
			}
			k, err := newClaudeKeeper(c.env, c.transcript, "", c.log)
			if err != nil {
				t.Fatal(err)
			}
			k.own(c.k.fence.Claim, 2, claudelaunch.NewSessionID())
			t.Cleanup(k.interrupt)
			if err := k.readLocals(); err != nil {
				t.Fatal(err)
			}
			wantWords, wantList := original, first+second
			if unreadable != "" {
				if err := os.Remove(unreadable); err != nil {
					t.Fatal(err)
				}
				wantList += incomplete
			}
			if unreadable == c.transcript {
				write(t, c.transcript, replacement, at.Add(time.Hour))
				wantWords = replacement
			}
			if err := k.acquire(ctx, c.conn); err != nil {
				t.Fatal(err)
			}
			k.conn, k.locals = c.conn, nil
			wantSources := func(when string) {
				t.Helper()
				saved, ok, err := ompsessions.Read(ctx, c.conn, c.sources)
				if err != nil || !ok {
					t.Fatalf("%s the saved source list cannot be read: row %t, %v", when, ok, err)
				}
				if semanticTranscript(string(saved)) != semanticTranscript(wantList) {
					t.Errorf("%s the saved source list = %q, want %q", when, saved, wantList)
				}
			}
			wantSources("after acquisition, before restore can take the later transcript")
			c.wantConversation("after acquisition, before restoring the transcript", strings.TrimSpace(original))
			for _, file := range []*keptFile{k.sources, k.transcript} {
				if err := k.restore(ctx, file); err != nil {
					t.Fatal(err)
				}
			}
			k.claimed = nil
			c.k = k
			if got := semanticTranscript(local(t, c.transcript)); got != strings.TrimSpace(wantWords) {
				t.Fatalf("the restored transcript = %q, want %q", got, wantWords)
			}
			c.save()
			c.wantBoth(t, "after saving the restored transcript", strings.TrimSpace(wantWords))
			wantSources("after saving the restored transcript")
			for _, path := range []string{c.transcript, c.sources} {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			c = c.next(t, dsnFile, 3)
			c.wantBoth(t, "after takeover restores both files onto a new disk", strings.TrimSpace(wantWords))
			wantSources("after takeover")
			if got := semanticTranscript(local(t, c.sources)); got != semanticTranscript(wantList) {
				t.Errorf("the source list restored by takeover = %q, want %q", got, wantList)
			}
		})
	}
}

func keeperOrderSourceLine(n uint8) string {
	return fmt.Sprintf("{\"session\":\"session-%d\",\"complete\":true,\"sources\":[\"source-%d\"]}\n", n, n)
}

func keeperOrderDeclaredSources(content string) uint8 {
	if content != "" && !strings.HasSuffix(content, "\n") {
		return 0
	}
	var declared uint8
	for _, line := range keeperOrderLines(content) {
		var entry struct {
			Sources []string `json:"sources"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			return 0
		}
		for _, source := range entry.Sources {
			number, err := strconv.ParseUint(strings.TrimPrefix(source, "source-"), 10, 8)
			if err == nil && strings.HasPrefix(source, "source-") {
				declared = max(declared, uint8(number))
			}
		}
	}
	return declared
}

func keeperOrderSourceFault(transcript, sources string) string {
	named := make(map[string]bool)
	for _, line := range keeperOrderLines(sources) {
		var source struct {
			Session  string   `json:"session"`
			Complete bool     `json:"complete"`
			Sources  []string `json:"sources"`
		}
		if json.Unmarshal([]byte(line), &source) != nil || !source.Complete {
			return ""
		}
		named[source.Session] = true
		for _, id := range source.Sources {
			named[id] = true
		}
	}
	if len(named) == 0 || !strings.HasSuffix(sources, "\n") {
		return ""
	}
	for _, line := range keeperOrderLines(transcript) {
		var row struct {
			Source string `json:"source"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Source != "" && !named[row.Source] {
			return "a saved whole source list omits a session whose words the saved transcript holds"
		}
	}
	return ""
}

func TestTheKeeperWalkSeesMissingSourceEvidence(t *testing.T) {
	t.Parallel()
	row := keeperOrderRow{name: "source saves disabled", lines: 2, sources: true, sourceControl: true}
	w := walkKeeperOrders(t, row, keeperOrderStates)
	const want = "a saved whole source list omits a session whose words the saved transcript holds"
	if !slices.ContainsFunc(w.faults, func(f *keeperOrderFault) bool { return f.text == want }) {
		t.Fatalf("the walk does not detect missing source evidence in %d states", len(w.nodes))
	}
}

func TestKeeperSourceWalkRedeclaresASourceLostAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, staleProcess := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale process declaration %t", staleProcess), func(t *testing.T) {
			t.Parallel()
			dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_source_restart")
			row := keeperOrderRow{lines: 2, starts: 1, sources: true}
			r := newKeeperOrderRig(t, row, dsn, dsnFile, 0)
			s := row.begin(r)
			take := func(name string) string {
				t.Helper()
				steps := r.steps(&s)
				at := slices.IndexFunc(steps, func(step keeperOrderStep) bool { return step.name == name })
				if at < 0 {
					t.Fatalf("the source walk does not offer %q", name)
				}
				next, fault := r.after(s, steps[at])
				s = next
				return fault
			}
			for _, name := range []string{"the plugin declares the next source before its words", "the next generation starts on a new volume"} {
				if fault := take(name); fault != "" {
					t.Fatalf("%s: %s", name, fault)
				}
			}
			if strings.Contains(s.files[3].content, `"source-2"`) {
				t.Fatal("the fixture retained the unsaved source declaration on the new volume")
			}
			if staleProcess {
				s.declared = 2
			}
			canWrite := slices.ContainsFunc(r.steps(&s), func(step keeperOrderStep) bool { return step.name == "Claude Code writes line 2" })
			if canWrite != staleProcess {
				t.Fatalf("writing words without their source in the restored list is offered %t, want %t", canWrite, staleProcess)
			}
			if !staleProcess {
				if fault := take("the plugin declares the next source before its words"); fault != "" {
					t.Fatal(fault)
				}
			}
			if fault := take("Claude Code writes line 2"); fault != "" {
				t.Fatal(fault)
			}
			fault := take("a whole source-list save commits but its answer is lost")
			if staleProcess {
				const want = "a saved whole source list omits a session whose words the saved transcript holds"
				if fault != want {
					t.Fatalf("the stale-process negative control found %q, want %q", fault, want)
				}
				return
			}
			if fault != "" {
				t.Fatal(fault)
			}
			if fault := take("the periodic save runs"); fault != "" {
				t.Fatal(fault)
			}
			if !strings.Contains(s.saved[0].content, `"source":"source-2"`) || !strings.Contains(s.saved[3].content, `"source-2"`) {
				t.Fatalf("the redeclared source did not cover its saved words: transcript %q, sources %q", s.saved[0].content, s.saved[3].content)
			}
		})
	}
}

func TestKeeperSourceWalkKeepsARestoredDeclarationAcrossASameVolumeStart(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_keeper_source_same_volume")
	row := keeperOrderRow{lines: 2, starts: 1, sources: true}
	r := newKeeperOrderRig(t, row, dsn, dsnFile, 0)
	s := row.begin(r)
	for _, name := range []string{
		"the plugin declares the next source before its words",
		"the generation is killed, and the next one starts on the same volume",
		"Claude Code writes line 2",
		"the periodic save runs",
	} {
		steps := r.steps(&s)
		at := slices.IndexFunc(steps, func(step keeperOrderStep) bool { return step.name == name })
		if at < 0 {
			t.Fatalf("the source walk does not offer %q after retaining a declaration", name)
		}
		next, fault := r.after(s, steps[at])
		if fault != "" {
			t.Fatalf("%s: %s", name, fault)
		}
		s = next
	}
	if !strings.Contains(s.saved[0].content, `"source":"source-2"`) || !strings.Contains(s.saved[3].content, `"source-2"`) {
		t.Fatalf("the restored declaration did not cover the next words: transcript %q, sources %q", s.saved[0].content, s.saved[3].content)
	}
}
