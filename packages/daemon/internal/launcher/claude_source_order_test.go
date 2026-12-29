package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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
	k.readLocals()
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
	for _, fault := range []rowFault{connectionLost, answerLost} {
		t.Run(fmt.Sprintf("source fault %d", fault), func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[]}\n"
			const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[]}\n"
			const a, b, last = "{\"n\":1}\n", "{\"n\":2}\n", "{\"n\":3}\n"
			long := "{\"text\":\"" + strings.Repeat("x", tailWindow+128) + "\"}\n"
			write(t, c.sources, first, time.Now())
			write(t, c.transcript, a+long, time.Now())
			c.save()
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
			c.fault = fault
			c.save()
			c.wantConversation("while the source save of a detected rewrite is unconfirmed", strings.TrimSpace(a), strings.TrimSpace(long))
			rewrite(b + long + last)
			c.save()
			c.wantConversation("after the rewrite grows across the old saved tail", strings.TrimSpace(b), strings.TrimSpace(long), strings.TrimSpace(last))
		})
	}
}
