package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// ompsessions' TestOpeningMetadataRefusalSendsNoSQL proves no Query precedes
// ompsessions.ErrOpeningMetadata. At the existing row-write fault boundary the keeper must preserve
// the unsaved file and state, not treat it as a write whose answer was lost. Genuinely uncertain
// writes keep their separate adoption test.
func TestAClaudeOpeningMetadataRefusalKeepsTheFileWithoutAPendingSave(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_opening_metadata")
	for _, kind := range []string{"fresh transcript", "appended transcript", "record"} {
		t.Run(kind, func(t *testing.T) {
			c := newKeeperRig(t, dsnFile)
			path, content := c.transcript, "{\"n\":1}\n"
			f := c.k.transcript
			if kind == "record" {
				path, content, f = c.record, `{"count":1}`, c.k.record
			}
			write(t, path, content, time.Now())
			if kind == "appended transcript" {
				c.save()
				c.wantRow(path, content, "before metadata refusal")
				appendTo(t, path, "{\"n\":2}\n")
				content += "{\"n\":2}\n"
			}
			if f.path == "" {
				f.path = c.k.find()
			}
			infoBefore, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			before := f.keptState
			pending := append([]pendingSave(nil), f.pending...)
			calls, method := 0, ""
			refuse := func(name string) rowWrite {
				return func(context.Context, *ompsessions.Conn, string, int64, []byte, time.Time) error {
					calls++
					method = name
					return fmt.Errorf("%s: open the save: %w", name, ompsessions.ErrOpeningMetadata)
				}
			}
			c.k.appendRow, c.k.replaceRow = refuse("Append"), refuse("Replace")
			err = c.k.saveFile(context.Background(), f)
			wantMethod := "Replace"
			if kind == "appended transcript" {
				wantMethod = "Append"
			}
			if !errors.Is(err, ompsessions.ErrOpeningMetadata) || calls != 1 || method != wantMethod {
				t.Fatalf("save = %v, %d %s attempts; want a wrapped metadata refusal from %s and one attempt", err, calls, method, wantMethod)
			}
			if got := local(t, path); got != content {
				t.Fatalf("local unsaved file changed: %q, want %q", got, content)
			}
			infoAfter, err := os.Stat(path)
			if err != nil || !os.SameFile(infoBefore, infoAfter) || infoBefore.Size() != infoAfter.Size() ||
				!infoBefore.ModTime().Equal(infoAfter.ModTime()) || infoBefore.Mode() != infoAfter.Mode() {
				t.Fatalf("metadata refusal changed the local file's identity or metadata: %v", err)
			}
			if !reflect.DeepEqual(before, f.keptState) || !reflect.DeepEqual(pending, f.pending) || f.stopped {
				t.Fatalf("refusal changed saved state, added a pending save or stopped the writer: %+v", f)
			}
			if kind == "fresh transcript" {
				if _, err := os.Stat(path + SavedMarkerSuffix); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("an unsaved transcript was marked saved: %v", err)
				}
			}
			c.k.save(context.Background())
			if !strings.Contains(c.log.String(), ompsessions.ErrOpeningMetadata.Error()) || len(f.pending) != 0 {
				t.Fatalf("refusal did not use the existing reporting path, or added pending: %q %+v", c.log.String(), f.pending)
			}
			if kind == "appended transcript" {
				c.wantRow(path, "{\"n\":1}\n", "after metadata refusal")
			} else if row, found, err := ompsessions.Read(context.Background(), c.conn, path); err != nil || found {
				t.Fatalf("refused save left a row %q, %t, %v", row, found, err)
			}
		})
	}
}
