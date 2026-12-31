package emptydisk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/hubcompare"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// FileSource reads projected ConfigMap files and the two other servers, without Kubernetes credentials.
// File paths are relative to Files; os.DirFS("/") supports absolute deployment paths after trimming /.
type FileSource struct {
	Files          fs.FS
	PermissionFile string
	LackingDir     string
	Peers          []hubcompare.Endpoint
	Monitor        hubcompare.Monitor
	Server         string
	Now            func() time.Time
}

// Read returns a valid own permission before asking peers, so recovery can start without a quorum.
// It refuses lacking-server entries whose ..data link changes while they are read: the kubelet moves the link
// and then deletes the old version's files one by one, so a late listing can lack an entry.
func (s FileSource) Read(ctx context.Context) (Evidence, error) {
	var evidence Evidence
	if s.Files == nil {
		return evidence, fmt.Errorf("admission filesystem is required")
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	at := now()
	data, err := fs.ReadFile(s.Files, strings.TrimPrefix(s.PermissionFile, "/"))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			evidence.PermissionRejection = "permission file is unreadable"
		}
	} else if permissions, err := DecodePermissions(data); err != nil {
		evidence.PermissionRejection = "permission file is invalid"
	} else {
		evidence.Permissions = permissions
		evidence.PermissionRejection = permissions.refusal(s.Server, at)
		if evidence.PermissionRejection == "" {
			return evidence, nil
		}
	}
	directory := strings.TrimPrefix(s.LackingDir, "/")
	link := path.Join(directory, "..data")
	version, err := fs.ReadLink(s.Files, link)
	if err == nil {
		directory = path.Join(directory, version)
		if !fs.ValidPath(directory) {
			return evidence, fmt.Errorf("envoy-lacking-servers projection has an invalid data directory")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return evidence, fmt.Errorf("resolve envoy-lacking-servers projection: %w", err)
	}
	entries, err := fs.ReadDir(s.Files, directory)
	if err != nil {
		return evidence, fmt.Errorf("read envoy-lacking-servers mount: %w", err)
	}
	presence, err := fs.ReadFile(s.Files, directory+"/"+topology.LackingPresenceKey)
	if err != nil {
		return evidence, fmt.Errorf("read envoy-lacking-servers presence marker: %w", err)
	}
	if string(presence) != topology.LackingPresenceValue {
		return evidence, fmt.Errorf("envoy-lacking-servers presence marker is invalid")
	}
	lacking := make(map[string]string, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "..") || entry.Name() == topology.LackingPresenceKey {
			continue
		}
		data, err := fs.ReadFile(s.Files, directory+"/"+entry.Name())
		if err != nil {
			return evidence, fmt.Errorf("read lacking-server entry %s: %w", entry.Name(), err)
		}
		lacking[entry.Name()] = string(data)
	}
	if last, err := fs.ReadLink(s.Files, link); last != version || err != nil && !errors.Is(err, fs.ErrNotExist) {
		return evidence, fmt.Errorf("envoy-lacking-servers projection changed while it was read")
	}
	evidence.Lacking = lacking
	evidence.Peers, err = s.Monitor.ReadAll(ctx, s.Peers)
	if err != nil {
		return evidence, err
	}
	return evidence, nil
}
