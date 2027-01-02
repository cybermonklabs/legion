package dispatchtool

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestAMessageTurnRunsOnlyDispatchGetReads: the reads a message turn may run are the reads Dispatch
// answers on GET, so `related`, which asks on POST, is none of them, and no write is one.
func TestAMessageTurnRunsOnlyDispatchGetReads(t *testing.T) {
	if slices.Contains(ReadOnlyCommands, "related") || len(ReadOnlyCommands) != len(ReadCommands)-1 {
		t.Fatalf("the read-only commands are %v; want the reads %v without related", ReadOnlyCommands, ReadCommands)
	}
	for _, command := range ReadOnlyCommands {
		if why := MessageTurnRefusal(args(command, "--query", "plum")); why != "" {
			t.Errorf("the read %s was refused: %s", command, why)
		}
	}
	for _, c := range []struct {
		argv []string
		why  string
	}{
		{[]string{"comment", "--issue", "LEGION-9", "--body", "x"}, "`dispatch comment` is none of the commands"},
		{[]string{"resolve-comment", "c-1"}, "`dispatch resolve-comment` is none of the commands"},
		{[]string{"related", "--project", "LEGION", "--title", "x"}, "`dispatch related` is none of the commands"},
		{[]string{"issue-update", "--issue", "LEGION-9", "--status", "done"}, "`dispatch issue-update` is none of the commands"},
		{[]string{"api", "/api/v1/issues", "--method", "POST"}, "`dispatch api` is none of the commands"},
		{[]string{}, "`dispatch` is none of the commands"},
		{[]string{"search", "--query-file", "/etc/passwd"}, "hands dispatch a file of the daemon's host"},
	} {
		if why := MessageTurnRefusal(args(c.argv...)); !strings.Contains(why, c.why) {
			t.Errorf("%q: refusal %q; want one that says %q", c.argv, why, c.why)
		}
	}
	if why := MessageTurnRefusal(`"search"`); !strings.Contains(why, "JSON array of strings") {
		t.Errorf("arguments that are no JSON array were refused with %q", why)
	}
}

// TestAReadOnlyAnswerRunsReadsAndRefusesWritesBeforeTheyRun: an answer opened read-only runs a
// read as the session with the host's token file, and refuses a write, which never starts the
// dispatch command.
func TestAReadOnlyAnswerRunsReadsAndRefusesWritesBeforeTheyRun(t *testing.T) {
	f := newFixture(t, "")
	answer, err := OpenReadOnly(f.host, session, question)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = answer.Close() })
	f.clear()
	got := answer.Run(context.Background(), Call{Seq: 1, N: 1, Args: args("search", "--query", "plum")})
	if !got.Ran || got.Exit != 0 || !f.ran() || !slices.Equal(f.argv(), []string{"search", "--query", "plum"}) {
		t.Fatalf("the read did not run: %+v", got)
	}
	environ := f.file("environ")
	if !strings.Contains(environ, "DISPATCH_SESSION_ID="+session+"\x00") || !strings.Contains(environ, "DISPATCH_TOKEN_FILE="+f.host.TokenFile+"\x00") {
		t.Fatalf("the read did not run as the session with its token file: %q", environ)
	}
	for seq, argv := range [][]string{
		{"comment", "--issue", "LEGION-9", "--body", "from a message"},
		{"resolve-comment", "c-1"},
		{"related", "--project", "LEGION", "--title", "x"},
	} {
		f.clear()
		got := answer.Run(context.Background(), Call{Seq: seq + 2, N: seq + 2, Args: args(argv...)})
		if got.Ran || f.ran() || !strings.Contains(got.Output, "none of the commands this tool runs now") {
			t.Errorf("%q in a read-only answer: %+v, ran=%t; want a refusal before it runs", argv, got, f.ran())
		}
		if row, ok := f.calls.row(seq + 2); !ok || !row.RefusedBeforeRun() {
			t.Errorf("%q in a read-only answer was not recorded as refused before it ran: %+v", argv, row)
		}
	}
}
