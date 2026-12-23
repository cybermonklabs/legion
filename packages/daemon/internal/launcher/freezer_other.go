//go:build !linux

package launcher

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

var errActorCgroup = errors.New("actor role cgroups need Linux")

func actorRoleNamespace(*syscall.SysProcAttr) {}

type roleCgroup struct{}

func ownCgroup() (string, error)                                    { return "", errActorCgroup }
func newRoleCgroup(string) (*roleCgroup, error)                     { return nil, errActorCgroup }
func (*roleCgroup) remove() error                                   { return errActorCgroup }
func (*roleCgroup) attach(*syscall.SysProcAttr) (*os.File, error)   { return nil, errActorCgroup }
func (*roleCgroup) setFrozen(context.Context, bool) error           { return errActorCgroup }
func (*roleCgroup) kill() error                                     { return errActorCgroup }
func (*roleCgroup) waitEvent(context.Context, string, string) error { return errActorCgroup }
func (*roleCgroup) watch(<-chan struct{})                           {}
func (*roleCgroup) sample(time.Time, map[int]uint64) (bool, error)  { return false, errActorCgroup }
func admissionPair() (*os.File, *os.File, error)                    { return nil, nil, errActorCgroup }
