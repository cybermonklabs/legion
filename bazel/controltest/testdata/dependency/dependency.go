// Package dependency stands for a third-party package that reads build tags.
package dependency

// The timetzdata tag changes the time package, so a link fails if this package was compiled
// against another build of it.
import _ "time"

// Tags holds each tag that this package was compiled with.
var Tags []string
