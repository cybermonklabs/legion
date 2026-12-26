// Package settingnames holds the names of the broker settings that the hub's session and
// management work reads, so a reader of a name needs no other Envoy package. It imports none, and
// imports_test.go proves it.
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
