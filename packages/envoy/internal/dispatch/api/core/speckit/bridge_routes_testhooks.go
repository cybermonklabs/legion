//go:build testhooks

package speckit

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ErrNoRequestViewerForTest = ErrNoRequestViewer

var ErrViewerCallerMismatchForTest = errViewerCallerMismatch

var SnapshotViewerOfForTest = SnapshotViewerOf
