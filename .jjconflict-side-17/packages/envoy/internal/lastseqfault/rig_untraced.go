//go:build !odatrace

package lastseqfault

// Rig is a run's three servers, which only a build with the hooked nats-server (-tags odatrace)
// starts. A build without the tag holds a case's vocabulary and the judge alone, and a Case's
// callbacks name this empty Rig there.
type Rig struct{}
