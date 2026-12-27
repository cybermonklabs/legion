package shimwire

import (
	"reflect"
	"strings"
	"testing"
)

func TestAnOlderLaunchersHelloNamingItsLeakCheckPinIsTakenAsItsBareHello(t *testing.T) {
	const bare = `{"type":"launcher_hello","token":"launcher-token","sandbox":"legion-legion-legion-208","role":"tester","podUid":"pod-1","launcherId":"launcher-1"}`
	want := LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "launcher-1"}
	for name, line := range map[string]string{
		"a pin not installed":          strings.TrimSuffix(bare, "}") + `,"leakCheckTag":"leak-check-v15"}`,
		"a pin installed":              strings.TrimSuffix(bare, "}") + `,"leakCheckTag":"leak-check-v15","leakCheckInstalled":true}`,
		"an install that names no pin": strings.TrimSuffix(bare, "}") + `,"leakCheckInstalled":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			decoded, err := Decode([]byte(line))
			if err != nil {
				t.Fatalf("Decode(%s): %v", line, err)
			}
			if !reflect.DeepEqual(decoded, want) {
				t.Fatalf("Decode(%s) = %#v, want %#v", line, decoded, want)
			}
			if err := decoded.(LauncherHello).Validate(); err != nil {
				t.Fatalf("the hello %s was refused: %v", line, err)
			}
		})
	}
}
