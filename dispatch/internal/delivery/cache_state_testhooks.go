//go:build testhooks

package delivery

import "fmt"

// CacheState prints the default branches that c holds.
func (c *Branches) CacheState() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("branches=%+v", c.known)
}

// CacheState prints the holds that c holds and how many reads completed.
func (c *CommitPullReads) CacheState() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("holds=%+v completions=%d", c.holds, c.completions)
}
