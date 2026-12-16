package bussig

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync/atomic"

	"github.com/fsnotify/fsnotify"
)

const (
	TrustLoadedLine    = "bus trust loaded"
	ReloadRefusedLine  = "bus trust reload refused"
	TrustDirGoneLine   = "bus trust directory gone: the last trust stays until it is back"
	TrustWatchLostLine = "bus trust watch lost: trust reloads stop until the reader restarts"
	NoTrustLine        = "no bus trust directory: lane messages are counted, not verified"
)

// kubeletDataLink is the link the kubelet swaps to publish a ConfigMap volume's new files at once.
const kubeletDataLink = "..data"

// TrustSource holds a reader's current trust, which a reader reads at each message.
type TrustSource struct {
	current atomic.Pointer[Trust]
}

// Current is the trust a reader judges its next message with.
func (s *TrustSource) Current() Trust { return *s.current.Load() }

// StaticTrust is a source that holds t for good.
func StaticTrust(t Trust) *TrustSource {
	s := &TrustSource{}
	s.current.Store(&t)
	return s
}

// NoTrust is the source of a reader given no trust directory: it holds no key and no cutover, so
// every lane message passes and is counted, and it says so once.
func NoTrust(logger *slog.Logger) *TrustSource {
	logger.Warn(NoTrustLine)
	return StaticTrust(newTrust(map[string]LaneTrust{}))
}

// WatchTrust loads dir (LoadTrust) and loads it again on each change until ctx ends. A change is
// the kubelet's swap of the ..data link, which publishes a ConfigMap's new files at once, or a
// trust file replaced in place; a writer outside Kubernetes replaces each file by a rename, so no
// load reads one half written. It watches dir's parent too, since a watch ends with the directory
// it watches: a directory removed or renamed writes one ERROR line and keeps the last trust, and
// one put back is watched and read again. A load it refuses keeps the last good trust and writes
// one ERROR line. The first load must succeed.
func WatchTrust(ctx context.Context, dir string, logger *slog.Logger) (*TrustSource, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("watch the bus trust directory: %w", err)
	}
	return watchTrust(ctx, filepath.Clean(dir), logger, watcher)
}

// watchTrust is WatchTrust on watcher, which it closes when ctx ends or the first load fails.
func watchTrust(ctx context.Context, dir string, logger *slog.Logger, watcher *fsnotify.Watcher) (*TrustSource, error) {
	parent := filepath.Dir(dir)
	for _, path := range []string{parent, dir} {
		if err := watcher.Add(path); err != nil {
			_ = watcher.Close()
			return nil, fmt.Errorf("watch the bus trust directory %s: %w", path, err)
		}
	}
	trust, err := LoadTrust(dir)
	if err != nil {
		_ = watcher.Close()
		return nil, err
	}
	source := StaticTrust(trust)
	logLoaded(logger, dir, trust)
	names := map[string]bool{kubeletDataLink: true}
	for _, lane := range Lanes() {
		names[lane.KeysName], names[lane.SignedFromName] = true, true
	}
	go func() {
		defer func() { _ = watcher.Close() }()
		gone := false
		// rewatch watches dir again, which a replaced directory needs, and reads it. Watched before
		// it is read, so a change made after the read is not missed.
		rewatch := func() {
			if err := watcher.Add(dir); err != nil {
				if !gone {
					logger.Error(TrustDirGoneLine, slog.String("dir", dir), slog.String("error", err.Error()))
				}
				gone = true
				return
			}
			gone = false
			source.reload(dir, logger)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				name := filepath.Clean(event.Name)
				switch {
				case name == dir && event.Has(fsnotify.Create):
					rewatch()
				case name == dir && event.Has(fsnotify.Remove|fsnotify.Rename):
					if !gone {
						logger.Error(TrustDirGoneLine, slog.String("dir", dir))
					}
					gone = true
				case name == parent && event.Has(fsnotify.Remove|fsnotify.Rename):
					logger.Error(TrustWatchLostLine, slog.String("dir", parent))
				case filepath.Dir(name) == dir && names[filepath.Base(name)]:
					source.reload(dir, logger)
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				logger.Error("bus trust watch error", slog.String("dir", dir), slog.String("error", err.Error()))
				// A lost event may have been a change, or the replacement of the directory or its
				// parent, which ends that watch: both are watched again and the directory read.
				if err := watcher.Add(parent); err != nil {
					logger.Error(TrustWatchLostLine, slog.String("dir", parent), slog.String("error", err.Error()))
				}
				rewatch()
			}
		}
	}()
	return source, nil
}

func (s *TrustSource) reload(dir string, logger *slog.Logger) {
	trust, err := LoadTrust(dir)
	if err != nil {
		logger.Error(ReloadRefusedLine, slog.String("dir", dir), slog.String("error", err.Error()))
		return
	}
	if trust.Revision == s.Current().Revision {
		return
	}
	s.current.Store(&trust)
	logLoaded(logger, dir, trust)
}

func logLoaded(logger *slog.Logger, dir string, trust Trust) {
	attrs := []any{slog.String("dir", dir), slog.String("revision", trust.Revision)}
	for _, lane := range Lanes() {
		held := trust.Lane(lane)
		attrs = append(attrs, slog.Group(lane.Name, slog.Int("keys", held.Keys.Len()), slog.String("signed_from", signedFromText(held.SignedFrom))))
	}
	logger.Info(TrustLoadedLine, attrs...)
}
