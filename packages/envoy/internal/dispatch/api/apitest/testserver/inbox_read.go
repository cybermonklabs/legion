//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func SeedInboxRead(t *testing.T) apitest.InboxReadSeed {
	t.Helper()
	return SeedInboxReadOn(t, TestServerOptions{})
}

func SeedHeldInboxRead(t *testing.T) apitest.InboxReadSeed {
	t.Helper()
	return SeedInboxReadOn(t, TestServerOptions{InboxStatementBound: apitest.PastTheRun})
}

func SeedInboxMute(t *testing.T) apitest.InboxReadSeed {
	t.Helper()
	return SeedInboxReadOn(t, TestServerOptions{InboxMuteEnabled: true})
}

func SeedInboxReadOn(t *testing.T, options TestServerOptions) apitest.InboxReadSeed {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	options.EnvoyURL = listener.URL
	handler, database, _ := NewTestServer(t, options)
	seed := apitest.InboxReadSeed{Handler: handler, Database: database}

	first := apitest.CreateInteractionIssue(t, handler, "TEST", "Mark all", "A spec")
	apitest.SetIssuePriority(t, handler, first.Key, 0)
	seed.FirstIssue = first.Key
	seed.First = apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+first.Key+"/comments", "Ready to ship?")
	second := apitest.CreateAnswerListIssue(t, handler, "Second")
	apitest.SetIssuePriority(t, handler, second.Key, 1)
	seed.SecondIssue = second.Key
	seed.Second = apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+second.Key+"/comments", "Who reviews this?")
	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Elsewhere", "A spec")
	seed.OtherIssue = other.Key
	seed.Other = apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+other.Key+"/comments", "Is the runbook current?")
	document := CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n\nStep one.\n")
	seed.Document = apitest.SeedUnreadThread(t, handler, "/api/v1/artifacts/"+document.ID+"/comments", "Does step one still hold?")

	agentRoot, agentReply := apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	seed.Agent, seed.AgentReply = agentRoot.ID, agentReply.ID

	seed.Cutoff = DatabaseNow(t, database.Pool)
	return seed
}
