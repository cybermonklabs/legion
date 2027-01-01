package repocache

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache/fakegcs"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const testBucket = "example-legion-packs"

const testPrefix = "acme/widgets/objects/pack/"

var testRepo = ghrepo.MustParse("Acme/Widgets")

type bucketMode struct {
	name       string
	production bool
	setup      func(t *testing.T, clock *bucketClock) bucketDouble
}

type bucketDouble struct {
	double      *fakegcs.Server
	running     *fakegcs.Running
	credentials string
	open        func(ctx context.Context, name string) (*bucket, error)
}

var productionMode = bucketMode{name: "production", production: true, setup: func(t *testing.T, clock *bucketClock) bucketDouble {
	double, running := startDouble(t, fakegcs.Options{Now: clock.Now, RequireToken: true})
	t.Setenv(emulatorHostEnv, "")
	t.Setenv("GCE_METADATA_HOST", running.Addr())
	credentials := unreadableCredentials(t)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", credentials)
	at := googleEndpoints{storage: running.URL() + "/storage/v1/", iam: running.URL() + "/"}
	return bucketDouble{double: double, running: running, credentials: credentials, open: func(ctx context.Context, name string) (*bucket, error) {
		return openBucketAt(ctx, name, testRepo, at)
	}}
}}

var emulatorMode = bucketMode{name: "emulator", setup: func(t *testing.T, clock *bucketClock) bucketDouble {
	double, running := startDouble(t, fakegcs.Options{Email: EmulatorEmail, Now: clock.Now})
	t.Setenv(emulatorHostEnv, running.Addr())
	t.Setenv("GCE_METADATA_HOST", running.Addr())
	return bucketDouble{double: double, running: running, open: func(ctx context.Context, name string) (*bucket, error) {
		return openBucket(ctx, name, testRepo)
	}}
}}

type bucketRow struct {
	name string
	run  func(t *testing.T, mode bucketMode)
}

func TestBucketAPIAndWorkloadIdentity(t *testing.T) {
	t.Run("object names are the clone's packs and indexes under the lowercase prefix", testObjectNames)
	common := []bucketRow{
		{"an upload is visible only once put has returned", testUploadVisibleOnceClosed},
		{"an object that holds the file's bytes is taken with no upload", testMatchingObjectReused},
		{"an object that holds other bytes is refused and left as it is", testDifferingObjectRefused},
		{"an upload that another upload beat takes the object only where it holds the same bytes", testCreateConflict},
		{"every request names the repository's lowercase prefix and no other repository's object is touched", testRequestsNameThePrefix},
		{"a delete removes only the generation it names", testDeleteMatchesGeneration},
		{"a signed address is a V4 GET of the object for 900 seconds, and a signer's failure is no address", testSignedDownload},
		{"a cache told no bucket opens none and sends no request", testNoBucketNoRequest},
	}
	for _, tc := range []struct {
		mode bucketMode
		rows []bucketRow
	}{
		{productionMode, []bucketRow{
			{"only the metadata server's identity reaches Storage and IAM, and no credential file is read", testOnlyMetadataIdentity},
		}},
		{emulatorMode, []bucketRow{
			{"emulator mode sends no credential and asks no metadata server", testEmulatorSendsNoCredential},
			{"a STORAGE_EMULATOR_HOST that is not a loopback host:port is refused before any request", testEmulatorHostIsLoopback},
		}},
	} {
		t.Run(tc.mode.name, func(t *testing.T) {
			for _, row := range append(slices.Clone(common), tc.rows...) {
				t.Run(row.name, func(t *testing.T) { row.run(t, tc.mode) })
			}
		})
	}
}

func testObjectNames(t *testing.T) {
	if got := workspace.PackPrefix(testRepo); got != testPrefix {
		t.Fatalf("Acme/Widgets's prefix is %q, not %q", got, testPrefix)
	}
	b := &bucket{name: testBucket, prefix: workspace.PackPrefix(testRepo)}
	sha1Hex, sha256Hex := strings.Repeat("0123456789abcdef", 2)+"01234567", strings.Repeat("abcdef0123456789", 4)
	for _, file := range []string{"pack-" + sha1Hex + ".pack", "pack-" + sha1Hex + ".idx", "pack-" + sha256Hex + ".pack", "pack-" + sha256Hex + ".idx"} {
		path, err := b.clonePath(testPrefix + file)
		if err != nil || path != "objects/pack/"+file {
			t.Errorf("clonePath(%q) = %q, %v; want objects/pack/%s", testPrefix+file, path, err, file)
		}
		name, err := b.objectName("objects/pack/" + file)
		if err != nil || name != testPrefix+file {
			t.Errorf("objectName(objects/pack/%s) = %q, %v; want %q", file, name, err, testPrefix+file)
		}
	}
	for _, name := range []string{
		"acme/gadgets/objects/pack/pack-" + sha1Hex + ".pack",
		"Acme/Widgets/objects/pack/pack-" + sha1Hex + ".pack",
		"acme/widgets-old/objects/pack/pack-" + sha1Hex + ".pack",
		testPrefix + "pack-" + sha1Hex + ".rev",
		testPrefix + "pack-" + sha1Hex + ".bitmap",
		testPrefix + "multi-pack-index",
		testPrefix + "tmp_pack_" + sha1Hex,
		testPrefix + "pack-" + sha1Hex + ".pack.lock",
		testPrefix + "pack-" + strings.ToUpper(sha1Hex) + ".pack",
		testPrefix + "pack-" + sha1Hex[:39] + ".pack",
		testPrefix + "nested/pack-" + sha1Hex + ".pack",
		testPrefix + "../pack-" + sha1Hex + ".pack",
		testPrefix,
		"",
	} {
		if path, err := b.clonePath(name); err == nil {
			t.Errorf("clonePath(%q) = %q, want a refusal", name, path)
		}
	}
	for _, path := range []string{"objects/pack/pack-" + sha1Hex + ".rev", "objects/pack/nested/pack-" + sha1Hex + ".pack", "objects/pack/", "packed-refs", "refs/heads/main", "HEAD", "pack-" + sha1Hex + ".pack"} {
		if name, err := b.objectName(path); err == nil {
			t.Errorf("objectName(%q) = %q, want a refusal", path, name)
		}
	}
}

func testUploadVisibleOnceClosed(t *testing.T, mode bucketMode) {
	rig := openRig(t, mode)
	ctx := testwait.Context(t)
	content := randomContent(t, 300<<10)
	local := writeLocal(t, content)
	name := packObject(content, "pack")
	hold := rig.double.HoldNext(func(bucket, object string) bool { return bucket == testBucket && object == name })
	defer hold.Release()
	done := make(chan error, 1)
	uploaded := false
	go func() {
		var err error
		uploaded, err = rig.bucket.put(ctx, name, local)
		done <- err
	}()
	testwait.Receive(t, "the upload to stop at the double's hold", hold.Reached())
	select {
	case err := <-done:
		t.Fatalf("put returned (%v) while its upload was held, before the object was stored", err)
	default:
	}
	if status, _ := rig.resource(t, name); status != http.StatusNotFound {
		t.Fatalf("a metadata read of %s during its upload answered %d, not 404", name, status)
	}
	if listed := rig.list(t); len(listed) != 0 {
		t.Fatalf("list answered %v during the upload, not nothing", listed)
	}
	hold.Release()
	if err := testwait.Receive(t, "put to return once its upload was released", done); err != nil {
		t.Fatalf("put of %s failed: %v", name, err)
	}
	if !uploaded {
		t.Fatalf("put of %s, which the bucket did not hold, answered that it took an object already there", name)
	}
	status, res := rig.resource(t, name)
	if status != http.StatusOK {
		t.Fatalf("a metadata read of %s after put answered %d", name, status)
	}
	requireHolds(t, res, content)
	if res.Metadata[sha256Metadata] != local.SHA256 {
		t.Fatalf("%s's sha256 metadata is %q, not the file's %s", name, res.Metadata[sha256Metadata], local.SHA256)
	}
	listed := rig.list(t)
	if got, ok := listed[name]; len(listed) != 1 || !ok || strconv.FormatInt(got.Generation, 10) != res.Generation || got.SHA256 != local.SHA256 || got.Size != local.Size || got.CRC32C != local.CRC32C {
		t.Fatalf("list answered %+v, not %s at generation %s with the file's size, CRC32C and SHA-256", listed, name, res.Generation)
	}
}

func testMatchingObjectReused(t *testing.T, mode bucketMode) {
	rig := openRig(t, mode)
	content := randomContent(t, 32<<10)
	local := writeLocal(t, content)
	name := packObject(content, "idx")
	generation := rig.seed(t, name, content, map[string]string{sha256Metadata: local.SHA256})
	uploads := rig.double.Count(fakegcs.RouteUpload).Requests
	uploaded, err := rig.bucket.put(testwait.Context(t), name, local)
	if err != nil {
		t.Fatalf("put of a file whose object is there already failed: %v", err)
	}
	if uploaded {
		t.Fatalf("put of a file whose object is there already answered that it wrote the object")
	}
	if got := rig.double.Count(fakegcs.RouteUpload).Requests; got != uploads {
		t.Fatalf("put sent %d upload requests for an object already there", got-uploads)
	}
	if _, res := rig.resource(t, name); res.Generation != strconv.FormatInt(generation, 10) {
		t.Fatalf("the object is at generation %s after put, not the %d it was put at", res.Generation, generation)
	}
}

func testDifferingObjectRefused(t *testing.T, mode bucketMode) {
	content := randomContent(t, 32<<10)
	other := slices.Clone(content)
	other[len(other)/2] ^= 0xff
	for _, tc := range []struct {
		name     string
		stored   []byte
		metadata map[string]string
		field    string
	}{
		{"other bytes of the same size", other, map[string]string{sha256Metadata: sha256Of(other)}, "CRC32C"},
		{"another size", content[:len(content)-1], map[string]string{sha256Metadata: sha256Of(content[:len(content)-1])}, "size"},
		{"the same bytes with no sha256 metadata", content, nil, "sha256 metadata"},
		{"the same bytes with another sha256 metadata", content, map[string]string{sha256Metadata: sha256Of(other)}, "sha256 metadata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := openRig(t, mode)
			local := writeLocal(t, content)
			name := packObject(content, "pack")
			generation := rig.seed(t, name, tc.stored, tc.metadata)
			uploads, deletes := rig.double.Count(fakegcs.RouteUpload).Requests, rig.double.Count(fakegcs.RouteDelete).Requests
			_, err := rig.bucket.put(testwait.Context(t), name, local)
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "another "+tc.field) {
				t.Fatalf("put over an object holding %s answered %v, not a refusal naming %s and its %s", tc.name, err, name, tc.field)
			}
			if rig.double.Count(fakegcs.RouteUpload).Requests != uploads || rig.double.Count(fakegcs.RouteDelete).Requests != deletes {
				t.Fatalf("put refused an object and still sent an upload or a delete")
			}
			status, res := rig.resource(t, name)
			if status != http.StatusOK || res.Generation != strconv.FormatInt(generation, 10) {
				t.Fatalf("the refused object reads %d at generation %s, not 200 at %d", status, res.Generation, generation)
			}
			requireHolds(t, res, tc.stored)
		})
	}
}

func testCreateConflict(t *testing.T, mode bucketMode) {
	content := randomContent(t, 32<<10)
	other := slices.Clone(content)
	other[0] ^= 0xff
	for _, tc := range []struct {
		name    string
		stored  []byte
		refused bool
	}{
		{"the same bytes", content, false},
		{"other bytes", other, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := openRig(t, mode)
			ctx := testwait.Context(t)
			local := writeLocal(t, content)
			name := packObject(content, "pack")
			hold := rig.double.HoldNext(func(bucket, object string) bool { return bucket == testBucket && object == name })
			defer hold.Release()
			done := make(chan error, 1)
			uploaded := false
			go func() {
				var err error
				uploaded, err = rig.bucket.put(ctx, name, local)
				done <- err
			}()
			testwait.Receive(t, "the upload to stop at the double's hold", hold.Reached())
			generation := rig.seed(t, name, tc.stored, map[string]string{sha256Metadata: sha256Of(tc.stored)})
			gets := rig.double.Count(fakegcs.RouteGet).Requests
			hold.Release()
			err := testwait.Receive(t, "put to return once its upload was released", done)
			switch {
			case tc.refused && (err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "another CRC32C")):
				t.Fatalf("put that lost the create to an object of other bytes answered %v, not a refusal naming %s and its CRC32C", err, name)
			case !tc.refused && err != nil:
				t.Fatalf("put that lost the create to an object of the same bytes failed: %v", err)
			case uploaded:
				t.Fatalf("put that lost the create to another upload answered that it wrote the object")
			}
			if got := rig.double.Count(fakegcs.RouteGet).Requests - gets; got != 1 {
				t.Fatalf("put read the object %d times after its create failed, not once", got)
			}
			status, res := rig.resource(t, name)
			if status != http.StatusOK || res.Generation != strconv.FormatInt(generation, 10) {
				t.Fatalf("the object reads %d at generation %s, not 200 at the %d the other upload wrote", status, res.Generation, generation)
			}
			requireHolds(t, res, tc.stored)
		})
	}
}

func testRequestsNameThePrefix(t *testing.T, mode bucketMode) {
	rig := openRig(t, mode)
	ctx := testwait.Context(t)
	foreignContent := randomContent(t, 4<<10)
	file := strings.TrimPrefix(packObject(foreignContent, "pack"), testPrefix)
	others := map[string]int64{}
	for _, name := range []string{
		"acme/gadgets/objects/pack/" + file,
		"acme/widgets-old/objects/pack/" + file,
		"Acme/Widgets/objects/pack/" + file,
		testPrefix + "notes.txt",
	} {
		others[name] = rig.seed(t, name, foreignContent, map[string]string{sha256Metadata: sha256Of(foreignContent)})
	}
	first := len(rig.double.Requests())

	listed, ignored, err := rig.bucket.list(ctx)
	if err != nil || len(listed) != 0 || !slices.Equal(ignored, []string{testPrefix + "notes.txt"}) {
		t.Fatalf("list answered %v, ignoring %q (%v), not nothing of its own and %snotes.txt ignored", listed, ignored, err, testPrefix)
	}
	content := randomContent(t, 8<<10)
	local := writeLocal(t, content)
	name := packObject(content, "pack")
	if _, err := rig.bucket.put(ctx, name, local); err != nil {
		t.Fatalf("put of %s failed: %v", name, err)
	}
	listed = rig.list(t)
	if _, ok := listed[name]; len(listed) != 1 || !ok {
		t.Fatalf("list answered %v, not %s alone", listed, name)
	}
	if deleted, err := rig.bucket.deleteObject(ctx, listed[name]); err != nil || !deleted {
		t.Fatalf("delete of %s returned deleted=%t, err=%v", name, deleted, err)
	}
	before := len(rig.double.Requests())
	for other, generation := range others {
		if _, err := rig.bucket.put(ctx, other, local); err == nil {
			t.Errorf("put of %s, outside the cache's objects, succeeded", other)
		}
		object := storedObject{Name: other, objectVersion: objectVersion{Generation: generation}}
		if deleted, err := rig.bucket.deleteObject(ctx, object); err == nil || deleted {
			t.Errorf("delete of %s, outside the cache's objects, returned deleted=%t, err=%v", other, deleted, err)
		}
		if address, err := rig.bucket.sign(ctx, other); err == nil || address != "" {
			t.Errorf("sign of %s, outside the cache's objects, answered %q, %v", other, address, err)
		}
	}
	requests := rig.double.Requests()
	if len(requests) != before {
		t.Errorf("refusing other prefixes' objects sent %d requests", len(requests)-before)
	}

	seen := map[fakegcs.Route]int{}
	for _, request := range requests[first:] {
		named, ok := requestName(t, request)
		if !ok {
			continue
		}
		seen[request.Route]++
		if !strings.HasPrefix(named, testPrefix) || request.Route == fakegcs.RouteList && named != testPrefix {
			t.Errorf("a %s request named %q, outside %s", request.Route, named, testPrefix)
		}
	}
	for _, route := range []fakegcs.Route{fakegcs.RouteList, fakegcs.RouteGet, fakegcs.RouteUpload, fakegcs.RouteDelete} {
		if seen[route] == 0 {
			t.Errorf("the cache sent no %s request, so the row holds nothing of it (saw %v)", route, seen)
		}
	}
	for other, generation := range others {
		if status, res := rig.resource(t, other); status != http.StatusOK || res.Generation != strconv.FormatInt(generation, 10) {
			t.Errorf("%s reads %d at generation %s, not 200 at %d", other, status, res.Generation, generation)
		}
	}
}

func testDeleteMatchesGeneration(t *testing.T, mode bucketMode) {
	rig := openRig(t, mode)
	ctx := testwait.Context(t)
	content := randomContent(t, 8<<10)
	name := packObject(content, "pack")
	if _, err := rig.bucket.put(ctx, name, writeLocal(t, content)); err != nil {
		t.Fatalf("put of %s failed: %v", name, err)
	}
	object := rig.list(t)[name]
	other := object
	other.Generation++
	if deleted, err := rig.bucket.deleteObject(ctx, other); statusOf(err) != http.StatusPreconditionFailed || deleted {
		t.Fatalf("a delete of another generation returned deleted=%t, err=%v, want a 412 refusal", deleted, err)
	}
	if status, res := rig.resource(t, name); status != http.StatusOK || res.Generation != strconv.FormatInt(object.Generation, 10) {
		t.Fatalf("a refused delete left %s reading %d at generation %s, want 200 at %d", name, status, res.Generation, object.Generation)
	}
	if deleted, err := rig.bucket.deleteObject(ctx, object); err != nil || !deleted {
		t.Fatalf("a delete of the object's generation returned deleted=%t, err=%v", deleted, err)
	}
	if status, _ := rig.resource(t, name); status != http.StatusNotFound {
		t.Fatalf("a deleted object reads %d, not 404", status)
	}
	if deleted, err := rig.bucket.deleteObject(ctx, object); err != nil || deleted {
		t.Fatalf("a delete of an object already gone returned deleted=%t, err=%v", deleted, err)
	}
	deletes := rig.double.Count(fakegcs.RouteDelete).Requests
	object.Generation = 0
	if deleted, err := rig.bucket.deleteObject(ctx, object); err == nil || deleted || rig.double.Count(fakegcs.RouteDelete).Requests != deletes {
		t.Fatalf("a delete with no generation returned deleted=%t, err=%v, and sent %d requests, want a refusal with none", deleted, err, rig.double.Count(fakegcs.RouteDelete).Requests-deletes)
	}
}

func testSignedDownload(t *testing.T, mode bucketMode) {
	rig := openRig(t, mode)
	ctx := testwait.Context(t)
	content := randomContent(t, 64<<10)
	name := packObject(content, "pack")
	if _, err := rig.bucket.put(ctx, name, writeLocal(t, content)); err != nil {
		t.Fatalf("put of %s failed: %v", name, err)
	}
	address, err := rig.bucket.sign(ctx, name)
	if err != nil {
		t.Fatalf("sign of %s failed: %v", name, err)
	}
	u, err := url.Parse(address)
	if err != nil {
		t.Fatalf("sign answered %q, no URL: %v", address, err)
	}
	scheme, host, email := "http", rig.running.Addr(), EmulatorEmail
	if mode.production {
		scheme, host, email = "https", workspace.CloudStorageHost, rig.double.Email()
	}
	query := u.Query()
	if u.Scheme != scheme || u.Host != host || u.Path != "/"+testBucket+"/"+name {
		t.Errorf("the address is %s://%s%s, not %s://%s/%s/%s", u.Scheme, u.Host, u.Path, scheme, host, testBucket, name)
	}
	if query.Get("X-Goog-Algorithm") != "GOOG4-RSA-SHA256" || query.Get("X-Goog-SignedHeaders") != "host" || !strings.HasPrefix(query.Get("X-Goog-Credential"), email+"/") {
		t.Errorf("the address's V4 parameters are %v, not GOOG4-RSA-SHA256 over the host alone, signed as %s", query, email)
	}
	if got := query.Get("X-Goog-Expires"); got != "900" {
		t.Errorf("the address states X-Goog-Expires=%s, not 900", got)
	}
	signedAt, err := time.Parse("20060102T150405Z", query.Get("X-Goog-Date"))
	if err != nil {
		t.Fatalf("the address's X-Goog-Date %q is no V4 date: %v", query.Get("X-Goog-Date"), err)
	}
	if status, body := rig.download(t, address); status != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("the signed download answered %d and %d bytes, not 200 and the object's %d", status, len(body), len(content))
	}
	rig.clock.Set(signedAt.Add(899 * time.Second))
	if status, body := rig.download(t, address); status != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("the download 899 s past the address's date answered %d and %d bytes, not 200 and the object", status, len(body))
	}
	rig.clock.Set(signedAt.Add(900 * time.Second))
	if status, _ := rig.download(t, address); status != http.StatusForbidden {
		t.Fatalf("the download 900 s past the address's date answered %d, not 403", status)
	}

	rig.double.RefuseSigning(true)
	signs := rig.double.Count(fakegcs.RouteSignBlob).Requests
	if address, err := rig.bucket.sign(ctx, name); address != "" || statusOf(err) != http.StatusForbidden {
		t.Errorf("sign with IAM refusing answered %q, %v, not IAM's 403 and no address", address, err)
	}
	if rig.double.Count(fakegcs.RouteSignBlob).Requests == signs {
		t.Errorf("sign with IAM refusing sent IAM no request")
	}
	rig.double.RefuseSigning(false)
	ended, end := context.WithCancel(ctx)
	end()
	signs = rig.double.Count(fakegcs.RouteSignBlob).Requests
	if address, err := rig.bucket.sign(ended, name); address != "" || !errors.Is(err, context.Canceled) {
		t.Errorf("sign with its request's context ended answered %q, %v, not the context's end and no address", address, err)
	}
	if address, err := rig.bucket.sign(ctx, "acme/gadgets/objects/pack/"+strings.TrimPrefix(name, testPrefix)); address != "" || err == nil {
		t.Errorf("sign of another repository's object answered %q, %v, not a refusal", address, err)
	}
	if got := rig.double.Count(fakegcs.RouteSignBlob).Requests; got != signs {
		t.Errorf("sign sent IAM %d requests it had no context or no name of the cache's for", got-signs)
	}
}

func testNoBucketNoRequest(t *testing.T, mode bucketMode) {
	d := mode.setup(t, &bucketClock{})
	b, err := d.open(testwait.Context(t), "")
	if b != nil || err != nil {
		t.Fatalf("opening no bucket answered %v, %v, not none", b, err)
	}
	if requests := d.double.Requests(); len(requests) != 0 {
		t.Fatalf("opening no bucket sent %d requests: %v", len(requests), requests)
	}
}

func testOnlyMetadataIdentity(t *testing.T, mode bucketMode) {
	rig := openRig(t, mode)
	ctx := testwait.Context(t)
	content := randomContent(t, 16<<10)
	name := packObject(content, "pack")
	if _, err := rig.bucket.put(ctx, name, writeLocal(t, content)); err != nil {
		t.Fatalf("put with the metadata server's token failed: %v", err)
	}
	if listed := rig.list(t); len(listed) != 1 {
		t.Fatalf("list with the metadata server's token answered %v", listed)
	}
	address, err := rig.bucket.sign(ctx, name)
	if err != nil {
		t.Fatalf("sign with the metadata server's token failed: %v", err)
	}
	if status, body := rig.download(t, address); status != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("the signed download answered %d and %d bytes", status, len(body))
	}
	if rig.bucket.email != rig.double.Email() {
		t.Errorf("the bucket signs as %s, not the metadata server's account %s", rig.bucket.email, rig.double.Email())
	}
	for _, route := range []fakegcs.Route{fakegcs.RouteList, fakegcs.RouteGet, fakegcs.RouteUpload, fakegcs.RouteSignBlob, fakegcs.RouteMetadataEmail, fakegcs.RouteMetadataToken} {
		got := rig.double.Count(route)
		if got.Requests == 0 {
			t.Errorf("the production path sent no %s request", route)
		}
		if metadataRoute := route == fakegcs.RouteMetadataEmail || route == fakegcs.RouteMetadataToken; !metadataRoute && got.WithAuthorization != got.Requests {
			t.Errorf("%d of %d %s requests carried no bearer", got.Requests-got.WithAuthorization, got.Requests, route)
		}
	}
	if got := rig.double.Count(fakegcs.RouteOther).Requests; got != 0 {
		t.Errorf("the production path sent %d requests the double serves no route for", got)
	}
	requireUnread(t, rig.credentials)

	t.Setenv(emulatorHostEnv, rig.running.Addr())
	anonymous, err := openBucket(ctx, testBucket, testRepo)
	if err != nil {
		t.Fatalf("open a bucket that sends no credential: %v", err)
	}
	defer anonymous.close()
	if _, _, err := anonymous.list(ctx); statusOf(err) != http.StatusUnauthorized {
		t.Fatalf("a list with no credential answered %v, not the double's 401", err)
	}
}

func testEmulatorSendsNoCredential(t *testing.T, mode bucketMode) {
	rig := openRig(t, mode)
	ctx := testwait.Context(t)
	content := randomContent(t, 16<<10)
	name := packObject(content, "pack")
	if _, err := rig.bucket.put(ctx, name, writeLocal(t, content)); err != nil {
		t.Fatalf("put in emulator mode failed: %v", err)
	}
	address, err := rig.bucket.sign(ctx, name)
	if err != nil {
		t.Fatalf("sign in emulator mode failed: %v", err)
	}
	if status, _ := rig.download(t, address); status != http.StatusOK {
		t.Fatalf("the signed download answered %d", status)
	}
	if deleted, err := rig.bucket.deleteObject(ctx, rig.list(t)[name]); err != nil || !deleted {
		t.Fatalf("delete in emulator mode returned deleted=%t, err=%v", deleted, err)
	}
	for _, request := range rig.double.Requests() {
		if request.Route == fakegcs.RouteMetadataEmail || request.Route == fakegcs.RouteMetadataToken {
			t.Errorf("emulator mode asked the metadata server %s", request.URL.Path)
		}
	}
	for _, route := range []fakegcs.Route{fakegcs.RouteList, fakegcs.RouteGet, fakegcs.RouteUpload, fakegcs.RouteDelete, fakegcs.RouteSignBlob, fakegcs.RouteDownload} {
		if got := rig.double.Count(route); got.Requests == 0 || got.WithAuthorization != 0 {
			t.Errorf("emulator mode sent %d %s requests, %d with an Authorization header; want some, none with one", got.Requests, route, got.WithAuthorization)
		}
	}
}

func testEmulatorHostIsLoopback(t *testing.T, mode bucketMode) {
	d := mode.setup(t, &bucketClock{})
	ctx := testwait.Context(t)
	for _, value := range []string{
		"storage.googleapis.com:443",
		"localhost.example.com:4443",
		"10.0.0.8:4443",
		"0.0.0.0:4443",
		"[fe80::1]:4443",
		"[::1%lo]:4443",
		"http://127.0.0.1:4443",
		"127.0.0.1",
		"localhost",
		"127.0.0.1:0",
		"127.0.0.1:65536",
	} {
		t.Setenv(emulatorHostEnv, value)
		if b, err := openBucket(ctx, testBucket, testRepo); b != nil || err == nil || !strings.Contains(err.Error(), value) {
			t.Errorf("STORAGE_EMULATOR_HOST=%s opened %v, %v, not a refusal naming it", value, b, err)
		}
	}
	_, port, _ := strings.Cut(d.running.Addr(), ":")
	for _, value := range []string{d.running.Addr(), "localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port} {
		t.Setenv(emulatorHostEnv, value)
		b, err := openBucket(ctx, testBucket, testRepo)
		if err != nil {
			t.Errorf("STORAGE_EMULATOR_HOST=%s was refused: %v", value, err)
			continue
		}
		_ = b.close()
	}
	if requests := d.double.Requests(); len(requests) != 0 {
		t.Fatalf("opening buckets in emulator mode sent %d requests: %v", len(requests), requests)
	}
}

type bucketRig struct {
	bucketDouble
	bucket *bucket
	clock  *bucketClock
}

type opened struct {
	bucket *bucket
	err    error
}

func openRig(t *testing.T, mode bucketMode) *bucketRig {
	t.Helper()
	clock := &bucketClock{}
	d := mode.setup(t, clock)
	answer := make(chan opened, 1)
	go func() {
		b, err := d.open(testwait.Context(t), testBucket)
		answer <- opened{b, err}
	}()
	got := testwait.Receive(t, "the bucket to open", answer)
	if got.err != nil {
		t.Fatalf("open bucket %s in %s mode: %v", testBucket, mode.name, got.err)
	}
	t.Cleanup(func() { _ = got.bucket.close() })
	return &bucketRig{bucketDouble: d, bucket: got.bucket, clock: clock}
}

func startDouble(t *testing.T, opts fakegcs.Options) (*fakegcs.Server, *fakegcs.Running) {
	t.Helper()
	opts.Root = t.TempDir()
	double, err := fakegcs.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the double: %v", err)
	}
	running := double.Serve(listener)
	t.Cleanup(func() { _ = running.Close() })
	return double, running
}

func unreadableCredentials(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "application-default-credentials.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("make the fifo GOOGLE_APPLICATION_CREDENTIALS names: %v", err)
	}
	t.Cleanup(func() { requireUnread(t, path) })
	return path
}

func requireUnread(t *testing.T, path string) {
	t.Helper()
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err == nil {
		_ = syscall.Close(fd)
		t.Errorf("code of the process opened %s, the credential file GOOGLE_APPLICATION_CREDENTIALS names, for reading", path)
		return
	}
	if !errors.Is(err, syscall.ENXIO) {
		t.Errorf("look for a reader of %s: %v", path, err)
	}
}

type bucketClock struct{ at atomic.Pointer[time.Time] }

func (c *bucketClock) Now() time.Time {
	if at := c.at.Load(); at != nil {
		return *at
	}
	return time.Now()
}

func (c *bucketClock) Set(at time.Time) { c.at.Store(&at) }

func (r *bucketRig) seed(t *testing.T, name string, content []byte, metadata map[string]string) int64 {
	t.Helper()
	generation, err := r.double.Put(testBucket, name, bytes.NewReader(content), metadata)
	if err != nil {
		t.Fatal(err)
	}
	return generation
}

func (r *bucketRig) list(t *testing.T) map[string]storedObject {
	t.Helper()
	listed, _, err := r.bucket.list(testwait.Context(t))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return listed
}

type bucketResource struct {
	Name       string            `json:"name"`
	Generation string            `json:"generation"`
	Size       string            `json:"size"`
	CRC32C     string            `json:"crc32c"`
	MD5Hash    string            `json:"md5Hash"`
	Metadata   map[string]string `json:"metadata"`
}

func (r *bucketRig) resource(t *testing.T, name string) (int, bucketResource) {
	t.Helper()
	target := r.running.URL() + "/storage/v1/b/" + testBucket + "/o/" + url.PathEscape(name)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+r.double.Token())
	status, body := do(t, request)
	var res bucketResource
	if status == http.StatusOK {
		if err := json.Unmarshal(body, &res); err != nil {
			t.Fatalf("the double's resource of %s does not parse: %v", name, err)
		}
	}
	return status, res
}

func (r *bucketRig) download(t *testing.T, address string) (int, []byte) {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatalf("parse the signed address: %v", err)
	}
	host := u.Host
	u.Scheme, u.Host = "http", r.running.Addr()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = host
	return do(t, request)
}

func do(t *testing.T, request *http.Request) (int, []byte) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, body
}

func requestName(t *testing.T, request fakegcs.Request) (string, bool) {
	t.Helper()
	switch request.Route {
	case fakegcs.RouteList:
		return request.URL.Query().Get("prefix"), true
	case fakegcs.RouteUpload:
		return request.URL.Query().Get("name"), true
	case fakegcs.RouteGet, fakegcs.RouteDelete:
		_, escaped, ok := strings.Cut(request.URL.EscapedPath(), "/o/")
		name, err := url.PathUnescape(escaped)
		if !ok || err != nil {
			t.Fatalf("a %s request's path %q names no object", request.Route, request.URL.EscapedPath())
		}
		return name, true
	}
	return "", false
}

func requireHolds(t *testing.T, res bucketResource, content []byte) {
	t.Helper()
	md5Sum := md5.Sum(content)
	crc := base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, crc32.Checksum(content, castagnoli)))
	if res.Size != strconv.Itoa(len(content)) || res.CRC32C != crc || res.MD5Hash != base64.StdEncoding.EncodeToString(md5Sum[:]) {
		t.Fatalf("%s holds %s bytes, CRC32C %s and MD5 %s, not the %d bytes expected", res.Name, res.Size, res.CRC32C, res.MD5Hash, len(content))
	}
}

func writeLocal(t *testing.T, content []byte) localObject {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pack")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	local, err := localObjectOf(path)
	if err != nil {
		t.Fatal(err)
	}
	if local.Size != int64(len(content)) || local.SHA256 != sha256Of(content) || local.CRC32C != crc32.Checksum(content, castagnoli) {
		t.Fatalf("localObjectOf read %+v, not the file's size, SHA-256 and CRC32C", local)
	}
	return local
}

func packObject(content []byte, ext string) string {
	sum := sha1.Sum(content)
	return testPrefix + "pack-" + hex.EncodeToString(sum[:]) + "." + ext
}

func sha256Of(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func randomContent(t *testing.T, n int) []byte {
	t.Helper()
	content := make([]byte, n)
	if _, err := rand.Read(content); err != nil {
		t.Fatal(err)
	}
	return content
}

func TestS3CompletesLargePacksWithTheFullChecksumAndCreateCondition(t *testing.T) {
	const size = 129 << 20
	file := filepath.Join(t.TempDir(), "large-pack")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	_, firstWrite := f.WriteAt([]byte{2}, 0)
	_, lastWrite := f.WriteAt([]byte{1}, size-1)
	if err := errors.Join(firstWrite, lastWrite, f.Close()); err != nil {
		t.Fatal(err)
	}
	local, err := localObjectOf(file)
	if err != nil {
		t.Fatal(err)
	}
	const key = "acme/widgets/objects/pack/pack-1234567890123456789012345678901234567890.pack"
	type partTag struct {
		Number int    `xml:"PartNumber"`
		ETag   string `xml:"ETag"`
	}
	type committedPack struct {
		size   int64
		crc32c [4]byte
		sha256 string
	}
	var committed atomic.Pointer[committedPack]
	var confirmed, wrongChecksum atomic.Bool
	var sent atomic.Int64
	var failPart, aborted atomic.Bool
	var receivedMu sync.Mutex
	table := crc32.MakeTable(crc32.Castagnoli)
	receivedCRC, receivedSHA := crc32.New(table), sha256.New()
	var receivedParts []partTag
	var uploadSHA string
	endpoint := serveHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/example-legion-packs/"+key {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		query := r.URL.Query()
		receivedMu.Lock()
		defer receivedMu.Unlock()
		switch {
		case r.Method == http.MethodHead:
			pack := committed.Load()
			if pack == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(pack.size, 10))
			if r.Header.Get("X-Amz-Checksum-Mode") == "ENABLED" {
				checksum := pack.crc32c
				if wrongChecksum.Swap(false) {
					checksum[0] ^= 1
				}
				w.Header().Set("X-Amz-Checksum-Crc32c", base64.StdEncoding.EncodeToString(checksum[:]))
				confirmed.Store(true)
			}
			w.Header().Set("X-Amz-Meta-Sha256", pack.sha256)
		case r.Method == http.MethodPost && query.Has("uploads"):
			if r.Header.Get("X-Amz-Checksum-Algorithm") != "CRC32C" || r.Header.Get("X-Amz-Checksum-Type") != "FULL_OBJECT" ||
				r.Header.Get("X-Amz-Meta-Sha256") == "" {
				http.Error(w, "missing the full-object checksum configuration", http.StatusBadRequest)
				return
			}
			sent.Store(0)
			receivedParts = nil
			receivedCRC.Reset()
			receivedSHA.Reset()
			uploadSHA = r.Header.Get("X-Amz-Meta-Sha256")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><UploadId>upload</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && query.Get("uploadId") == "upload":
			n, err := strconv.Atoi(query.Get("partNumber"))
			if err != nil || n != len(receivedParts)+1 {
				http.Error(w, "invalid part number", http.StatusBadRequest)
				return
			}
			if failPart.Load() && n == 2 {
				http.Error(w, "second part refused", http.StatusBadRequest)
				return
			}
			digest := crc32.New(table)
			bytes, copied := io.Copy(io.MultiWriter(digest, receivedCRC, receivedSHA), r.Body)
			if copied != nil || bytes < 1 {
				http.Error(w, "invalid part", http.StatusBadRequest)
				return
			}
			part := partTag{Number: n, ETag: fmt.Sprintf(`"%032d"`, n)}
			receivedParts = append(receivedParts, part)
			sent.Add(bytes)
			w.Header().Set("ETag", part.ETag)
			w.Header().Set("X-Amz-Checksum-Crc32c", base64.StdEncoding.EncodeToString(digest.Sum(nil)))
		case r.Method == http.MethodPost && query.Get("uploadId") == "upload":
			var body struct {
				Parts []partTag `xml:"Part"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Parts) < 2 || !slices.Equal(body.Parts, receivedParts) {
				http.Error(w, "completion must name every uploaded part in order", http.StatusBadRequest)
				return
			}
			pack := &committedPack{
				size:   sent.Load(),
				crc32c: [4]byte(receivedCRC.Sum(nil)),
				sha256: hex.EncodeToString(receivedSHA.Sum(nil)),
			}
			if pack.size != size || r.Header.Get("If-None-Match") != "*" ||
				r.Header.Get("X-Amz-Mp-Object-Size") != strconv.FormatInt(pack.size, 10) || r.Header.Get("X-Amz-Checksum-Type") != "FULL_OBJECT" ||
				r.Header.Get("X-Amz-Checksum-Crc32c") != base64.StdEncoding.EncodeToString(pack.crc32c[:]) || uploadSHA != pack.sha256 {
				http.Error(w, "completion must assemble the whole pack and create its key conditionally", http.StatusBadRequest)
				return
			}
			committed.Store(pack)
			_, _ = fmt.Fprintf(w, `<CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><ETag>"00000000000000000000000000000000-%d"</ETag></CompleteMultipartUploadResult>`, len(body.Parts))
		case r.Method == http.MethodDelete && query.Get("uploadId") == "upload":
			aborted.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Setenv("AWS_ENDPOINT_URL_S3", endpoint)
	t.Setenv("AWS_REGION", "us-west-2")
	t.Setenv("AWS_ACCESS_KEY_ID", "cache-writer")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "stand-in-key")
	t.Setenv("AWS_SESSION_TOKEN", "")
	opts := Options{Bucket: "s3://example-legion-packs", Repo: testRepo, Log: func(line string) { t.Log(line) }}
	c := newCache(opts, filepath.Join(t.TempDir(), "absent.git"))
	t.Cleanup(c.closeStore)
	ctx := testwait.Context(t)
	if err := c.publishPacks(ctx); c.store == nil {
		t.Fatalf("open the cache store: %v", err)
	}
	if uploaded, err := c.store.put(ctx, key, local); err != nil || !uploaded || committed.Load() == nil || !confirmed.Load() {
		t.Fatalf("large S3 pack was not committed and confirmed: uploaded=%t, completed=%t, confirmed=%t, error=%v",
			uploaded, committed.Load() != nil, confirmed.Load(), err)
	}
	t.Run("refuses an existing pack with a different CRC32C", func(t *testing.T) {
		wrongChecksum.Store(true)
		defer wrongChecksum.Store(false)
		if uploaded, err := c.store.put(ctx, key, local); uploaded || err == nil || !strings.Contains(err.Error(), "CRC32C") {
			t.Fatalf("an existing pack with a different CRC32C was not refused: uploaded=%t, error=%v", uploaded, err)
		}
	})
	if uploaded, err := c.store.put(ctx, key, local); uploaded || err != nil || sent.Load() != size {
		t.Fatalf("the matching pack was not reused: uploaded=%t, error=%v, uploaded bytes=%d", uploaded, err, sent.Load())
	}
	t.Run("refuses a newly uploaded pack with a different CRC32C", func(t *testing.T) {
		committed.Store(nil)
		confirmed.Store(false)
		wrongChecksum.Store(true)
		defer wrongChecksum.Store(false)
		uploaded, err := c.store.put(ctx, key, local)
		if uploaded || err == nil || !strings.Contains(err.Error(), "CRC32C") || committed.Load() == nil || !confirmed.Load() {
			t.Fatalf("a newly uploaded pack with a different CRC32C was not refused at confirmation: uploaded=%t, completed=%t, confirmed=%t, error=%v",
				uploaded, committed.Load() != nil, confirmed.Load(), err)
		}
	})
	committed.Store(nil)
	sent.Store(0)
	failPart.Store(true)
	if uploaded, err := c.store.put(ctx, key, local); err == nil || uploaded || !aborted.Load() || committed.Load() != nil || sent.Load() == 0 {
		t.Fatalf("a refused later part must abort without committing: uploaded=%t, error=%v, aborted=%t, completed=%t, uploaded bytes=%d",
			uploaded, err, aborted.Load(), committed.Load() != nil, sent.Load())
	}
}
