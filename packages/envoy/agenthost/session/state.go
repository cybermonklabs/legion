package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/sjawhar/envoy/agenthost/abi"
)

type asked struct {
	Topics  []string           `json:"topics,omitempty"`
	Leaving []string           `json:"leaving,omitempty"`
	Refused []abi.TopicRefusal `json:"refused,omitempty"`
}

type roleRecord struct {
	Role     string `json:"role"`
	Session  string `json:"session_id"`
	Instance string `json:"client_instance_id,omitempty"`
	Epoch    uint64 `json:"holder_epoch,omitempty"`
}

type leftRole struct {
	Role     string `json:"role"`
	Session  string `json:"session_id"`
	Instance string `json:"left_by,omitempty"`
	Epoch    uint64 `json:"holder_epoch,omitempty"`
	Until    int64  `json:"until,omitempty"`
}

func (role roleRecord) left() leftRole {
	return leftRole{Role: role.Role, Session: role.Session, Instance: role.Instance, Epoch: role.Epoch}
}

func load[T any](path string) (T, error) {
	var zero T
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		return zero, err
	}
	return value, nil
}

func save[T any](path string, value T) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".envoy-*.new")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(value)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func (r *Registrar) askedFile() string {
	return filepath.Join(r.config.StateDir, "envoy-asked-"+r.registration.SessionID+".json")
}

func (r *Registrar) roleFile() string {
	return filepath.Join(r.config.StateDir, "roles", r.registration.SessionID+".json")
}

func (r *Registrar) leftFile() string {
	return filepath.Join(r.config.StateDir, "roles", r.registration.SessionID+".left.json")
}

func (r *Registrar) changeAsked(edit func(*asked)) error {
	next := asked{Topics: slices.Clone(r.asked.Topics), Leaving: slices.Clone(r.asked.Leaving), Refused: slices.Clone(r.asked.Refused)}
	edit(&next)
	if err := save(r.askedFile(), next); err != nil {
		return err
	}
	r.asked = next
	return nil
}

func (r *Registrar) saveRole(next roleRecord) error {
	if next.Role == "" {
		onDisk, err := load[roleRecord](r.roleFile())
		if err != nil {
			return err
		}
		if onDisk == r.held {
			if err := os.Remove(r.roleFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	} else if err := save(r.roleFile(), next); err != nil {
		return err
	}
	r.held = next
	return nil
}

func (r *Registrar) saveLeft(next []leftRole) error {
	if next == nil {
		next = []leftRole{}
	}
	if err := save(r.leftFile(), next); err != nil {
		return err
	}
	r.left = next
	return nil
}
