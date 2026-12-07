package main

//ci:reads packages/envoy/scripts/testdata/audit-check/resources-* TestAuditResourceCapturedParsers and the gVisor capture tests parse the committed real captures and their provenance

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type procStatus struct {
	VmRSS, VmHWM, RssAnon, RssShmem int64
	Has                             map[string]bool
}

func parseAuditProcStatus(raw string) (procStatus, error) {
	p := procStatus{Has: map[string]bool{}}
	scanner := bufio.NewScanner(strings.NewReader(raw))
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), ":")
		if !ok {
			continue
		}
		var dst *int64
		switch key {
		case "VmRSS":
			dst = &p.VmRSS
		case "VmHWM":
			dst = &p.VmHWM
		case "RssAnon":
			dst = &p.RssAnon
		case "RssShmem":
			dst = &p.RssShmem
		default:
			continue
		}
		if p.Has[key] {
			return p, fmt.Errorf("duplicate proc field %s", key)
		}
		f := strings.Fields(value)
		if len(f) != 2 || f[1] != "kB" {
			return p, fmt.Errorf("invalid proc field %s", key)
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || n < 0 {
			return p, fmt.Errorf("invalid proc count %s", key)
		}
		*dst = n
		p.Has[key] = true
	}
	return p, scanner.Err()
}
func (p procStatus) needs(keys ...string) error {
	for _, key := range keys {
		if !p.Has[key] {
			return fmt.Errorf("kernel exposes no %s", key)
		}
	}
	return nil
}
func parseAuditClearRefs(raw string) bool { return strings.TrimSpace(raw) == "reset=0" }

type auditCgroup struct{ Memory, Swap, CPUQuota, CPUPeriod int64 }

func parseAuditCgroup(raw string) (auditCgroup, error) {
	var c auditCgroup
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != 3 {
		return c, errors.New("cgroup capture needs memory.max, memory.swap.max and cpu.max")
	}
	var err error
	c.Memory, err = strconv.ParseInt(strings.TrimSpace(lines[0]), 10, 64)
	if err != nil {
		return c, err
	}
	c.Swap, err = strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64)
	if err != nil {
		return c, err
	}
	cpu := strings.Fields(lines[2])
	if len(cpu) != 2 {
		return c, errors.New("invalid cpu.max")
	}
	c.CPUQuota, err = strconv.ParseInt(cpu[0], 10, 64)
	if err != nil {
		return c, err
	}
	c.CPUPeriod, err = strconv.ParseInt(cpu[1], 10, 64)
	return c, err
}

type auditPGLog struct {
	PID   uint32
	Bytes int64
	Kind  string
	At    time.Time
}

var auditTempLogPattern = regexp.MustCompile(`\[([0-9]+)\].*temporary file:.*size ([0-9]+)`)

func parseAuditPGLogs(raw string) ([]auditPGLog, error) {
	var out []auditPGLog
	total := regexp.MustCompile(`\[([0-9]+)\].*Grand total: ([0-9]+) bytes in [0-9]+ blocks;`)
	scanner := bufio.NewScanner(strings.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		m := auditTempLogPattern.FindStringSubmatch(line)
		kind := "temp"
		if m == nil {
			m = total.FindStringSubmatch(line)
			kind = "memory-contexts"
		}
		if m == nil {
			continue
		}
		pid, e := strconv.ParseUint(m[1], 10, 32)
		if e != nil {
			return nil, e
		}
		n, e := strconv.ParseInt(m[2], 10, 64)
		if e != nil {
			return nil, e
		}
		if len(line) < 27 {
			return nil, errors.New("resource log has no PostgreSQL timestamp")
		}
		at, e := time.Parse("2006-01-02 15:04:05.000 MST", line[:27])
		if e != nil {
			return nil, errors.New("resource log timestamp does not parse")
		}
		out = append(out, auditPGLog{PID: uint32(pid), Bytes: n, Kind: kind, At: at})
	}
	return out, scanner.Err()
}

type auditPGSetting struct{ Name, Setting, Unit string }

func parseAuditPGSettings(raw []byte) ([]auditPGSetting, error) {
	var rows []auditPGSetting
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if r.Name == "" || seen[r.Name] {
			return nil, errors.New("duplicate or unnamed PostgreSQL setting")
		}
		seen[r.Name] = true
	}
	return rows, nil
}

// Real captures are made before parsing, in the CI evidence directory. This record gives each
// fixture its command, time, exit code and hash. No supported-Linux output is manufactured here.
type auditCaptureProvenance struct {
	Command []string `json:"command"`
	At      string   `json:"at"`
	Exit    int      `json:"exit"`
	SHA256  string   `json:"sha256"`
	File    string   `json:"file"`
}

func TestAuditResourceProcCaptureRecognizesUnsupportedKernel(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "testdata", "audit-check", "resources-proc-status-gvisor.txt"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := parseAuditProcStatus(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !p.Has["VmRSS"] || p.needs("VmHWM") == nil {
		t.Fatalf("gVisor capture must expose VmRSS and lack VmHWM, got %+v", p)
	}
	if p.needs("RssAnon", "RssShmem") == nil {
		t.Fatal("gVisor capture unexpectedly has anonymous/shared fields")
	}
	raw, err = os.ReadFile(filepath.Join("..", "..", "scripts", "testdata", "audit-check", "resources-clear-refs-gvisor.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if parseAuditClearRefs(string(raw)) {
		t.Fatal("the actual refused clear_refs write was accepted as a reset")
	}
}

// The CI run calls this same parser on its first real command outputs, before any verdict. A
// retained capture set can be replayed by naming its directory; without it this test checks the
// real committed gVisor capture rather than inventing a Linux status or Docker inspection.
func TestAuditResourceCapturedParsers(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("AUDIT_RESOURCE_CAPTURE_DIR")
	if dir == "" {
		dir = filepath.Join("..", "..", "scripts", "testdata", "audit-check")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, entry := range entries {
		n := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(n, ".capture.json") {
			continue
		}
		meta, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		var p auditCaptureProvenance
		if err := json.Unmarshal(meta, &p); err != nil {
			t.Fatal(err)
		}
		if len(p.Command) == 0 || p.At == "" || p.File == "" || filepath.Base(p.File) != p.File {
			t.Fatalf("invalid provenance %s", n)
		}
		raw, err := os.ReadFile(filepath.Join(dir, p.File))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != p.SHA256 {
			t.Fatalf("capture hash differs: %s", p.File)
		}
		switch {
		case strings.Contains(p.File, "proc-status") || strings.Contains(p.File, "backend-status"):
			_, err = parseAuditProcStatus(string(raw))
		case strings.Contains(p.File, "pg-settings"):
			_, err = parseAuditPGSettings(raw)
		case strings.Contains(p.File, "cgroup"):
			_, err = parseAuditCgroup(string(raw))
		case strings.Contains(p.File, "pg-log"):
			_, err = parseAuditPGLogs(string(raw))
		case strings.HasSuffix(p.File, ".json"):
			var v any
			err = json.Unmarshal(raw, &v)
		default:
			continue
		}
		if err != nil {
			t.Fatalf("parse actual capture %s: %v", p.File, err)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no actual captured output was parsed")
	}
}

func TestAuditResourceProcParserRejectsDuplicateCapturedField(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "testdata", "audit-check", "resources-proc-status-gvisor.txt"))
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\nVmRSS:\t0 kB\n")...)
	if _, err := parseAuditProcStatus(string(raw)); err == nil {
		t.Fatal("duplicate VmRSS in a corrupted real capture was accepted")
	}
}
