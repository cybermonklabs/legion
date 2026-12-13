package probe

import (
	"fmt"
	"time"
)

// The probe's control: the operations the observation build's control server answers
// (cmd/envoy-probe's clock_observation.go, README.md "The observation build"), which stop and
// hold what a test of the probe, or a harness of a deployment, needs stopped at a moment it
// chooses. The normal build serves no control and calls none of them.

// PauseSends stops the sends while paused is true: each interval passes on the probe's clock with
// no send, and each path's last send stays where it was. Once resumed, the next interval sends.
func (p *Probe) PauseSends(paused bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paused = paused
}

// HoldPaths holds the frames of each path names unanswered and unrecorded from now on: a frame of
// a message of the path still awaited is kept, the newest copy of each message in place of the
// older, until ReleasePaths. Copies of messages already received are answered and counted as
// ever.
func (p *Probe) HoldPaths(names []string) error {
	indexes, err := pathIndexes(names)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, path := range indexes {
		p.holdPath[path] = true
	}
	return nil
}

// ReleasePaths ends the hold of each path names: the newest copy of each message HoldPaths held
// is answered received, then done, and its receipt is recorded now, on the probe's clock. A copy
// held to an age (HoldNextReceipt) stays held until its age.
func (p *Probe) ReleasePaths(names []string) error {
	indexes, err := pathIndexes(names)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, path := range indexes {
		p.holdPath[path] = false
		// A release completes its message, which leaves pending: a deletion during range is safe.
		for _, m := range p.paths[path].pending {
			if m.held != nil && m.holdTimer == nil {
				p.release(m)
			}
		}
	}
	return nil
}

// HoldNextReceipt holds the next receipt of the path name names: the first frame of a message of
// the path still awaited that comes from now on is kept unanswered, with every later copy of that
// message, until the message is age old on the probe's clock, when the newest copy is answered
// received, then done, and the receipt recorded at that moment.
func (p *Probe) HoldNextReceipt(name string, age time.Duration) error {
	path, err := pathIndex(name)
	if err != nil {
		return err
	}
	if age <= 0 {
		return fmt.Errorf("a receipt is held to an age above zero, not %s", age)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holdNext[path] = age
	return nil
}

// ReleaseRole frees the session's claim of its role through the listener, as the client instance
// the claim names, and claims it again at no heartbeat until ClaimRole: the role's messages then
// reach no session of the probe's.
func (p *Probe) ReleaseRole() error {
	p.passes.Lock()
	defer p.passes.Unlock()
	p.mu.Lock()
	wantRole := p.wantRole
	p.wantRole = false
	p.mu.Unlock()
	if err := p.releaseRole(p.ctx); err != nil {
		p.mu.Lock()
		p.wantRole = wantRole
		p.mu.Unlock()
		return err
	}
	p.mu.Lock()
	p.claimed = false
	p.mu.Unlock()
	return nil
}

// ClaimRole claims the role for the session again through the listener.
func (p *Probe) ClaimRole() error {
	p.passes.Lock()
	defer p.passes.Unlock()
	p.mu.Lock()
	p.wantRole = true
	p.mu.Unlock()
	return p.claimRole(p.ctx)
}

// pathIndexes is the index in paths of each of names.
func pathIndexes(names []string) ([]int, error) {
	if len(names) == 0 {
		return nil, errUnknownPath
	}
	indexes := make([]int, 0, len(names))
	for _, name := range names {
		path, err := pathIndex(name)
		if err != nil {
			return nil, err
		}
		indexes = append(indexes, path)
	}
	return indexes, nil
}
