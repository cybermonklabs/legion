package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A process with no file store runs no removal pass: fileRemovalLoop answers no loop for it, with
// no wake and no pass. For a process with a store it answers the loop main runs: one that takes no
// lease and keeps no least gap between passes, woken on the process's shared listener by the
// notification of an owed removal (files.RemovalsOwedChannel), whose pass is the removal pass on
// that store behind the fleet gate. So its pass deletes nothing while a process of an earlier
// build is in the fleet, deletes the object of an owed hash no version holds once that process is
// gone, and asks for the next pass files.RemovalPeriod on.
func TestFileRemovalLoopRunsOnlyWithAFileStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	if loop, runs := fileRemovalLoop(&pglisten.Hub{Dial: database.Pool.Listener}, database.Pool, nil); runs || loop.Pass != nil || loop.Wake != nil {
		t.Fatalf("a process with no file store got the removal loop %+v (runs %t), want none: it runs no pass", loop, runs)
	}

	bucket := filestest.NewMemory()
	hub := &pglisten.Hub{Owner: "file removal test", Dial: database.Pool.Listener}
	loop, runs := fileRemovalLoop(hub, database.Pool, bucket)
	if !runs || loop.Pass == nil || loop.Wake == nil {
		t.Fatalf("a process with a file store got the removal loop %+v (runs %t), want one with its wake and its pass", loop, runs)
	}
	if loop.Lease != "" || loop.MinGap != 0 {
		t.Fatalf("the removal loop takes the lease %q and keeps passes %s apart, want no lease and no gap: a pass follows each delete's commit",
			loop.Lease, loop.MinGap)
	}

	// The loop's wake is the hub's on the channel an owed removal announces itself on: the hub
	// signals it once its LISTEN stands, and again for the notification of a removal owed.
	hubCtx, stopHub := context.WithCancel(ctx)
	hubStopped := make(chan struct{})
	go func() {
		defer close(hubStopped)
		hub.Run(hubCtx)
	}()
	t.Cleanup(func() {
		stopHub()
		testwait.Receive(t, "the listener hub to stop", hubStopped)
	})
	testwait.Receive(t, "the hub's signal after its LISTEN", loop.Wake)
	body := []byte("An object no version holds.\n")
	sha := files.SHA256(body)
	if err := bucket.Put(ctx, sha, "text/plain", body); err != nil {
		t.Fatalf("put the object: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_object_removals (sha256) values ($1)`, sha); err != nil {
		t.Fatalf("owe the removal of the object: %v", err)
	}
	testwait.Receive(t, "the wake of the owed removal's notification", loop.Wake)

	// The fleet gate: a live process of a build before the removal, whose row names no
	// file_removal.
	var earlier string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, signing_keys) values (gen_random_uuid(), 'earlier0commit', '{fingerprint}')
		returning instance::text`).Scan(&earlier); err != nil {
		t.Fatalf("add a server process of an earlier build: %v", err)
	}
	removed := func() bool {
		t.Helper()
		object, err := bucket.Get(ctx, sha)
		if errors.Is(err, files.ErrNotFound) {
			return true
		}
		if err != nil {
			t.Fatalf("open the object: %v", err)
		}
		_ = object.Body.Close()
		return false
	}
	loop.Pass(ctx)
	if removed() {
		t.Fatal("the loop's pass deleted the object while a process of an earlier build was in the fleet, want the fleet gate to hold it")
	}

	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance::text = $1`, earlier); err != nil {
		t.Fatalf("take the earlier build's process out of the fleet: %v", err)
	}
	before := time.Now()
	next := loop.Pass(ctx)
	after := time.Now()
	if !removed() {
		t.Fatal("the loop's pass left the object of an owed hash no version holds, in the store it was built with")
	}
	if next.Before(before.Add(files.RemovalPeriod)) || next.After(after.Add(files.RemovalPeriod)) {
		t.Fatalf("the pass asks for the next one at %s, want %s after it ran, between %s and %s",
			next.Format(time.RFC3339Nano), files.RemovalPeriod, before.Add(files.RemovalPeriod).Format(time.RFC3339Nano), after.Add(files.RemovalPeriod).Format(time.RFC3339Nano))
	}
}

// A Dispatch process started with a file store (DISPATCH_FILE_STORE_BUCKET) runs the removal
// pass: a file uploaded through its API has its object in the bucket, and once the file is deleted
// through its API the object leaves the bucket and the removal is marked made. Nothing but that
// process's own loop runs a pass here, and the pass that removed the object is the one the commit
// of the delete woke: the loop's timer comes 5 minutes after its pass at the process's start
// (files.RemovalPeriod), and the removal is made within half of that of being owed.
func TestADeletedFilesObjectLeavesTheBucketOfARunningProcess(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (filestest.ServeS3).
	database := storetest.Open(t)
	fake, env := servedFileStore(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: env})
	process.waitHealthy(t)
	issue, _ := process.createIssue(t)

	content := []byte("Bytes the pass of a running process removes.\n")
	sha := files.SHA256(content)
	body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "report.txt"}, "report.txt", "text/plain", content)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, process.url("/api/v1/issues/"+issue+"/artifacts"), body)
	if err != nil {
		t.Fatalf("build the upload: %v", err)
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("upload the file: %v\n%s", err, process.Output)
	}
	answer, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err != nil || response.StatusCode != http.StatusCreated || json.Unmarshal(answer, &uploaded) != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("upload the file: status %d, %v: %s\n%s", response.StatusCode, err, answer, process.Output)
	}
	if _, stored, held := fake.Object(files.Key(sha)); !held || !bytes.Equal(stored, content) {
		t.Fatalf("the bucket holds %d bytes of the upload under %s (held %t), want the file", len(stored), files.Key(sha), held)
	}

	process.call(t, http.MethodDelete, "/api/v1/artifacts/"+uploaded.Artifact.ID, "", http.StatusNoContent)
	testwait.Until(t, "the object of the deleted file to leave the bucket (whether the bucket holds it, and the process's output)", func() (withOutput[bool], bool) {
		_, _, held := fake.Object(files.Key(sha))
		return readWith(held, process.Output), !held
	})
	testwait.Until(t, "the process's pass to mark the removal made (whether it is, and the process's output)", func() (withOutput[bool], bool) {
		var removed bool
		if err := database.Pool.QueryRow(context.Background(),
			`select removed_at is not null from artifact_object_removals where sha256 = $1`, sha).Scan(&removed); err != nil {
			t.Fatalf("read the removal of %s: %v", sha, err)
		}
		return readWith(removed, process.Output), removed
	})
	var waited float64
	if err := database.Pool.QueryRow(context.Background(),
		`select extract(epoch from removed_at - owed_at)::float8 from artifact_object_removals where sha256 = $1`, sha).Scan(&waited); err != nil {
		t.Fatalf("read how long the removal of %s was owed: %v", sha, err)
	}
	if owed := time.Duration(waited * float64(time.Second)); owed >= files.RemovalPeriod/2 {
		t.Fatalf("the removal was made %s after it was owed, want it made by the pass the delete's commit woke, not by the loop's timer %s after its last pass",
			owed, files.RemovalPeriod)
	}
}

// servedFileStore serves a fake S3 bucket for the test (filestest.ServeS3, which sets the AWS SDK's
// environment variables for the whole test process, so its caller is not parallel) and answers it
// with the environment a Dispatch process is started with to store its uploads there: the bucket's
// name and what ServeS3 pointed this process's AWS SDK at the bucket with. Every process started
// with that environment, of this tree or of an earlier build, shares the one bucket.
func servedFileStore(t *testing.T) (*filestest.S3, map[string]string) {
	t.Helper()
	const bucket = "example-files-bucket"
	fake := filestest.ServeS3(t, bucket)
	env := map[string]string{"DISPATCH_FILE_STORE_BUCKET": bucket}
	for _, name := range []string{
		"AWS_ENDPOINT_URL_S3", "AWS_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
		"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_EC2_METADATA_DISABLED",
	} {
		env[name] = os.Getenv(name)
	}
	return fake, env
}
