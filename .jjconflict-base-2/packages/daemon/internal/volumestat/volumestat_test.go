package volumestat

import (
	"runtime"
	"strings"
	"testing"
)

func TestReadAnswersOneReadingOfTheFilesystemItIsGiven(t *testing.T) {
	dir := t.TempDir()
	reading, err := Read(dir)
	if runtime.GOOS != "linux" {
		if err == nil {
			t.Fatalf("Read(%s) answered %+v on %s, want a refusal naming the platform", dir, reading, runtime.GOOS)
		}
		if !strings.Contains(err.Error(), runtime.GOOS) {
			t.Errorf("Read refused with %q, want the platform %q named in it", err, runtime.GOOS)
		}
		return
	}
	if err != nil {
		t.Fatalf("Read(%s): %v", dir, err)
	}
	if reading.SizeBytes == 0 {
		t.Fatalf("Read(%s) = %+v, want a filesystem of some size", dir, reading)
	}
	if reading.UsedBytes > reading.SizeBytes || reading.AvailableBytes > reading.SizeBytes {
		t.Errorf("Read(%s) = %+v, want used and available bytes each within the volume's size", dir, reading)
	}
}
