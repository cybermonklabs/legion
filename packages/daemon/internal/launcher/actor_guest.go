package launcher

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func readActorGuest(cfg *Config) error {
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
	return nil
}
