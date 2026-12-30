//go:build natslive

package fanoutcmd_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/fanoutcmd"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const stream = "KV_" + native.MarksBucket

type hub struct {
	url, seedFile string
	conn          *nats.Conn
	store         *markstore.Store
	again         time.Duration
}

func startHub(t *testing.T) hub {
	t.Helper()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := user.PublicKey()
	require.NoError(t, err)
	seed, err := user.Seed()
	require.NoError(t, err)
	h := hub{url: testnats.StartNkeyAuthorized(t, public), seedFile: filepath.Join(t.TempDir(), "seed")}
	require.NoError(t, os.WriteFile(h.seedFile, seed, 0o600))
	h.conn, err = testnats.ConnectSeed(t, h.url, string(seed), nats.ReconnectBufSize(-1))
	require.NoError(t, err)
	makeStore(t, h.conn)
	h.store, err = markstore.New(h.conn, "fanoutcmd_test", nil)
	require.NoError(t, err)
	return h
}

func makeStore(t *testing.T, conn *nats.Conn) {
	t.Helper()
	js, err := conn.JetStream()
	require.NoError(t, err)
	row, err := topology.SessionMarks("the-store", 1)
	require.NoError(t, err)
	row.Stream.Replicas = 1
	_, err = js.AddStream(row.Stream)
	require.NoError(t, err)
}

func (h hub) run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	flags := []string{"marks", args[0], "--servers", h.url, "--seed-file", h.seedFile}
	if args[0] == "end" {
		flags = append(flags, "--look-again-after", h.again.String())
	}
	args = append(flags, args[1:]...)
	code = fanoutcmd.Command(testwait.Context(t), args, &out, &errs)
	return code, out.String(), errs.String()
}

func (h hub) mark(t *testing.T, owner, session, id string) {
	t.Helper()
	ctx := testwait.Context(t)
	reading, err := h.store.Read(ctx, owner, session)
	require.NoError(t, err)
	_, err = h.store.Set(ctx, reading, native.Mark{State: native.MarkStateStands, ID: id, At: time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC), Host: "a-host", Title: "a title"})
	require.NoError(t, err)
}

func (h hub) standing(t *testing.T, owner, session string) (marks.Standing, native.Mark) {
	t.Helper()
	reading, err := h.store.Read(testwait.Context(t), owner, session)
	require.NoError(t, err)
	return reading.Judge(marks.Owners{owner: {}})
}

func TestMarksEndEndsTheMarkThatItShows(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")

	code, stdout, stderr := h.run(t, "end", "alpha", "ses_a")
	require.Equal(t, 0, code, stderr)
	require.Contains(t, stdout, `read: mark.alpha.ses_a, stands since 2026-12-28T01:00:00Z on host "a-host": "a title"`)
	require.Contains(t, stdout, "the store holds: mark.alpha.ses_a, ended at ")
	standing, mark := h.standing(t, "alpha", "ses_a")
	require.Equal(t, marks.Ended, standing)
	require.Equal(t, native.MarkEndOperator, mark.Reason)

	code, stdout, stderr = h.run(t, "end", "alpha", "ses_a")
	require.Equal(t, 0, code, stderr)
	require.Contains(t, stdout, "read: mark.alpha.ses_a, ended at ")
	_, again := h.standing(t, "alpha", "ses_a")
	require.Equal(t, mark.ID, again.ID, "an answer to the mark can still wait for its end")
	require.True(t, again.At.After(mark.At), "the end that shows can be the one before a mark that is lost")
}

func TestMarksEndEndsEachMarkAlsoAfterOneThatFails(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
	h.mark(t, "alpha", "ses_c", "22222222222222222222222222222222")
	h.mark(t, "alpha", "ses_d", "33333333333333333333333333333333")

	code, stdout, stderr := h.run(t, "end", "alpha", "ses_a", "no.session", "ses_c")
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "no.session")
	for _, session := range []string{"ses_a", "ses_c"} {
		require.Contains(t, stdout, "the store holds: mark.alpha."+session+", ended at ")
		standing, _ := h.standing(t, "alpha", session)
		require.Equal(t, marks.Ended, standing)
	}
	standing, _ := h.standing(t, "alpha", "ses_d")
	require.Equal(t, marks.Stands, standing, "a session that the call does not name")
}

// The end of ses_a is gone some time after the command has read it back, and a mark stands in its place.
func TestMarksEndLooksAtEachKeyOnceMore(t *testing.T) {
	h := startHub(t)
	h.again = 2 * time.Second
	for _, session := range []string{"ses_a", "ses_b"} {
		h.mark(t, "alpha", session, "11111111111111111111111111111111")
	}
	overwritten := make(chan struct{})
	go func() {
		defer close(overwritten)
		testwait.Eventually(t, "both ends are there", func() bool {
			standing, _ := h.standing(t, "alpha", "ses_b")
			return standing == marks.Ended
		})
		h.mark(t, "alpha", "ses_a", "22222222222222222222222222222222")
	}()
	code, stdout, stderr := h.run(t, "end", "alpha", "ses_a", "ses_b")
	<-overwritten
	require.Equal(t, 1, code, "the command says nothing of a mark that stands again")
	require.Contains(t, stdout, "the store holds: mark.alpha.ses_a, ended at ")
	require.Contains(t, stderr, "ses_a is suspended again: 2s after the end, the store holds mark.alpha.ses_a, stands since ")
	require.NotContains(t, stderr, "ses_b")
}

// The agent is suspended again right after the command has written the end.
func TestMarksEndFailsWhereItReadsAnotherMarkBack(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
	relay := testnats.StartPublishRewriteRelayOn(t, h.url, "$JS.API.STREAM.MSG.GET."+stream, func(request []byte) ([]byte, error) {
		if standing, _ := h.standing(t, "alpha", "ses_a"); standing == marks.Ended {
			h.mark(t, "alpha", "ses_a", "22222222222222222222222222222222")
		}
		return request, nil
	})
	command := h
	command.url = relay.URL()

	code, stdout, stderr := command.run(t, "end", "alpha", "ses_a")
	require.Equal(t, 1, code, stdout)
	require.Contains(t, stdout, "the store holds: mark.alpha.ses_a, stands since")
	require.Contains(t, stderr, "does not read back as it was written")
	require.Contains(t, stderr, "ses_a is still suspended")
}

func TestMarksEndWritesNothingWhereItCannotReadTheMark(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
	relay := testnats.StartUnansweredRelayOn(t, h.url, "$JS.API.STREAM.MSG.GET."+stream)
	relay.Misdirect(0, 1000, "nobody.answers.this")
	command := h
	command.url = relay.URL()

	code, stdout, stderr := command.run(t, "end", "alpha", "ses_a")
	require.Equal(t, 1, code, stdout)
	require.Positive(t, relay.Sent())
	require.Contains(t, stderr, "read the mark of ses_a under alpha")
	require.Contains(t, stderr, "if ses_a is suspended, it still is")
	require.Empty(t, stdout)
	standing, _ := h.standing(t, "alpha", "ses_a")
	require.Equal(t, marks.Stands, standing)
}

func TestMarksEndSaysThatAFullStoreRefusesTheEnd(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
	js, err := h.conn.JetStream()
	require.NoError(t, err)
	info, err := js.StreamInfo(stream)
	require.NoError(t, err)
	room := info.Config.MaxBytes
	info.Config.MaxBytes = int64(info.State.Bytes)
	_, err = js.UpdateStream(&info.Config)
	require.NoError(t, err)

	code, stdout, stderr := h.run(t, "end", "alpha", "ses_a")
	require.Equal(t, 1, code, stdout)
	require.Contains(t, stderr, "maximum bytes exceeded")
	require.Contains(t, stderr, "ses_a is still suspended")
	require.NotContains(t, stdout, "the store holds")
	standing, _ := h.standing(t, "alpha", "ses_a")
	require.Equal(t, marks.Stands, standing)

	info.Config.MaxBytes = room
	_, err = js.UpdateStream(&info.Config)
	require.NoError(t, err)
	code, stdout, stderr = h.run(t, "end", "alpha", "ses_a")
	require.Equal(t, 0, code, stderr)
	require.Regexp(t, "(?m)^the store holds: mark[.]alpha[.]ses_a, ended at [^ ]+: "+native.MarkEndOperator+"$", stdout, "the command shows the end that the store has taken")
	standing, mark := h.standing(t, "alpha", "ses_a")
	require.Equal(t, marks.Ended, standing, "the store has room again")
	require.Equal(t, []string{"11111111111111111111111111111111", native.MarkEndOperator}, []string{mark.ID, mark.Reason})
}

func TestMarksEndWritesNothingOverAMarkThatHasChanged(t *testing.T) {
	const id = "22222222222222222222222222222222"
	for name, row := range map[string]struct {
		changes func(t *testing.T, h hub)
		stands  marks.Standing
	}{
		"the agent is suspended anew": {func(t *testing.T, h hub) { h.mark(t, "alpha", "ses_a", id) }, marks.Stands},
		"the owner has ended it": {func(t *testing.T, h hub) {
			reading, err := h.store.Read(testwait.Context(t), "alpha", "ses_a")
			require.NoError(t, err)
			_, err = h.store.End(testwait.Context(t), reading, native.MarkEndResumed, time.Now())
			require.NoError(t, err)
		}, marks.Ended},
		"the mark has gone": {func(t *testing.T, h hub) {
			js, err := h.conn.JetStream()
			require.NoError(t, err)
			_, err = js.PublishMsg(&nats.Msg{Subject: "$KV." + native.MarksBucket + ".mark.alpha.ses_a", Header: nats.Header{"KV-Operation": {"DEL"}}})
			require.NoError(t, err)
			reading, err := h.store.Read(testwait.Context(t), "alpha", "")
			require.NoError(t, err)
			_, err = h.store.SetOwnerGone(testwait.Context(t), reading)
			require.NoError(t, err)
		}, marks.Absent},
	} {
		t.Run(name, func(t *testing.T) {
			h := startHub(t)
			h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
			relay := testnats.StartPublishRewriteRelayOn(t, h.url, "$KV."+native.MarksBucket+".mark.alpha.ses_a", func(request []byte) ([]byte, error) {
				row.changes(t, h)
				return request, nil
			})
			command := h
			command.url = relay.URL()

			code, stdout, stderr := command.run(t, "end", "alpha", "ses_a")
			require.Equal(t, 1, code, stdout)
			require.Equal(t, row.stands == marks.Stands, strings.Contains(stderr, "ses_a is still suspended"), stderr)
			standing, mark := h.standing(t, "alpha", "ses_a")
			require.Equal(t, row.stands, standing)
			require.NotEqual(t, native.MarkEndOperator, mark.Reason)
		})
	}
}

// An operator's user takes its replies on its own prefix alone.
func TestMarksCommandsTakeAnOperatorsTokenAsItIs(t *testing.T) {
	const token = "a-token"
	_, url := testnats.StartConfig(t, fmt.Sprintf(`authorization { users: [
		{ user: "admin", password: "admin" },
		{ user: %q, password: %q, permissions: { publish: ">", subscribe: %q } },
	] }`, natscred.ServiceUser, token, natsgrant.OperatorInbox+".>"), []string{"-js"}, false)
	conn := testnats.Connect(t, url, nats.UserInfo("admin", "admin"), nats.ReconnectBufSize(-1))
	makeStore(t, conn)
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(token), 0o600))

	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer cancel()
	code := fanoutcmd.Command(ctx, []string{"marks", "complete", "--owner-is-gone", "--servers", url, "--token-file", tokenFile, "alpha"}, &stdout, &stderr)
	require.Equal(t, 0, code, stderr.String())
	require.Contains(t, stdout.String(), "the store holds: complete.alpha names this store")
}

func TestMarksCompleteReadsNoOtherOwnersMarks(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
	relay := testnats.StartUnansweredRelayOn(t, h.url, "$JS.API.STREAM.MSG.GET."+stream)
	command := h
	command.url = relay.URL()
	reads := func() int {
		before := relay.Sent()
		code, stdout, stderr := command.run(t, "complete", "--owner-is-gone", "alpha")
		require.Equal(t, 0, code, stderr)
		require.Contains(t, stdout, "goes on counting: mark.alpha.ses_a, stands since")
		return relay.Sent() - before
	}
	reads()
	alone := reads()
	require.Positive(t, alone)
	for i := range 10 {
		h.mark(t, "beta", fmt.Sprintf("ses_%d", i), "22222222222222222222222222222222")
	}
	require.Equal(t, alone, reads())
}

func TestMarksCompleteWarnsOfAnOwnerThatTheStoreDoesNotKnow(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
	code, _, stderr := h.run(t, "complete", "--owner-is-gone", "alpha")
	require.Equal(t, 0, code)
	require.Empty(t, stderr)
	code, _, stderr = h.run(t, "complete", "--owner-is-gone", "alhpa")
	require.Equal(t, 0, code, "after a loss the store holds no key of any owner")
	require.Contains(t, stderr, "holds no key of alhpa")
}

func TestMarksEndEndsTheSuspendOfASessionWhoseMarkIsLost(t *testing.T) {
	h := startHub(t)
	code, stdout, stderr := h.run(t, "end", "alpha", "ses_a")
	require.Equal(t, 0, code, stderr)
	require.Contains(t, stderr, "ses_a has no mark under this owner")
	require.Contains(t, stdout, "the store holds: mark.alpha.ses_a, ended at ")
	standing, mark := h.standing(t, "alpha", "ses_a")
	require.Equal(t, marks.Ended, standing)
	require.Equal(t, []string{native.UndecodableMarkID, native.MarkEndOperator}, []string{mark.ID, mark.Reason})
}

func TestMarksCompleteFreesTheSessionsOfAnOwnerThatIsGone(t *testing.T) {
	h := startHub(t)
	h.mark(t, "alpha", "ses_a", "11111111111111111111111111111111")
	h.mark(t, "beta", "ses_b", "22222222222222222222222222222222")

	code, stdout, stderr := h.run(t, "complete", "alpha")
	require.Equal(t, 2, code)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "--owner-is-gone is required")
	standing, _ := h.standing(t, "alpha", "ses_crashed")
	require.Equal(t, marks.Unknown, standing)

	code, stdout, stderr = h.run(t, "complete", "--owner-is-gone", "alpha")
	require.Equal(t, 0, code, stderr)
	require.Contains(t, stdout, "read: no complete.alpha in this store, the-store")
	require.Contains(t, stdout, "goes on counting: mark.alpha.ses_a, stands since")
	require.NotContains(t, stdout, "ses_b")
	require.Contains(t, stdout, "the store holds: complete.alpha names this store, the-store")
	standing, _ = h.standing(t, "alpha", "ses_crashed")
	require.Equal(t, marks.Absent, standing)
	reading, err := h.store.Read(testwait.Context(t), "alpha", "ses_crashed")
	require.NoError(t, err)
	require.True(t, reading.Ends("33333333333333333333333333333333"), "its answer goes too")
	standing, _ = h.standing(t, "alpha", "ses_a")
	require.Equal(t, marks.Stands, standing)

	code, stdout, _ = h.run(t, "complete", "--owner-is-gone", "alpha")
	require.Equal(t, 0, code)
	require.Contains(t, stdout, "nothing to write")
}

func TestMarksCommandsRefuseACallThatNamesNoOneUserOrMark(t *testing.T) {
	for _, args := range [][]string{
		{"marks", "end", "alpha", "ses_a"},
		{"marks", "end", "--servers", "nats://127.0.0.1:1", "alpha", "ses_a"},
		{"marks", "end", "--servers", "nats://127.0.0.1:1", "--seed-file", "s", "--token-file", "t", "alpha", "ses_a"},
		{"marks", "end", "--servers", "nats://127.0.0.1:1", "--seed-file", "s", "alpha"},
		{"marks", "end", "--owner-is-gone", "--servers", "nats://127.0.0.1:1", "--seed-file", "s", "alpha", "ses_a"},
		{"marks", "complete", "--owner-is-gone", "--servers", "nats://127.0.0.1:1", "--seed-file", "s"},
	} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, fanoutcmd.Command(testwait.Context(t), args, &stdout, &stderr), "%v", args)
		require.Empty(t, stdout.String())
	}
}
