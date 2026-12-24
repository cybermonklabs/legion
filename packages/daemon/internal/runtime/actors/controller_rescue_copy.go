package actors

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

// V1ControllerRescue consumes theorem-session's existing operator-only copy.
// The caller must provide its already authorized V1 identity; a Legion
// operator credential is not forwarded in its place. Destination must be a
// durable, owner-private directory supplied by the rescue orchestrator.
type V1ControllerRescue struct {
	Origin       string
	Destination  string
	ReadOperator func(context.Context) (string, error)
	HTTP         *http.Client
}

func (o V1ControllerRescue) Copy(ctx context.Context, atespace, uid string) (string, error) {
	id, err := uuid.Parse(uid)
	if err != nil || id == uuid.Nil || id.String() != uid || atespace == "" {
		return "", errors.New("V1 rescue requires the exact held actor UID and atespace")
	}
	origin, err := url.Parse(o.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.Path != "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || origin.ForceQuery || o.ReadOperator == nil || o.HTTP == nil {
		return "", errors.New("V1 rescue requires its configured TLS origin, trusted client, and authorized operator")
	}
	root, err := os.Lstat(o.Destination)
	if err != nil || !filepath.IsAbs(o.Destination) || !root.IsDir() || root.Mode().Perm() != 0700 {
		return "", errors.New("V1 rescue requires an existing owner-private archive directory")
	}
	operator, err := o.ReadOperator(ctx)
	if err != nil || operator == "" {
		return "", errors.New("the V1 operator credential is unavailable")
	}
	origin.Path = "/v1/actor-rescue"
	payload, err := json.Marshal(map[string]map[string]string{"ref": {"atespace": atespace, "actor_uid": uid}})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin.String(), bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+operator)
	req.Header.Set("Content-Type", "application/json")
	client := *o.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("the authorized V1 rescue copy could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-tar" {
		return "", fmt.Errorf("the V1 rescue owner refused the exact actor copy (HTTP %d)", resp.StatusCode)
	}
	f, err := os.CreateTemp(o.Destination, ".controller-rescue-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	tee := io.TeeReader(resp.Body, io.MultiWriter(f, h))
	archive := tar.NewReader(tee)
	entries := 0
	for {
		_, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", errors.New("the V1 copy returned a malformed tar archive")
		}
		entries++
		if _, err := io.Copy(io.Discard, archive); err != nil {
			return "", errors.New("the V1 copy lost a tar member")
		}
	}
	if _, err := io.Copy(io.Discard, tee); err != nil || entries == 0 || resp.Trailer.Get("Theorem-Rescue-Result") != "complete" {
		return "", errors.New("the V1 rescue archive did not complete")
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	path := filepath.Join(o.Destination, uid+"-"+digest+".tar")
	if err := os.Link(f.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	// Verify the durable path, including the idempotent case where an
	// earlier attempt put these bytes there before the daemon could record it.
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return "", errors.New("the saved rescue archive is not a private regular file")
	}
	saved, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer saved.Close()
	h.Reset()
	if _, err := io.Copy(h, saved); err != nil || hex.EncodeToString(h.Sum(nil)) != digest {
		return "", errors.New("the saved rescue archive does not match the authorized copy")
	}
	parent, err := os.Open(o.Destination)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return "", err
	}
	return "sha256:" + digest, nil
}
