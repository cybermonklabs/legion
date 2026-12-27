//go:build linux

package buckets

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Row 448's measurement of a memory store: every NATS server of the binary keeps its store under
// /dev/shm (testnats reads TEST_TMPDIR at each start), and each new peak of what this binary's
// stores hold and of what the whole mount holds is printed.
func init() {
	_, report := os.LookupEnv("XML_OUTPUT_FILE")
	if wrap, set := os.LookupEnv("GO_TEST_WRAP"); wrap != "0" && (set || report) {
		return
	}
	stores, err := os.MkdirTemp("/dev/shm", "row448-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ROW448 SHM: %v\n", err)
		os.Exit(2)
	}
	if err := os.Setenv("TEST_TMPDIR", stores); err != nil {
		fmt.Fprintf(os.Stderr, "ROW448 SHM: %v\n", err)
		os.Exit(2)
	}
	began := time.Now()
	go func() {
		var ownPeak, mountPeak int64
		for ; ; time.Sleep(20 * time.Millisecond) {
			var mount syscall.Statfs_t
			if err := syscall.Statfs(stores, &mount); err != nil {
				continue
			}
			var own int64
			servers := 0
			_ = filepath.WalkDir(stores, func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if entry.IsDir() && filepath.Dir(path) == stores {
					servers++
				}
				if info, err := entry.Info(); err == nil {
					own += info.Sys().(*syscall.Stat_t).Blocks * 512
				}
				return nil
			})
			used := int64(mount.Blocks-mount.Bfree) * mount.Bsize
			if own < ownPeak+(256<<10) && used < mountPeak+(256<<10) {
				continue
			}
			ownPeak, mountPeak = max(ownPeak, own), max(mountPeak, used)
			fmt.Fprintf(os.Stderr, "\nROW448 SHM pid=%d at=%.1fs type=%x size=%dKiB own=%dKiB servers=%d mount-used=%dKiB\n",
				os.Getpid(), time.Since(began).Seconds(), mount.Type, int64(mount.Blocks)*mount.Bsize>>10, own>>10, servers, used>>10)
		}
	}()
}
