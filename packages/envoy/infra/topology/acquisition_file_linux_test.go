package topology_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testopen"
)

type heldCredentialFile struct {
	file    *os.File
	watch   *testopen.Watcher
	content string
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyRetryFileAcquisitionStopsAtSharedBound(t *testing.T) {
	binary := calloutBinary(t)
	for _, flag := range []string{"--token-file", "--seed-file"} {
		t.Run(flag, func(t *testing.T) {
			h := startHub(t, binary, false, "")
			initial, valid := unlistedToken, listedToken
			if flag == "--seed-file" {
				initial, _ = testnats.User(t)
				valid = h.seed
			}
			path := writeFile(t, t.TempDir(), "credential", initial)
			ready := make(chan heldCredentialFile, 1)
			fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
			fake.onWait = func(_ context.Context, attempt int) {
				if attempt != 1 {
					t.Errorf("unexpected additional acquisition retry %d", attempt)
					return
				}
				pipe := filepath.Join(t.TempDir(), "credential.pipe")
				require.NoError(t, syscall.Mkfifo(pipe, 0o600))
				holder, err := os.OpenFile(pipe, os.O_RDWR, 0)
				require.NoError(t, err)
				t.Cleanup(func() { _ = holder.Close() })
				require.NoError(t, os.Rename(pipe, path))
				ready <- heldCredentialFile{file: holder, watch: testopen.Watch(t, path), content: valid + "\n"}
			}
			args := []string{"apply", "--servers", h.url, flag, path, "--admit-wait", "11s"}
			returned := startAcquisitionApply(t, args, fake)
			held := testwait.Receive(t, "the refused attempt to rotate the credential path", ready)
			testwait.Eventually(t, "the retry to open the held credential file", func() bool {
				opened, err := held.watch.Opened()
				require.NoError(t, err)
				return opened
			})
			fake.Advance(time.Second)
			timer := time.NewTimer(time.Second)
			defer timer.Stop()
			var result acquisitionCommandResult
			select {
			case result = <-returned:
			case <-timer.C:
				t.Error("the retry's credential file read remained in flight after the shared acquisition bound")
				_, err := held.file.WriteString(held.content)
				require.NoError(t, err)
				require.NoError(t, held.file.Close())
				result = testwait.Receive(t, "the released credential acquisition to finish", returned)
			}
			checkAcquisitionResult(t, result)
			assert.Equal(t, 1, result.code, result.stderr)
			assert.Contains(t, result.stderr, "admission wait of 11s ended; last refusal: "+serverAuthorizationRefusal)
			assert.Empty(t, result.stdout)
			control, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			require.NoError(t, err)
			require.NoError(t, control.Close())
			opened, err := held.watch.Opened()
			require.NoError(t, err)
			require.True(t, opened, "the watch must observe an independent control open")
		})
	}
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyRetryFileAcquisitionWaitsForAWriter(t *testing.T) {
	binary := calloutBinary(t)
	for _, flag := range []string{"--token-file", "--seed-file"} {
		t.Run(flag, func(t *testing.T) {
			h := startHub(t, binary, false, "")
			initial, valid := unlistedToken, listedToken
			if flag == "--seed-file" {
				initial, _ = testnats.User(t)
				valid = h.seed
			}
			dir := t.TempDir()
			path := writeFile(t, dir, "credential", initial)
			validPath := writeFile(t, dir, "valid", valid)
			pipe := filepath.Join(dir, "credential.pipe")
			require.NoError(t, syscall.Mkfifo(pipe, 0o600))
			watch := testopen.Watch(t, pipe)
			link := filepath.Join(dir, "next")
			require.NoError(t, os.Symlink(pipe, link))
			fake := &admissionClock{Fake: clocktest.New(time.Unix(0, 0).UTC())}
			fake.onWait = func(_ context.Context, attempt int) {
				if attempt != 1 {
					t.Errorf("unexpected additional acquisition retry %d", attempt)
					return
				}
				if err := os.Rename(link, path); err != nil {
					t.Errorf("rotate the credential to its pipe: %v", err)
				}
			}
			args := []string{"apply", "--servers", h.url, flag, path, "--admit-wait", "11s"}
			returned := startAcquisitionApply(t, args, fake)
			testwait.Eventually(t, "the retry to open its credential pipe before a writer arrives", func() bool {
				opened, err := watch.Opened()
				require.NoError(t, err)
				return opened
			})
			fake.Advance(500 * time.Millisecond)
			writer, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0)
			assert.NoError(t, err, "the acquisition must keep its read end open for a writer that arrives within the bound")
			require.NoError(t, os.Symlink(validPath, link))
			require.NoError(t, os.Rename(link, path))
			if writer != nil {
				_, err = writer.WriteString(valid + "\n")
				require.NoError(t, err)
				require.NoError(t, writer.Close())
			}
			result := testwait.Receive(t, "the acquisition to apply the late writer's valid credential", returned)
			checkAcquisitionResult(t, result)
			assert.Zero(t, result.code, result.stderr)
			assert.Equal(t, madeLines(), lines(result.stdout))
			control, err := os.OpenFile(pipe, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			require.NoError(t, err)
			require.NoError(t, control.Close())
			opened, err := watch.Opened()
			require.NoError(t, err)
			require.True(t, opened, "the watch must observe an independent control open")
		})
	}
}
