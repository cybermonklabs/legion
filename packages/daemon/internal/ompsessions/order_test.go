package ompsessions

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

func shown(statement string) string {
	if name := openingName(statement); name != "" {
		return name
	}
	if first, _, more := strings.Cut(statement, "\n"); more {
		return fmt.Sprintf("%q…", first)
	}
	return fmt.Sprintf("%q", statement)
}

func orderFailure(sent []string) string {
	if len(sent) == 0 {
		return "the call sent no statement"
	}
	opens := func(statement string) bool {
		return isOpening(statement) || strings.HasPrefix(strings.ToLower(statement), "begin")
	}
	for i := 0; i < len(sent); {
		opening := sent[i]
		if !isOpening(opening) {
			return fmt.Sprintf("statement %d, %s, is not a whole version-selected opening: the transaction opens another way, "+
				"or the statement runs outside one", i+1, shown(opening))
		}
		end := i + 1
		if isWriteOpening(opening) {
			if end >= len(sent) || sent[end] != readOnlyCheck {
				got := "nothing"
				if end < len(sent) {
					got = shown(sent[end])
				}
				return fmt.Sprintf("statement %d, after %s, is %s, want the read-only check %q", end+1, shown(opening), got, readOnlyCheck)
			}
			end++
		}
		work := 0
		for end < len(sent) && sent[end] != "commit" && sent[end] != "rollback" {
			if opens(sent[end]) {
				return fmt.Sprintf("statement %d, %s, opens a transaction inside another", end+1, shown(sent[end]))
			}
			end++
			work++
		}
		if end == len(sent) {
			return fmt.Sprintf("the transaction %s opened never ends with commit or rollback", shown(opening))
		}
		if work == 0 {
			return fmt.Sprintf("the transaction %s opened runs no work", shown(opening))
		}
		i = end + 1
	}
	return ""
}

func TestEveryTransactionPinsBeforeItsWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	testdb.RequireUnderBazel(t)
	dsn := testdb.PlainDatabase(t, "legion_ompsessions_order")
	traced := &tracer{}
	sessions := tracedConn(t, dsn, traced)
	admin := connectFor(t, dsn)
	for _, statement := range slices.Concat(idTable, refTables) {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	first, second := blobHash("first"), blobHash("second")
	putBlobs(t, admin, first, second)
	content := []byte(podSession + imageLine(first))
	for _, call := range []struct {
		name string
		run  func() error
	}{
		{"CreateTables", func() error { return CreateTables(ctx, sessions) }},
		{"Import", func() error {
			_, err := Import(ctx, sessions, podSessionFile, content, time.UnixMilli(podSessionWritten))
			return err
		}},
		{"Written", func() error {
			_, _, err := Written(ctx, sessions, podSessionFile)
			return err
		}},
		{"FindByID", func() error {
			_, _, _, err := FindByID(ctx, sessions, podSessionID)
			return err
		}},
		{"FindByID of a session the id table does not lead to", func() error {
			_, _, _, err := FindByID(ctx, sessions, "no-such-session")
			return err
		}},
		{"List", func() error {
			_, err := List(ctx, sessions)
			return err
		}},
		{"DescribeHead", func() error {
			_, _, err := DescribeHead(ctx, sessions, podSessionFile)
			return err
		}},
		{"Read", func() error {
			_, _, err := Read(ctx, sessions, podSessionFile)
			return err
		}},
		{"Replace", func() error { return Replace(ctx, sessions, claudeTranscript, Absent, content, time.Now()) }},
		{"Append", func() error {
			return Append(ctx, sessions, claudeTranscript, int64(len(content)), []byte(imageLine(second)), time.Now())
		}},
		{"Replace of a session with references", func() error {
			return Replace(ctx, sessions, claudeTranscript, int64(len(content)+len(imageLine(second))), []byte("{\"n\":1}\n"), time.Now())
		}},
	} {
		t.Run(call.name, func(t *testing.T) {
			traced.take()
			if err := call.run(); err != nil {
				t.Fatal(err)
			}
			sent, _ := traced.take()
			statements := texts(sent)
			if failure := orderFailure(statements); failure != "" {
				t.Errorf("%s: %s; it sent %q", call.name, failure, statements)
			}
		})
	}
}
