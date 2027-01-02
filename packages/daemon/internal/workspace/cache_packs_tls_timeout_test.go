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
	transport := bucketClient.Transport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	transport.TLSHandshakeTimeout = 100 * time.Millisecond
	client := *bucketClient
	client.Transport = transport
	bare := make(chan error, 1)
	go func() { bare <- download(&client) }()
	recorded := download(bucketFillClient(&client, stream))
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
