// Package testopen tells a test whether the code it ran opened a path, from Linux's own record of
// each open (inotify's IN_OPEN), whether or not a read of the path then succeeds. It is public,
// rather than under internal/, so the daemon imports the one body through its replace of the Envoy
// module, as it does testwait. Watch exists on Linux alone.
package testopen
