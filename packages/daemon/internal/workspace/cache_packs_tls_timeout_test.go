package workspace

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The bucket download of workspace-init: a download through a fill's bucket client
// (bucketFillClient) from a bucket that takes the connection and never answers TLS fails after
// net/http's 10 s with the error bucketClient, the same client with no record, gives the same
// download, and the record under it writes one line naming legion, the host and port alone and the
// handshake timeout as its event, with nothing of the signed address's path or query. Its curl
// starts through the start the fill was given (CacheStream.Start), once.
func TestTheBucketDownloadClientRecordsATLSHandshakeTimeout(t *testing.T) {
	t.Parallel()
	var stderr testlog.Buffer
	dir := t.TempDir()
	curl := filepath.Join(dir, "no-curl")
	var (
		mu      sync.Mutex
		started []string
	)
	stream := CacheStream{
		Start: func(cmd *exec.Cmd) (func(), error) {
			mu.Lock()
			started = append(started, cmd.Path)
			mu.Unlock()
			return procgroup.NoReaper(cmd)
		},
		tlsTimeouts: tlstimeout.Recorder{Stderr: &stderr, Bound: time.Second, StampDir: filepath.Join(dir, "stamps"), Curl: curl},
	}
	host := tlstimeouttest.Silent(t)
	const signature = "invented-signature-not-a-secret"
	download := func(client *http.Client) error {
		req, err := http.NewRequest(http.MethodGet, "https://"+host+"/"+testPacksPrefix+"pack-1.pack?X-Goog-Signature="+signature, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(req)
		if response != nil {
			_ = response.Body.Close()
		}
		return err
	}
	// The same download through bucketClient, beside it, so the two wait out their 10 s at once.
	bare := make(chan error, 1)
	go func() { bare <- download(bucketClient) }()
	recorded := download(bucketFillClient(stream))
	unrecorded := testwait.Receive(t, "the download through bucketClient", bare)
	if !tlstimeout.IsTimeout(recorded) || unrecorded == nil || recorded.Error() != unrecorded.Error() {
		t.Errorf("the download answered %v, want net/http's TLS handshake timeout, as bucketClient answered: %v", recorded, unrecorded)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the download wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{signature, "X-Goog-Signature", "objects", "pack-1"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the download: %q", word, written)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(started, []string{curl}) {
		t.Errorf("the fill's start was asked to start %q, want the record's curl %s once", started, curl)
	}
}
