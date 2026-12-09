package main

// repositoryWarningCache is the per-listener repository lookup cache.
type repositoryWarningCache struct{}

func (c *repositoryWarningCache) len() int { return 0 }
