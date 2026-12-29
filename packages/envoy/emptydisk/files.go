package emptydisk

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/sjawhar/envoy/hubcompare"
	"github.com/sjawhar/envoy/topology"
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
func (s FileSource) Read(ctx context.Context) (Evidence, error) {
	var evidence Evidence
	if s.Files == nil {
		return evidence, fmt.Errorf("admission filesystem is required")
	}
	if data, err := fs.ReadFile(s.Files, strings.TrimPrefix(s.PermissionFile, "/")); err == nil {
		if permissions, err := DecodePermissions(data); err == nil {
			evidence.Permissions = permissions
		}
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	if evidence.Permissions.Allows(s.Server, now()) {
		return evidence, nil
	}
	directory := strings.TrimPrefix(s.LackingDir, "/")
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
	evidence.Lacking = make(map[string]string, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "..") || entry.Name() == topology.LackingPresenceKey {
			continue
		}
		data, err := fs.ReadFile(s.Files, directory+"/"+entry.Name())
		if err != nil {
			return evidence, fmt.Errorf("read lacking-server entry %s: %w", entry.Name(), err)
		}
		evidence.Lacking[entry.Name()] = string(data)
	}
	for _, endpoint := range s.Peers {
		snapshot, err := s.Monitor.Read(ctx, endpoint)
		if err != nil {
			return evidence, fmt.Errorf("read peer %s: %w", endpoint.Name, err)
		}
		evidence.Peers = append(evidence.Peers, snapshot)
	}
	return evidence, nil
}
