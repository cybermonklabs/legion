package beside

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/nativeclient"
	"github.com/stretchr/testify/require"
)

func withHalfALine(t *testing.T, old string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "record.jsonl")
	require.NoError(t, os.WriteFile(file, []byte(old+"\n"+`{"at":"2027-`), 0o600))
	require.NoError(t, os.Mkdir(file+".new", 0o700))
	return file
}

func TestTheRecordOfMessagesGoesOnWhereItCannotBeWrittenAnew(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	file := withHalfALine(t, `{"at":"`+time.Now().UTC().Format(time.RFC3339)+`","id":"m1"}`)
	record, err := openHandled(file, log)
	require.NoError(t, err)
	require.NoError(t, record.add("m2", false))
	again, err := openHandled(file, log)
	require.NoError(t, err)
	for _, id := range []string{"m1", "m2"} {
		answer, is := again.answer(id)
		require.True(t, is, "%s is not in the record", id)
		require.Equal(t, nativeclient.Handled, answer)
	}
}

func TestTheNamesOfMessagesGoOnWhereTheyCannotBeWrittenAnew(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	file := withHalfALine(t, `{"at":"`+time.Now().UTC().Format(time.RFC3339)+`","id":"m1","names":["one"]}`)
	known := openNames(file, log)
	_, err := known.id(agentSent("e2", "two"), "m2")
	require.NoError(t, err)
	id, err := openNames(file, log).id(agentSent("e2", "two"), "another")
	require.NoError(t, err)
	require.Equal(t, "m2", id)
}
