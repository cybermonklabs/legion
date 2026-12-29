//go:build race

package dependency

func init() { Tags = append(Tags, "race") }
