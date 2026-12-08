package testnats

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The reset refuses a server older than nats-server 2.15.3, whose stream delete can start a cleanup
// of the account's directories that a later create loses its stream's directory to, and a server
// whose /varz reports no version that can be read; it takes 2.15.3 and every later release. The
// two bodies in testdata are /varz as two real servers served it in an issue pod, each read with
// `curl -fsS http://127.0.0.1:<m>/varz`: v2.15.3, the pod's own nats-server, started as
// `nats-server -a 127.0.0.1 -js -p <p> -m <m> -sd <dir>`, and v2.15.1, which README.md told a pod
// to start before, started as `go run github.com/nats-io/nats-server/v2@v2.15.1 -a 127.0.0.1 -js
// -p <p> -m <m> -sd <dir>`. A refusal names the version it read. The row is in a file of its own,
// not nats_test.go, because versionRefusal is newer than that file's rows: a copy of nats_test.go
// laid over a tree from before the refusal (the forced run of
// TestCreateStreamRefusesAStreamThatIsNotEmpty) still compiles there.
// A version that is not whole, such as 2.15.3 with text after it or with a sign before it, is one
// that cannot be read, however recent the release it starts with; a leading v, a build part and a
// prerelease of a later release are read and taken.
func TestTheResetRefusesAServerOlderThan2153(t *testing.T) {
	captured := func(name string) []byte {
		body, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatalf("read the captured /varz %s: %v", name, err)
		}
		return body
	}
	for _, row := range []struct {
		name  string
		varz  []byte
		names string // the text a refusal names the version by; "" for a server the reset takes
	}{
		{name: "nats-server v2.15.3", varz: captured("varz-v2.15.3.json")},
		{name: "nats-server v2.15.1", varz: captured("varz-v2.15.1.json"), names: "nats-server 2.15.1,"},
		{name: "2.16.0", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.16.0", "proto": 1}`)},
		{name: "2.10.29", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.10.29", "proto": 1}`), names: "nats-server 2.10.29,"},
		{name: "a prerelease of 2.15.3", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.15.3-RC.1", "proto": 1}`), names: "nats-server 2.15.3-RC.1,"},
		{name: "a body with no version", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "proto": 1}`), names: `version ""`},
		{name: "2.15.3garbage", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.15.3garbage", "proto": 1}`), names: `version "2.15.3garbage"`},
		{name: "2.15.3!", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.15.3!", "proto": 1}`), names: `version "2.15.3!"`},
		{name: "2.15.3+", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.15.3+", "proto": 1}`), names: `version "2.15.3+"`},
		{name: "+2.15.3", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "+2.15.3", "proto": 1}`), names: `version "+2.15.3"`},
		{name: "v2.15.3", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "v2.15.3", "proto": 1}`)},
		{name: "2.15.3+build.1", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.15.3+build.1", "proto": 1}`)},
		{name: "2.15.4-RC.1", varz: []byte(`{"server_id": "NBG4LOEMF62557MSNETAO6YOIIT7DT2N5JO6T3WA6BJOT3BB77ZZZPY2", "version": "2.15.4-RC.1", "proto": 1}`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := versionRefusal(row.varz)
			if row.names == "" {
				if err != nil {
					t.Fatalf("versionRefusal refused the server: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("versionRefusal took the server, want it refused naming %q", row.names)
			}
			if !strings.Contains(err.Error(), row.names) {
				t.Fatalf("versionRefusal refused the server with %q, want it to name %q", err, row.names)
			}
		})
	}
}
