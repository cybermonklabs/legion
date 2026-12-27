package bus

import "testing"

// NamedBuild reads the build a connection name ends with, before a trailing privacy-required, in the
// two forms this repository's programs and plugins write, and no build from a name that cannot be
// read.
func TestNamedBuildReadsTheBuildAConnectionNameEndsWith(t *testing.T) {
	t.Parallel()
	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	for _, row := range []struct{ name, connection, want string }{
		{"an empty name", "", ""},
		{"a name with no build", "envoy-listener pod-1", ""},
		{"a build last", "envoy-listener pod-1 listener-protocol@1 " + build, build},
		{"a build before privacy-required", "envoy-listener pod-1 " + build + PrivacyRequiredSuffix, build},
		{"privacy-required and no build", "envoy-listener pod-1" + PrivacyRequiredSuffix, ""},
		{"a build alone", build, build},
		{"a build that is not last", build + " envoy-listener", ""},
		{"a short commit", "envoy-listener legion@0123456", ""},
		{"an upper-case commit", "envoy-listener legion@0123456789ABCDEF0123456789ABCDEF01234567", ""},
		{"a plugin's build", "omp-ses_1 @sjawhar/pi-envoy@21.0.0", "@sjawhar/pi-envoy@21.0.0"},
		{"another package's build", "omp-ses_1 @sjawhar/other@21.0.0", ""},
		{"a control character", "envoy-listener\tpod-1 " + build, ""},
		{"a newline after the build", "envoy-listener " + build + "\n", ""},
		{"invalid UTF-8", "envoy-listener \xff " + build, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := NamedBuild(row.connection); got != row.want {
				t.Fatalf("NamedBuild(%q) = %q, want %q", row.connection, got, row.want)
			}
		})
	}
}

// AtListenerProtocolFloor holds for one readable marker at the floor or above it, and for no other
// name.
func TestAtListenerProtocolFloorNeedsOneReadableMarkerAtTheFloor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		want bool
	}{
		{"envoy-listener " + ListenerProtocolMarker(ListenerProtocolFloor), true},
		{"envoy-listener " + ListenerProtocolMarker(ListenerProtocolFloor+1), true},
		{"envoy-listener " + ListenerProtocolMarker(ListenerProtocolBelowFloor), false},
		{"envoy-listener", false},
		{"", false},
		{"envoy-listener " + ListenerProtocolPrefix + "one", false},
		{"envoy-listener " + ListenerProtocolMarker(ListenerProtocolFloor) + " " + ListenerProtocolMarker(ListenerProtocolFloor), false},
		{"envoy-listener\n" + ListenerProtocolMarker(ListenerProtocolFloor), false},
	} {
		if got := AtListenerProtocolFloor(row.name); got != row.want {
			t.Errorf("AtListenerProtocolFloor(%q) = %v, want %v", row.name, got, row.want)
		}
	}
}
