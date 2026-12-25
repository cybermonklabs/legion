package authreplicas

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// CompareStatus is GitHub's answer to a comparison of base...head.
type CompareStatus string

// The two answers by which head holds every commit of base.
const (
	Ahead     CompareStatus = "ahead"
	Identical CompareStatus = "identical"
)

// Release reads the builds of this repository.
type Release interface {
	// Revisions is the org.opencontainers.image.revision label of each platform of image, which is
	// pinned by digest: one for a single image, "" for a platform that carries none.
	Revisions(ctx context.Context, image string) ([]string, error)
	// Compare is GitHub's comparison of base...head.
	Compare(ctx context.Context, base, head string) (CompareStatus, error)
}

// ErrNoFloor is a floor that names no commit, by which no build of the auth service is shown.
var ErrNoFloor = errors.New("names no commit, so no build of the auth service is shown to be at or after it")

// FloorGate decides whether every auth replica that can answer the hub is of a floor's build or a
// later one. Its Check is a holdrecord.Config's PausedConsumersGate for the paused-consumer floor.
type FloorGate struct {
	// Input is the command's input that gives Floor, which every refusal names.
	Input string
	// Floor is the full id of the first commit whose build passes.
	Floor   string
	Reader  Reader
	Release Release
}

// RefusedReplicaSet is a ReplicaSet with a pod whose build is not shown to be at or after the
// floor, and why.
type RefusedReplicaSet struct {
	ReplicaSet ReplicaSet
	Err        error
}

// FloorError names each ReplicaSet that a build from before the floor may run.
type FloorError struct {
	Input, Floor string
	Refused      []RefusedReplicaSet
}

func (e *FloorError) Error() string {
	named := make([]string, len(e.Refused))
	for i, refused := range e.Refused {
		named[i] = fmt.Sprintf("%s: %v", refused.ReplicaSet, refused.Err)
	}
	return fmt.Sprintf("not every auth ReplicaSet is shown to run %s %s or later: %s", e.Input, e.Floor, strings.Join(named, "; "))
}

func (e *FloorError) Unwrap() []error {
	errs := make([]error, len(e.Refused))
	for i, refused := range e.Refused {
		errs[i] = refused.Err
	}
	return errs
}

var (
	// fullCommit refuses a branch or a tag, which GitHub compares as wherever it points now.
	fullCommit   = regexp.MustCompile(`\A[0-9a-f]{40}\z`)
	digestPinned = regexp.MustCompile(`\A[!-~]+@sha256:[0-9a-f]{64}\z`)
)

// CheckFloor refuses a floor, given by input, that is no full commit id. It reads nothing else, so a
// command asks it before it takes a hold.
func CheckFloor(input, floor string) error {
	switch {
	case floor == "":
		return fmt.Errorf("%s %w", input, ErrNoFloor)
	case !fullCommit.MatchString(floor):
		return fmt.Errorf("%s %q is no full commit id, 40 lower-case hex digits", input, floor)
	}
	return nil
}

// Check passes only where each ReplicaSet that has a pod at either of the Reader's reads runs
// images whose every revision GitHub compares as the floor or ahead of it, and each auth
// Deployment has such a ReplicaSet.
func (g FloorGate) Check(ctx context.Context) error {
	if err := CheckFloor(g.Input, g.Floor); err != nil {
		return err
	}
	sets, err := g.Reader.Read(ctx)
	if err != nil {
		return err
	}
	runs := make(map[Deployment]bool, len(g.Reader.Deployments))
	var refused []RefusedReplicaSet
	for _, set := range sets {
		if !set.Runs {
			continue
		}
		runs[set.Deployment] = true
		if err := g.atOrAfterFloor(ctx, set); err != nil {
			refused = append(refused, RefusedReplicaSet{ReplicaSet: set, Err: err})
		}
	}
	if len(refused) > 0 {
		return &FloorError{Input: g.Input, Floor: g.Floor, Refused: refused}
	}
	for _, d := range g.Reader.Deployments {
		if !runs[d] {
			return fmt.Errorf("no ReplicaSet of the auth Deployment %s has a pod, so its build is not shown", d)
		}
	}
	return nil
}

func (g FloorGate) atOrAfterFloor(ctx context.Context, set ReplicaSet) error {
	if len(set.Images) == 0 {
		return errors.New("its pod template names no image")
	}
	for _, image := range set.Images {
		if !digestPinned.MatchString(image) {
			return fmt.Errorf("its image %q is not pinned by digest", image)
		}
		revisions, err := g.Release.Revisions(ctx, image)
		if err != nil {
			return fmt.Errorf("read the revision of its image %s: %w", image, err)
		}
		if len(revisions) == 0 {
			return fmt.Errorf("its image %s names no revision", image)
		}
		for _, revision := range revisions {
			if !fullCommit.MatchString(revision) {
				return fmt.Errorf("its image %s names the revision %q, which is no full commit id", image, revision)
			}
			status, err := g.Release.Compare(ctx, revision, g.Floor)
			if err != nil {
				return fmt.Errorf("compare its image %s's revision %s with the floor: %w", image, revision, err)
			}
			if status != Ahead && status != Identical {
				return fmt.Errorf("its image %s is of revision %s, which GitHub compares with the floor as %q", image, revision, status)
			}
		}
	}
	return nil
}
