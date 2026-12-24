package launcher

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func readActorGuest(ctx context.Context, cfg *Config) error {
	if !cfg.Actor {
		return nil
	}
	metadata := cfg.ActorMetadataDir
	if metadata == "" {
		metadata = "/run/ate"
	}
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(metadata, name))
		if err != nil {
			return "", fmt.Errorf("read the guest actor's %s: %w", name, err)
		}
		v := strings.TrimSpace(string(b))
		if v == "" {
			return "", fmt.Errorf("the guest actor's %s is empty", name)
		}
		return v, nil
	}
	name, err := read("actor-name")
	if err != nil {
		return err
	}
	uid, err := read("actor-uid")
	if err != nil {
		return err
	}
	if (cfg.Sandbox != "" && cfg.Sandbox != name) || (cfg.PodUID != "" && cfg.PodUID != uid) {
		return errors.New("configured launcher identity does not match the guest actor")
	}
	cfg.Sandbox, cfg.PodUID = name, uid
	cfg.ActorActivation = func() (string, error) { return read("activation-uid") }
	volume := cfg.Workspace
	if volume == "" {
		volume = "/legion"
	}
	cfg.Workspace = volume
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		b, err := os.ReadFile(filepath.Join(volume, ".legion", "start-token"))
		if err == nil {
			token := strings.TrimSpace(string(b))
			decoded, err := base64.RawURLEncoding.DecodeString(token)
			if err != nil || len(decoded) != 32 {
				return errors.New("the guest actor's start token is malformed")
			}
			cfg.actorToken = token
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read the guest actor's start token: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
