// Package settingnames holds the names of the broker settings, with nothing else attached, so
// that code reading one name pulls in no other Envoy package. It imports none, and
// imports_test.go proves it.
//
// Its readers are inside this module: Go's internal rule limits them to
// github.com/cybermonklabs/legion/packages/envoy/..., and Bazel's visibility to //packages/envoy:__subpackages__. No
// package reads it today; A3 wires natscallout to it. A check in another repository cannot
// import this package at all and names the setting's string itself.
package settingnames

// NativeSessionExpiry is BROKER_NATIVE_SESSION_EXPIRY, the session expiry budget. It carries each
// of seven terms once, as a key and a Go duration separated by spaces:
//
//	horizon=6s freshness=0s skew=0s quantum=1s authtimeout=2s scheduling=1s jitter=3s
//
// With the setting absent, the broker starts, admits no session of the native profile, and decides
// a legacy-profile session with its 10-minute life. A present setting that does not parse refuses
// the start.
const NativeSessionExpiry = "BROKER_NATIVE_SESSION_EXPIRY"
