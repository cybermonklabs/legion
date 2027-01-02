//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
)

type callerCodeChange struct{ was, is string }

var callerCodeChanges = map[callerCodeChange]bool{}

func callerReplyMovesTo(was, is callerfixture.CallerReply, named map[callerCodeChange]bool) bool {
	if was == is {
		return true
	}
	if was.Status < http.StatusBadRequest || is.Status < http.StatusBadRequest || !named[callerCodeChange{was.Code, is.Code}] {
		return false
	}
	is.Status, is.Code = was.Status, was.Code
	return was == is
}

func changedCaseAnswers(want map[callerRow]callerAnswer, mounts []callerfixture.CallerMount, named map[callerCodeChange]bool) []string {
	var changed []string
	for _, mount := range mounts {
		if mount.At == nil {
			continue
		}
		entry := mount
		entry.At = nil
		for _, server := range callerServers {
			for _, kind := range callerfixture.CapturedCallers() {
				was, stood := want[callerMountAnswer(entry, server, kind.Id).row()]
				is, stands := want[callerMountAnswer(mount, server, kind.Id).row()]
				if was.CacheControl == "" {
					was.CacheControl = is.CacheControl
				}
				if stood && stands && !callerReplyMovesTo(was.Reply(), is.Reply(), named) {
					changed = append(changed, fmt.Sprintf("%s is answered %s, and at its entry's own address, %s, %s: "+
						"a case answers as its entry does, but for a code that callerCodeChanges renames", is.where(), is.Reply(), entry.Name(), was.Reply()))
				}
			}
		}
	}
	return changed
}

// A caller whom an address refused is refused by its case too, with the same answer but for a code
// that the list renames, and nobody else is. The older rows name no Cache-Control, and callerRun.Take
// judges that header for both.
func TestACaseAnswersAsItsEntryButForTheNamedCodes(t *testing.T) {
	t.Parallel()
	mounts := callerHoldMounts(t, &core.Server{})
	at := slices.IndexFunc(mounts, func(mount callerfixture.CallerMount) bool { return mount.At.Entry.Name == "claim" })
	entry := mounts[at]
	entry.At = nil
	named := map[callerCodeChange]bool{{"INVALID_QUERY", "INVALID_INPUT"}: true, {"CLOSE_REVISION_STALE", "PRECONDITION_FAILED"}: true}
	for _, row := range []struct {
		name    string
		was, is callerfixture.CallerReply
		moves   bool
	}{
		{"the same answer", callerfixture.CallerReply{Status: 200, NamesKey: true}, callerfixture.CallerReply{Status: 200, NamesKey: true}, true},
		{"a named pair", callerfixture.CallerReply{Status: 400, Code: "INVALID_QUERY"}, callerfixture.CallerReply{Status: 400, Code: "INVALID_INPUT"}, true},
		{"a named pair with a status of its own", callerfixture.CallerReply{Status: 409, Code: "CLOSE_REVISION_STALE"}, callerfixture.CallerReply{Status: 412, Code: "PRECONDITION_FAILED"}, true},
		{"an unnamed pair", callerfixture.CallerReply{Status: 403, Code: "ACCEPT_FORBIDDEN"}, callerfixture.CallerReply{Status: 403, Code: "ACTOR_SESSION_MISMATCH"}, false},
		{"a named pair the other way round", callerfixture.CallerReply{Status: 400, Code: "INVALID_INPUT"}, callerfixture.CallerReply{Status: 400, Code: "INVALID_QUERY"}, false},
		{"a named pair and one thing more", callerfixture.CallerReply{Status: 400, Code: "INVALID_QUERY", NamesKey: true}, callerfixture.CallerReply{Status: 400, Code: "INVALID_INPUT"}, false},
		{"the code of a pair and another status alone", callerfixture.CallerReply{Status: 400, Code: "INVALID_QUERY"}, callerfixture.CallerReply{Status: 422, Code: "INVALID_QUERY"}, false},
		{"an older row that names no Cache-Control", callerfixture.CallerReply{Status: 200}, callerfixture.CallerReply{Status: 200, CacheControl: "private, no-cache"}, true},
		{"a case that names no Cache-Control", callerfixture.CallerReply{Status: 200, CacheControl: "private, no-cache"}, callerfixture.CallerReply{Status: 200}, false},
		{"another Cache-Control", callerfixture.CallerReply{Status: 200, CacheControl: "private, no-store"}, callerfixture.CallerReply{Status: 200, CacheControl: "private, no-cache"}, false},
		{"a caller who was refused and is let in", callerfixture.CallerReply{Status: 403, Code: "RESTRICTED_MEMBER"}, callerfixture.CallerReply{Status: 200}, false},
		{"a caller who was let in and is refused", callerfixture.CallerReply{Status: 200}, callerfixture.CallerReply{Status: 403, Code: "RESTRICTED_MEMBER"}, false},
	} {
		want := map[callerRow]callerAnswer{}
		for _, held := range []struct {
			mount callerfixture.CallerMount
			reply callerfixture.CallerReply
		}{{entry, row.was}, {mounts[at], row.is}} {
			answer := callerMountAnswer(held.mount, callerServers[0], "restricted")
			answer.Status, answer.Code, answer.NamesKey, answer.CacheControl = held.reply.Status, held.reply.Code, held.reply.NamesKey, held.reply.CacheControl
			want[answer.row()] = answer
		}
		changed := changedCaseAnswers(want, mounts, named)
		if row.moves && len(changed) > 0 {
			t.Errorf("%s is refused: %q", row.name, changed)
		}
		if !row.moves && (len(changed) != 1 || !strings.HasPrefix(changed[0], "DELETE /api/v2/made-up-holds (claim) as restricted, ")) {
			t.Errorf("%s is refused with %q, want the case and the caller named", row.name, changed)
		}
		if unnamed := changedCaseAnswers(want, mounts, nil); (row.was.Code != row.is.Code || !row.moves) && len(unnamed) != 1 {
			t.Errorf("%s passes with no pair named: %q", row.name, unnamed)
		}
		maps.DeleteFunc(want, func(held callerRow, _ callerAnswer) bool { return held.caseName == "" })
		if alone := changedCaseAnswers(want, mounts, nil); len(alone) > 0 {
			t.Errorf("%s is refused with no answer at the entry's own address to compare it with: %q", row.name, alone)
		}
	}
}
