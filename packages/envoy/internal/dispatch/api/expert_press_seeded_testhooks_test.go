//go:build testhooks

package api

import (
	"fmt"
	"os"
	"testing"
)

// TestExpertPressRoutesOnSeededCorpus writes to a fresh, private clone of the
// expert-press seed. It does not use the API suite's scratch database or migrate
// or reset anything. Run it once per clone, with PostgreSQL timings captured separately.
func TestExpertPressRoutesOnSeededCorpus(t *testing.T) {
	// Not parallel: concurrent tests can skew request and PostgreSQL timings by competing for CPU and I/O.
	dsn, optedIn := os.LookupEnv(expertPressDatabaseEnv)
	if !optedIn {
		t.Skipf("set %s to opt in on a disposable expert-press clone", expertPressDatabaseEnv)
	}
	scale := os.Getenv(expertPressScaleEnv)
	database := openExpertPressClone(t, dsn, scale)
	issues, asks, sessionID := expertPressSeedSubjects(t, database, scale)

	var responseDir string
	if root := os.Getenv(expertPressResponses); root != "" {
		var err error
		responseDir, err = os.MkdirTemp(root, "expert-press-")
		if err != nil {
			t.Fatalf("make raw response directory: %v", err)
		}
	}
	rig := newExpertPressRig(t, database, fmt.Sprintf(
		`[{"session_id":%q,"title":"seeded expert trace subject","capabilities":["aside","btw","steer"]}]`, sessionID))
	rig.responseDir = responseDir

	var writes []expertPressCase
	// Take both sets of reads before either set of writes can change an ask or its list.
	for i, label := range []string{"typical", "busy"} {
		issue, ask := issues[i], asks[i]
		t.Logf("subject=%s comment_issue=%s comment_rows=%d ask_issue=%s ask_id=%s ask_reply_rows=%d",
			label, issue.id, issue.rows, ask.issueKey, ask.id, ask.rows)
		reads, subjectWrites := expertPressCases(issue.id, ask.id, ask.option)
		for _, tc := range reads {
			tc.name = label + "-" + tc.name
			if !t.Run(tc.name, func(t *testing.T) {
				assertExpertPressRead(t, tc, rig.request(t, tc), issue, ask)
			}) {
				return
			}
		}
		for _, tc := range subjectWrites {
			tc.name = label + "-" + tc.name
			writes = append(writes, tc)
		}
	}
	for _, tc := range writes {
		t.Run(tc.name, func(t *testing.T) { rig.request(t, tc) })
	}
	t.Run(expertPressSendName, func(t *testing.T) { rig.send(t, sessionID) })
}
