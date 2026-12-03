//go:build twobuild

// What a build before the delete of a file does with a file this build deleted, while a release
// rolls (cmd/dispatch/README.md, "Two builds at once"). Both builds store their uploads in one
// bucket, a fake S3 bucket each process is started with (servedFileStore), so the rows run the
// bucket's path: an upload's bytes are in the bucket alone and its version row names their hash,
// which the delete clears. A build before the delete reads no version's mark, and the delete keeps
// every row:
//
//   - It cannot serve a byte of a deleted version: the row holds no bytes and no hash, so its read
//     of the version answers an error, while the object is still in the bucket (this build's
//     removal pass deletes nothing while that build is in the fleet).
//   - Its upload under a deleted file's name is the file's next version, and this build then reads
//     the file live, with that version's bytes in the bucket and its deleted versions 410.
//   - It takes no part in the order of an upload and a removal pass on one hash, so this build's
//     pass deletes no object while that build's process is in the fleet (its registry row reads
//     file_removal 0), and deletes it once that process has left.
//
// Beside this tree built as the previous build (dispatch-two-builds-same), the previous build reads
// the marks: it answers a deleted version 410 ARTIFACT_DELETED, and registers file_removal 1, so
// the pass's gate has no earlier build to wait for and that row skips.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two versions of the file each row uploads through this build, and the bytes the previous
// build uploads under its name once it is deleted. Each is its own hash, so the bucket holds one
// object for each.
var (
	firstFileVersion  = []byte("The first version, which the delete takes.\n")
	secondFileVersion = []byte("The second version, which a version's delete leaves.\n")
	thirdFileVersion  = []byte("The version the previous build uploads under the deleted name.\n")
)

// TestTwoBuildsServeNoByteOfADeletedVersion: this build deletes version 1 of a file of two
// versions, then the whole file, and the previous build's reads of each deleted version, by id and
// by slug, answer no byte of it, while its read of the live version 2 serves it until the whole
// delete. The object of each deleted version is still in the bucket meanwhile, which the row
// asserts, so what keeps the bytes from the previous build is the row's cleared hash and not a
// removed object.
func TestTwoBuildsServeNoByteOfADeletedVersion(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (filestest.ServeS3).
	builds := newTwoBuilds(t)
	bucket, env := servedFileStore(t)
	builds.startPrevious(t, env)
	builds.startCurrent(t, env)
	previous, current := builds.previous(), builds.current()
	issue := fileIssue(t, current, "FDB", "A file whose versions this build deletes")
	id, slug, _ := uploadTwoBuildFile(t, current, issue, "report.txt", firstFileVersion)
	uploadTwoBuildFile(t, current, issue, "report.txt", secondFileVersion)
	byVersion := func(number string) []string {
		return []string{
			"/api/v1/artifacts/" + id + "/versions/" + number,
			"/api/v1/issues/" + issue + "/artifacts/" + slug + "/versions/" + number,
		}
	}

	current.call(t, http.MethodDelete, "/api/v1/artifacts/"+id+"/versions/1", "", http.StatusNoContent)
	requireObjectHeld(t, bucket, firstFileVersion, "after this build's delete of version 1")
	for _, path := range byVersion("1") {
		requireNoByte(t, builds, previous, path, firstFileVersion)
	}
	for _, path := range byVersion("2") {
		requireServes(t, builds, previous, path, secondFileVersion)
	}

	current.call(t, http.MethodDelete, "/api/v1/artifacts/"+id, "", http.StatusNoContent)
	requireObjectHeld(t, bucket, secondFileVersion, "after this build's delete of the whole file")
	for _, path := range append(byVersion("1"), byVersion("2")...) {
		requireNoByte(t, builds, previous, path, firstFileVersion, secondFileVersion)
	}
}

// TestTwoBuildsAnEarlierBuildsUploadMakesADeletedFileLive: this build deletes a file of two
// versions whole, and the previous build uploads under its name. The upload is version 3 of the
// same file, its bytes in the bucket, and this build then reads the file live, lists it, serves
// version 3 and answers versions 1 and 2 410 ARTIFACT_DELETED.
func TestTwoBuildsAnEarlierBuildsUploadMakesADeletedFileLive(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (filestest.ServeS3).
	builds := newTwoBuilds(t)
	bucket, env := servedFileStore(t)
	builds.startPrevious(t, env)
	builds.startCurrent(t, env)
	previous, current := builds.previous(), builds.current()
	issue := fileIssue(t, current, "FDU", "A deleted file the previous build uploads again")
	id, _, _ := uploadTwoBuildFile(t, current, issue, "report.txt", firstFileVersion)
	uploadTwoBuildFile(t, current, issue, "report.txt", secondFileVersion)
	current.call(t, http.MethodDelete, "/api/v1/artifacts/"+id, "", http.StatusNoContent)

	again, _, version := uploadTwoBuildFile(t, previous, issue, "report.txt", thirdFileVersion)
	if again != id || version != 3 {
		t.Fatalf("the %s stored its upload under report.txt as version %d of %s, want version 3 of the deleted file %s",
			builds.previousName(), version, again, id)
	}
	requireObjectHeld(t, bucket, thirdFileVersion, "after the "+builds.previousName()+"'s upload")

	var read struct {
		DeletedAt *time.Time `json:"deleted_at"`
		Versions  []struct {
			Number    int        `json:"number"`
			DeletedAt *time.Time `json:"deleted_at"`
		} `json:"versions"`
	}
	getJSON(t, current, "/api/v1/artifacts/"+id, &read)
	if read.DeletedAt != nil {
		t.Errorf("this build reads report.txt deleted at %s after the %s's upload, want it live", read.DeletedAt, builds.previousName())
	}
	deleted := map[int]bool{}
	for _, v := range read.Versions {
		deleted[v.Number] = v.DeletedAt != nil
	}
	if want := map[int]bool{1: true, 2: true, 3: false}; !maps.Equal(deleted, want) {
		t.Errorf("this build reads the versions of report.txt deleted as %v, want %v", deleted, want)
	}
	var listed []struct {
		ID string `json:"id"`
	}
	getJSON(t, current, "/api/v1/issues/"+issue+"/artifacts", &listed)
	found := false
	for _, artifact := range listed {
		found = found || artifact.ID == id
	}
	if !found {
		t.Errorf("this build's list of %s leaves out report.txt, which the %s's upload made live", issue, builds.previousName())
	}
	requireServes(t, builds, current, "/api/v1/artifacts/"+id+"/versions/3", thirdFileVersion)
	for _, number := range []string{"1", "2"} {
		path := "/api/v1/artifacts/" + id + "/versions/" + number
		if answer := current.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)); answer.status != http.StatusGone || answer.code() != "ARTIFACT_DELETED" {
			t.Errorf("this build answers %s after the %s's upload with %s, want 410 ARTIFACT_DELETED", path, builds.previousName(), answer)
		}
	}
}

// removalGateWait is how long TestTwoBuildsTheRemovalPassWaitsForTheEarlierBuild reads the bucket
// still holding the object of a deleted file while the previous build is in the fleet. The pass
// runs on the wake of the delete's commit, within moments of it
// (TestADeletedFilesObjectLeavesTheBucketOfARunningProcess holds that wake), so a pass that did not
// wait for the previous build would have deleted the object long before this.
const removalGateWait = 5 * time.Second

// TestTwoBuildsTheRemovalPassWaitsForTheEarlierBuild: while a process of the previous build is in
// the fleet, its registry row at file_removal 0, this build's removal pass deletes no object: this
// build deletes a file, and the bucket still holds its object, and the removal is still owed,
// removalGateWait after the delete's commit woke the pass. Once the previous build has stopped,
// which deregisters its process, the next pass removes it: this build deletes a second file, whose
// commit wakes the pass, and both objects leave the bucket. Beside this tree built as the previous
// build, which registers file_removal 1 and so leaves the gate nothing to wait for, the row skips.
func TestTwoBuildsTheRemovalPassWaitsForTheEarlierBuild(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (filestest.ServeS3).
	builds := newTwoBuilds(t)
	bucket, env := servedFileStore(t)
	builds.startPrevious(t, env)
	if removal := previousFileRemoval(t, builds); removal != 0 {
		t.Skipf("the %s registers file_removal %d: it takes part in the order of an upload and a removal pass, as this build does, so the pass has no earlier build to wait for",
			builds.previousName(), removal)
	}
	builds.startCurrent(t, env)
	previous, current := builds.previous(), builds.current()
	issue := fileIssue(t, current, "FDG", "Files whose objects wait for the previous build")
	first, _, _ := uploadTwoBuildFile(t, current, issue, "first.txt", firstFileVersion)
	second, _, _ := uploadTwoBuildFile(t, current, issue, "second.txt", secondFileVersion)

	current.call(t, http.MethodDelete, "/api/v1/artifacts/"+first, "", http.StatusNoContent)
	testwait.Pause(removalGateWait)
	requireObjectHeld(t, bucket, firstFileVersion, removalGateWait.String()+" after this build's delete, with the "+builds.previousName()+" in the fleet")
	if removed := removalMade(t, builds, firstFileVersion); removed {
		t.Fatalf("the removal of first.txt's object is marked made with the %s in the fleet", builds.previousName())
	}

	stop(t, previous)
	current.call(t, http.MethodDelete, "/api/v1/artifacts/"+second, "", http.StatusNoContent)
	for _, content := range [][]byte{firstFileVersion, secondFileVersion} {
		key := files.Key(files.SHA256(content))
		testwait.Until(t, "the object "+key+" to leave the bucket once the "+builds.previousName()+" has left (whether the bucket holds it, and this build's output)", func() (withOutput[bool], bool) {
			_, _, held := bucket.Object(key)
			return readWith(held, current.Output), !held
		})
		// The pass deletes the object, then marks the removal made and commits (P2, then P3), so
		// the mark comes a moment after the object has gone.
		testwait.Until(t, "the pass to mark the removal of "+key+" made (whether it is, and this build's output)", func() (withOutput[bool], bool) {
			made := removalMade(t, builds, content)
			return readWith(made, current.Output), made
		})
	}
}

// fileIssue creates a project of its own, prefix and six random characters, through p, and an
// issue in it titled title, and answers the issue's key.
func fileIssue(t *testing.T, p *dispatchProcess, prefix, title string) string {
	t.Helper()
	project := uniqueProjectKey(t, prefix)
	p.createProject(t, project, title)
	issue, _ := createDocument(t, p, project, title, "The spec.\n")
	return issue
}

// uploadTwoBuildFile uploads content as the text file name of issue through p, as the test's
// login, in the multipart form the dashboard's file picker posts: a new file, or the next version
// of the file the name finds. It answers the file's id, its slug and the number of the version the
// upload wrote.
func uploadTwoBuildFile(t *testing.T, p *dispatchProcess, issue, name string, content []byte) (id, slug string, version int) {
	t.Helper()
	body, contentType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, "text/plain", content)
	if err != nil {
		t.Fatal(err)
	}
	header := asUser(dispatchTestLogin)
	header.Set("Content-Type", contentType)
	answer := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body.String(), header)
	var uploaded struct {
		Artifact struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &uploaded) != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("upload %s to %s through %s: %s\n%s", name, issue, p.url(""), answer, p.Output)
	}
	return uploaded.Artifact.ID, uploaded.Artifact.Slug, uploaded.Version.Number
}

// requireObjectHeld fails the test unless the bucket holds content under its key, when.
func requireObjectHeld(t *testing.T, bucket *filestest.S3, content []byte, when string) {
	t.Helper()
	if _, stored, held := bucket.Object(files.Key(files.SHA256(content))); !held || !bytes.Equal(stored, content) {
		t.Fatalf("%s the bucket holds %d bytes under %s (held %t), want the %d bytes of %q",
			when, len(stored), files.Key(files.SHA256(content)), held, len(content), content)
	}
}

// requireNoByte fails the test where p answers GET path 200, or with a body that holds any of
// deleted, the bytes of the deleted versions.
func requireNoByte(t *testing.T, builds *twoBuilds, p *dispatchProcess, path string, deleted ...[]byte) {
	t.Helper()
	answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
	served := answer.status == http.StatusOK
	for _, content := range deleted {
		served = served || bytes.Contains(answer.body, bytes.TrimSpace(content))
	}
	if served {
		t.Errorf("the %s answers GET %s of a deleted version with %s, want no byte of it", builds.buildName(p), path, answer)
	}
}

// requireServes fails the test unless p answers GET path 200 with content.
func requireServes(t *testing.T, builds *twoBuilds, p *dispatchProcess, path string, content []byte) {
	t.Helper()
	if answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin)); answer.status != http.StatusOK || !bytes.Equal(answer.body, content) {
		t.Errorf("the %s answers GET %s with %s, want 200 with %q", builds.buildName(p), path, answer, content)
	}
}

// previousFileRemoval waits for the registry row of the previous build's process and answers the
// file_removal it registered: 0, the column's default, for a build before the delete of a file,
// which writes no such column, and 1 for a build of it.
func previousFileRemoval(t *testing.T, builds *twoBuilds) int {
	t.Helper()
	var removal int
	testwait.Until(t, "the "+builds.previousName()+"'s registry row (its file_removal, and its output)", func() (withOutput[int], bool) {
		err := builds.database.Pool.QueryRow(context.Background(),
			`select file_removal from server_processes where commit = $1`, builds.build.commit).Scan(&removal)
		return readWith(removal, builds.previous().Output), err == nil
	})
	return removal
}

// removalMade answers whether the removal of content's object is marked made
// (artifact_object_removals.removed_at).
func removalMade(t *testing.T, builds *twoBuilds, content []byte) bool {
	t.Helper()
	var made bool
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select coalesce((select removed_at is not null from artifact_object_removals where sha256 = $1), false)`,
		files.SHA256(content)).Scan(&made); err != nil {
		t.Fatalf("read the removal of %s: %v", files.SHA256(content), err)
	}
	return made
}
