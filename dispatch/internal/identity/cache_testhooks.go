//go:build testhooks

package identity

// ForgetAll drops every entry. A browser suite's reset calls it on every process once it has
// emptied the database (the document quiesce test hook): the reset deletes every person and session
// and puts a login's session generation back to 0, which nothing outside a test does, so an entry
// from before it would refuse each cookie the next row signs in with as older than its own
// generation, and name people the reset removed. A read that began before the drop keeps nothing.
func (c *Cache) ForgetAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drops++
	c.order.Init()
	clear(c.entries)
	clear(c.tokenHashes)
}
