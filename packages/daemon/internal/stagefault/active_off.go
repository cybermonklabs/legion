//go:build !legion_stagefault

package stagefault

// Active returns no fault reader in an ordinary daemon build.
func Active() *Seam { return nil }
