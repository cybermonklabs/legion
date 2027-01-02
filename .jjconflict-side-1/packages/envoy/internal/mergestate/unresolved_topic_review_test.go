package mergestate

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestReviewUnresolvableTopicWaitsUnresolvedWaitBeforeItsNextResolution: a topic whose owner the
// App is not installed on cannot resolve until someone installs the App, so the reader asks GitHub
// for the App's installations once per UnresolvedWait for it, not once per LadderWait.
func TestReviewUnresolvableTopicWaitsUnresolvedWaitBeforeItsNextResolution(t *testing.T) {
	subject := PullRequest{Owner: "elsewhere", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	catalog := &mergeCatalog{}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &namespaceGitHub{}, Installation: byOwner, Now: listener.Now,
		NewResolver: func() RepositoryResolver { return NewRepositoryResolver(catalog) }}
	start := now
	for now.Before(start.Add(UnresolvedWait)) {
		if now.Sub(start)%ScanInterval == 0 {
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
		resolveThenPass(context.Background(), reader)
		now = now.Add(PassInterval)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if catalog.installationLists != 1 {
		t.Fatalf("listed the installations %d times in %s for a topic no installation covers, want 1", catalog.installationLists, UnresolvedWait)
	}
	resolveThenPass(context.Background(), reader)
	if catalog.installationLists != 2 {
		t.Fatalf("listed the installations %d times once %s passed, want 2", catalog.installationLists, UnresolvedWait)
	}
	if record, _ := readRecord(t, bucket, subject); record.Resolved {
		t.Fatal("a topic no installation covers was marked resolved")
	}
}

// TestReviewNewSessionEndsAnUnresolvedTopicsWait: a session that subscribes to a topic waiting
// UnresolvedWait gets its own discovery at the next pass, and the topic then waits again.
func TestReviewNewSessionEndsAnUnresolvedTopicsWait(t *testing.T) {
	subject := PullRequest{Owner: "elsewhere", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject, session: "s1"}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	catalog := &mergeCatalog{}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &namespaceGitHub{}, Installation: byOwner, Now: listener.Now,
		NewResolver: func() RepositoryResolver { return NewRepositoryResolver(catalog) }}
	resolveThenPass(context.Background(), reader)
	if catalog.installationLists != 1 {
		t.Fatalf("the first discovery listed the installations %d times, want 1", catalog.installationLists)
	}
	now = now.Add(PassInterval)
	listener.Subscribers = namespaceSubscribers{subject: subject, session: "s2"}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	resolveThenPass(context.Background(), reader)
	if catalog.installationLists != 2 {
		t.Fatalf("a new session's discovery listed the installations %d times in all, want 2: the wait held it back", catalog.installationLists)
	}
	for start := now; now.Before(start.Add(UnresolvedWait)); now = now.Add(PassInterval) {
		if now.Sub(start)%ScanInterval == 0 {
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
		resolveThenPass(context.Background(), reader)
	}
	if catalog.installationLists != 2 {
		t.Fatalf("listed the installations %d times in all within %s of the new session's discovery, want 2", catalog.installationLists, UnresolvedWait)
	}
}

// TestReviewFailedTopicListingRetriesAfterLadderWait: a resolution that fails for any other cause,
// such as an installations listing GitHub did not answer, is retried after LadderWait.
func TestReviewFailedTopicListingRetriesAfterLadderWait(t *testing.T) {
	subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	catalog := &mergeCatalog{err: errors.New("injected listing failure")}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &namespaceGitHub{}, Installation: byOwner, Now: listener.Now,
		NewResolver: func() RepositoryResolver { return NewRepositoryResolver(catalog) }}
	resolveThenPass(context.Background(), reader)
	record, _ := readRecord(t, bucket, subject)
	if record.Due(now.Add(LadderWait-time.Second)) || !record.Due(now.Add(LadderWait)) {
		t.Fatalf("a failed listing is retried at %d, want %s after %s", record.NextReadAt, LadderWait, now)
	}
}
