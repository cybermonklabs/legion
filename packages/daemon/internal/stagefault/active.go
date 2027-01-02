//go:build legion_stagefault

package stagefault

import "sync/atomic"

var active atomic.Pointer[Seam]

// SetActive installs the fault file reader for one staging daemon process.
func SetActive(seam *Seam) { active.Store(seam) }

// Active returns the staging daemon's fault file reader, if configured.
func Active() *Seam { return active.Load() }
