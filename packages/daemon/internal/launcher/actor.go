package launcher

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// The flags of `legion launcher` that make it PID 1 of an Agent Substrate actor (Config.Actor).
const (
	ActorFlag            = "actor"
	ActorMetadataFlag    = "actor-metadata"
	ActorTokenURLFlag    = "actor-token-url"
	ActorTokenCAFileFlag = "actor-token-ca-file"

	// DefaultActorMetadataDir is where the launcher reads the actor's SystemInfo files when
	// --actor-metadata names no directory.
	DefaultActorMetadataDir = "/run/ate"

	// ActorTokenPath is the token route's path under its origin: a GET with no credential, into
	// which the egress gateway's inspected rule puts the actor token for the route's audience, and
	// which answers 200 with the token as its body.
	ActorTokenPath = "/v1/actor-token"
)

const (
	actorNameFile       = "actor-name"
	actorUIDFile        = "actor-uid"
	actorActivationFile = "activation-uid"
)

const (
	actorTokenBytes      = 64 << 10
	actorTokenFetchBound = 30 * time.Second
)

// ActorInfo is what Agent Substrate tells PID 1 of an actor about the actor: its name, which the
// launcher says hello with in place of a Sandbox's, and its UID, which it says hello with in place
// of a pod's UID.
type ActorInfo struct {
	Name, UID string
}

// ReadActorInfo reads the actor-name and actor-uid SystemInfo files from dir. Each must hold one
// path name, which the launcher's logs and directories may carry.
func ReadActorInfo(dir string) (ActorInfo, error) {
	var info ActorInfo
	for _, file := range []struct {
		name   string
		target *string
	}{
		{actorNameFile, &info.Name}, {actorUIDFile, &info.UID},
	} {
		value, err := readActorFile(dir, file.name)
		if err != nil {
			return ActorInfo{}, err
		}
		*file.target = value
	}
	return info, nil
}

// ReadActorActivation reads the actor's current activation UID from the activation-uid SystemInfo
// file in dir. Agent Substrate writes a new one at each resume while PID 1 runs, so the launcher
// reads it at each use and keeps none.
func ReadActorActivation(dir string) (string, error) {
	return readActorFile(dir, actorActivationFile)
}

func readActorFile(dir, name string) (string, error) {
	body, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "", fmt.Errorf("launcher: read the actor's %s: %w", name, err)
	}
	value := strings.TrimSpace(string(body))
	switch {
	case value == "":
		return "", fmt.Errorf("launcher: the actor's %s in %s is empty", name, dir)
	case !isOneName(value):
		return "", fmt.Errorf("launcher: the actor's %s in %s is not one path name", name, dir)
	}
	return value, nil
}

func (c *Config) readActor() error {
	dir := cmp.Or(c.ActorMetadata, DefaultActorMetadataDir)
	info, err := ReadActorInfo(dir)
	if err != nil {
		return err
	}
	if (c.Sandbox != "" && c.Sandbox != info.Name) || (c.PodUID != "" && c.PodUID != info.UID) {
		return fmt.Errorf("launcher: --sandbox or --pod-uid names another actor than the metadata in %s, actor %s", dir, info.Name)
	}
	c.Sandbox, c.PodUID = info.Name, info.UID
	if c.actorActivation == nil {
		c.actorActivation = func() (string, error) { return ReadActorActivation(dir) }
	}
	if c.actorTokens == nil {
		if c.actorTokens, err = newActorTokenSource(c.ActorTokenURL, c.ActorTokenCAFile, time.Now); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) validateActor() error {
	if !c.Actor {
		if c.ActorTokenURL != "" || c.ActorTokenCAFile != "" || c.ActorMetadata != "" {
			return errors.New("launcher: --" + ActorMetadataFlag + ", --" + ActorTokenURLFlag + " and --" + ActorTokenCAFileFlag + " are an actor's: they need --" + ActorFlag)
		}
		return nil
	}
	switch {
	case c.Pool:
		return errors.New("launcher: an actor's launcher is no warm pod's: no --" + PoolFlag)
	case c.RolesDir == "":
		return errors.New("launcher: an actor's launcher runs the roles-dir form: it needs --roles-dir")
	case len(c.Roles) != 0:
		return errors.New("launcher: an actor's launcher takes its roles from the daemon's adoption: no --role")
	case c.Workspace != "":
		return errors.New("launcher: an actor's launcher is told its workspace when the daemon adopts it: no --" + WorkspaceFlag)
	case c.ActorTokenURL == "":
		return errors.New("launcher: an actor's launcher gets its token from the token route: it needs --" + ActorTokenURLFlag)
	}
	return checkTokenOrigin(c.ActorTokenURL)
}

func checkTokenOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawPath != "" || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(origin, "#") {
		return fmt.Errorf("launcher: --%s %q is not an https origin: https://<host>[:port], with no path, no trailing slash, no query and no fragment", ActorTokenURLFlag, origin)
	}
	return nil
}

type actorTokenSource struct {
	url    string
	caFile string
	now    func() time.Time

	turn    chan struct{}
	token   string
	renewAt time.Time
	fetches atomic.Uint64
}

func newActorTokenSource(origin, caFile string, now func() time.Time) (*actorTokenSource, error) {
	if err := checkTokenOrigin(origin); err != nil {
		return nil, err
	}
	return &actorTokenSource{url: origin + ActorTokenPath, caFile: caFile, now: now, turn: make(chan struct{}, 1)}, nil
}

func (s *actorTokenSource) get(ctx context.Context, fresh bool) (string, error) {
	seen := s.fetches.Load()
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return "", fmt.Errorf("launcher: wait for the actor token: %w", context.Cause(ctx))
	}
	defer func() { <-s.turn }()
	switch {
	case fresh && s.fetches.Load() != seen && s.token != "":
		return s.token, nil
	case !fresh && s.token != "" && s.now().Round(0).Before(s.renewAt):
		return s.token, nil
	}
	token, renewAt, err := s.fetch(ctx)
	if err != nil {
		return "", err
	}
	s.token, s.renewAt = token, renewAt
	s.fetches.Add(1)
	return token, nil
}

func (s *actorTokenSource) fetch(ctx context.Context) (string, time.Time, error) {
	client, err := s.client()
	if err != nil {
		return "", time.Time{}, err
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, actorTokenFetchBound)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("launcher: the actor token route %s: %w", s.url, err)
	}
	asked := s.now().Round(0)
	response, err := client.Do(request)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("launcher: get the actor token from %s: %w", s.url, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, actorTokenBytes))
		return "", time.Time{}, fmt.Errorf("launcher: the actor token route %s answered %s", s.url, response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, actorTokenBytes+1))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("launcher: read the actor token from %s: %w", s.url, err)
	}
	if len(body) > actorTokenBytes {
		return "", time.Time{}, fmt.Errorf("launcher: the actor token route %s answered more than %d bytes", s.url, actorTokenBytes)
	}
	token := strings.TrimSpace(string(body))
	renewAt, err := renewalOf(token, asked)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("launcher: the actor token from %s: %w", s.url, err)
	}
	return token, renewAt, nil
}

func (s *actorTokenSource) client() (*http.Client, error) {
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true, DisableKeepAlives: true}
	if s.caFile != "" {
		bundle, err := os.ReadFile(s.caFile)
		if err != nil {
			return nil, fmt.Errorf("launcher: read --%s: %w", ActorTokenCAFileFlag, err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(bundle) {
			return nil, fmt.Errorf("launcher: --%s %s holds no PEM certificate", ActorTokenCAFileFlag, s.caFile)
		}
		transport.TLSClientConfig.RootCAs = roots
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the actor token route redirects, and the launcher follows no redirect")
		},
	}, nil
}

func renewalOf(token string, asked time.Time) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("it is not a JSON Web Token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, errors.New("its payload is not base64url")
	}
	var claims struct {
		Exp *json.Number `json:"exp"`
		Iat *json.Number `json:"iat"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}, errors.New("its payload is not a JSON object of numeric times")
	}
	if claims.Exp == nil {
		return time.Time{}, errors.New("it carries no exp")
	}
	exp, err := unixTime(*claims.Exp)
	if err != nil {
		return time.Time{}, fmt.Errorf("its exp %w", err)
	}
	start := asked
	if claims.Iat != nil {
		iat, err := unixTime(*claims.Iat)
		if err != nil {
			return time.Time{}, fmt.Errorf("its iat %w", err)
		}
		if iat.Before(asked) {
			start = iat
		}
	}
	if !exp.After(asked) {
		return time.Time{}, fmt.Errorf("it expired at %s, before it arrived at %s", exp.UTC().Format(time.RFC3339), asked.UTC().Format(time.RFC3339))
	}
	return start.Add(exp.Sub(start) * 2 / 3), nil
}

func unixTime(n json.Number) (time.Time, error) {
	seconds, err := strconv.ParseFloat(string(n), 64)
	if err != nil || seconds < 0 || seconds > 1<<40 {
		return time.Time{}, errors.New("is not a time in seconds")
	}
	return time.Unix(int64(seconds), 0), nil
}
