package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARecordedGitHubReadReachesTheCopyThatHealthzAnswersFrom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	attempts := store.NewGitHubReadAttempts(database.Pool)
	wake := hubtest.Wakes(t, database, githubreads.Channel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", wake)
	recorded := &githubreads.Copy{}
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		recorded.Run(running, attempts.All, wake, nil)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the copy's loop to return", stopped)
	})
	testwait.Until(t, "the copy's load at its start", func() (int, bool) {
		rows, loaded := recorded.Rows()
		return len(rows), loaded
	})

	const cause = "GraphQL: status 502"
	if err := attempts.Record(t.Context(), githubreads.CIReconcile, false, cause); err != nil {
		t.Fatalf("record the read: %v", err)
	}
	testwait.Until(t, "the recorded read to reach the copy", func() (githubreads.Recorded, bool) {
		rows, _ := recorded.Rows()
		read := rows[githubreads.CIReconcile]
		return read, !read.Succeeded && read.Cause == cause
	})
}
