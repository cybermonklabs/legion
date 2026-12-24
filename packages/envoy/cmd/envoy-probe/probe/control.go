package probe

import (
	"fmt"
	"time"
)

func (p *Probe) PauseSends(paused bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paused = paused
}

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

func (p *Probe) ReleasePaths(names []string) error {
	indexes, err := pathIndexes(names)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, path := range indexes {
		p.holdPath[path] = false
		for _, m := range p.paths[path].pending {
			if m.held != nil && m.holdTimer == nil {
				p.release(m)
			}
		}
	}
	return nil
}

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

func (p *Probe) ClaimRole() error {
	p.passes.Lock()
	defer p.passes.Unlock()
	p.mu.Lock()
	p.wantRole = true
	p.mu.Unlock()
	return p.claimRole(p.ctx)
}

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
