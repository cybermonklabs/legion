package bootprobe

import (
	"reflect"
	"strings"
	"testing"
)

func TestOverlaySharedStoreReportRequiresTypedCompleteVerdicts(t *testing.T) {
	want := map[string]bool{"/overlays/shared.yml": true, "/overlays/safe file.yml": false}
	line := OverlaySharedStoreLine(want)
	got, err := OverlaySharedStore("other output\n" + line + "\n" + OKPrefix + "\n")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("report = %v, %v, want %v", got, err, want)
	}
	for _, raw := range []string{
		"", "null", "[]", `{`, `{"/a":null}`, `{"/a":"safe"}`, `{"/a":0}`,
		`{"relative":false}`, `{"/a":false,"/a":true}`, `{"/a":false} trailing`,
	} {
		t.Run(raw, func(t *testing.T) {
			if files, err := OverlaySharedStore(overlaySharedStorePrefix + raw); err == nil || files != nil {
				t.Fatalf("%q = %v, %v, want unusable", raw, files, err)
			}
		})
	}
	if files, err := OverlaySharedStore(line + "\n" + line); err == nil || files != nil {
		t.Fatalf("duplicate = %v, %v", files, err)
	}
	if files, err := OverlaySharedStore(OKPrefix); err == nil || files != nil {
		t.Fatalf("absent = %v, %v", files, err)
	}
}

func TestOversizedOverlayReportCertifiesNothing(t *testing.T) {
	line := OverlaySharedStoreLine(map[string]bool{"/" + strings.Repeat("x", 64*1024): false})
	if len(line) > 48*1024 {
		t.Fatalf("report length = %d", len(line))
	}
	files, err := OverlaySharedStore(line)
	if err != nil || len(files) != 0 {
		t.Fatalf("oversized report = %v, %v, want no verdicts", files, err)
	}
}
