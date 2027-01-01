//go:build testhooks

package apitest

import (
	"crypto/ecdsa"
	"encoding/base64"
	"flag"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

var (
	SideBySideList = flag.String(sidebyside.ListFlag, "",
		"write every mount, and whether a drive holds a request for it, to this file, for cmd/dispatch-side-by-side")
	SideBySideRecord = flag.String(sidebyside.RecordFlag, "",
		"record the drives' requests of the world and the mounts this directory's selection names, then serve the world's fakes until standard input closes, for cmd/dispatch-side-by-side")
	SideBySideServe = flag.String(sidebyside.ServeFlag, "",
		"serve the world this file names on the database it names until standard input closes, for cmd/dispatch-side-by-side")
)

// InSideBySideRun reports whether this process lists, records or serves for cmd/dispatch-side-by-side.
func InSideBySideRun() bool {
	return *SideBySideList != "" || *SideBySideRecord != "" || *SideBySideServe != ""
}

// GuardedCode is the exit code of a run whose tests ended with ran and whose guards over the whole run
// call for guards. The guards judge a test run. A side of a comparison is none: what they report of it
// stands in its log, and the comparison goes on.
func GuardedCode(ran, guards int, sideBySide bool) int {
	if sideBySide {
		return ran
	}
	return max(ran, guards)
}

// sideBySideKeys holds the key of each broker caller the process made, by its JWK coordinates, so
// that the recorder can hand the run the key a recorded DPoP proof was signed with.
var SideBySideKeys = struct {
	sync.Mutex
	ByID map[string]*ecdsa.PrivateKey
}{ByID: map[string]*ecdsa.PrivateKey{}}

func KeepSideBySideKey(key *ecdsa.PrivateKey) {
	SideBySideKeys.Lock()
	defer SideBySideKeys.Unlock()
	SideBySideKeys.ByID[sideBySideKeyID(key.X.FillBytes(make([]byte, 32)), key.Y.FillBytes(make([]byte, 32)))] = key
}

func sideBySideKeyID(x, y []byte) string {
	return base64.RawURLEncoding.EncodeToString(x) + "." + base64.RawURLEncoding.EncodeToString(y)
}
