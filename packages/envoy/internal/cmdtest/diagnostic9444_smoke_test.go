//go:build diagnostic9444smoke

package cmdtest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestDiagnostic9444CaptureConcurrency(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "output-*.log")
	if err != nil {
		t.Fatal(err)
	}
	output := &LockedBuffer{}
	capture := &diagnostic9444Writer{file: file, output: output}
	const writers, writes = 8, 100
	body := []byte(strings.Repeat("complete stdout and stderr bytes\n", 80))
	var pending sync.WaitGroup
	for range writers {
		pending.Go(func() {
			for range writes {
				if n, err := capture.Write(body); err != nil || n != len(body) {
					t.Errorf("capture write = %d, %v", n, err)
				}
			}
		})
	}
	pending.Wait()
	diagnostic9444Close(capture)
	captured, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	want := int64(writers * writes * len(body))
	if int64(len(captured)) != want || capture.expected != want || capture.written != want || capture.failure != "" {
		t.Fatalf("capture bytes=%d expected=%d written=%d want=%d error=%q", len(captured), capture.expected, capture.written, want, capture.failure)
	}
	if string(captured) != output.String() {
		t.Fatal("concurrent capture bytes differ from the test's normal output")
	}
}

func TestDiagnostic9444CaptureErrorReceipt(t *testing.T) {
	directory := t.TempDir()
	file, err := os.CreateTemp(directory, "closed-output-*.log")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	receipts, err := os.CreateTemp(directory, "receipts-*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	output := &LockedBuffer{}
	capture := &diagnostic9444Writer{file: file, receipts: receipts, output: output, test: t.Name(), id: "error-control"}
	const body = "the normal test output still receives this after capture failure\n"
	if n, err := capture.Write([]byte(body)); err != nil || n != len(body) || output.String() != body {
		t.Fatalf("normal output changed after capture failure: n=%d error=%v output=%q", n, err, output.String())
	}
	diagnostic9444Child("exited", &exec.Cmd{Path: os.Args[0]}, capture)
	written, err := os.ReadFile(receipts.Name())
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		CaptureError string `json:"capture_error"`
		Expected     int64  `json:"capture_expected"`
		Written      int64  `json:"capture_written"`
		Output       string `json:"output"`
	}
	if err := json.Unmarshal(written, &receipt); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(receipt.CaptureError, "capture write failed") || receipt.Expected != int64(len(body)) || receipt.Written != 0 || receipt.Output != filepath.Base(file.Name()) {
		t.Fatalf("capture error was not retained in the exit receipt: %s", written)
	}
}
