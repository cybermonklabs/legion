package emptydisk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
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
		expiry, exists := permissions.Servers[s.Server]
		switch {
		case !exists:
			evidence.PermissionRejection = "no permission for this server"
		case !expiry.After(at):
			evidence.PermissionRejection = "permission has expired"
		case expiry.After(at.Add(time.Hour)):
			evidence.PermissionRejection = "permission ends more than one hour ahead"
		default:
			return evidence, nil
		}
	}
	directory := strings.TrimPrefix(s.LackingDir, "/")
	if links, ok := s.Files.(fs.ReadLinkFS); ok {
		target, err := links.ReadLink(path.Join(directory, "..data"))
		switch {
		case err == nil:
			directory = path.Join(directory, target)
			if !fs.ValidPath(directory) {
				return evidence, fmt.Errorf("envoy-lacking-servers projection has an invalid data directory")
			}
		case !errors.Is(err, fs.ErrNotExist):
			return evidence, fmt.Errorf("resolve envoy-lacking-servers projection: %w", err)
		}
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
	evidence.Peers, err = s.Monitor.ReadAll(ctx, s.Peers)
	if err != nil {
		return evidence, err
	}
	return evidence, nil
}
