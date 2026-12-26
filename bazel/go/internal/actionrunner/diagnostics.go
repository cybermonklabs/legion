package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

const (
	filesystemSampleInterval  = 250 * time.Millisecond
	filesystemSampleAttempts  = 14400
	filesystemSampleRetention = 16
	remainingTreeEntries      = 4096
	remainingTreeBatch        = 32
	remainingTreeDepth        = 32
	remainingTreeDuration     = 250 * time.Millisecond
	coverageReportBytes       = 8192
)

var errFilesystemUnavailable = errors.New("filesystem diagnostics unavailable")

type filesystemReading struct {
	device          uint64
	filesystemType  uint64
	blockSize       uint64
	freeBlocks      uint64
	availableBlocks uint64
	freeInodes      uint64
}

type filesystemSample struct {
	at      time.Time
	reading filesystemReading
	failure string
}

type filesystemHistory struct {
	samples          [filesystemSampleRetention]filesystemSample
	next             int
	retained         int
	attempts         int
	successes        int
	failures         int
	unavailable      bool
	exhausted        bool
	minimumFree      filesystemSample
	minimumAvailable filesystemSample
	minimumInodes    filesystemSample
}

func (h *filesystemHistory) record(at time.Time, reading filesystemReading, err error) {
	if h.attempts == filesystemSampleAttempts {
		h.exhausted = true
		return
	}
	sample := filesystemSample{at: at, reading: reading}
	h.attempts++
	if err != nil {
		h.failures++
		sample.failure = diagnosticError(err)
		h.unavailable = h.unavailable || errors.Is(err, errFilesystemUnavailable)
	} else {
		if h.successes == 0 || reading.freeBlocks < h.minimumFree.reading.freeBlocks {
			h.minimumFree = sample
		}
		if h.successes == 0 || reading.availableBlocks < h.minimumAvailable.reading.availableBlocks {
			h.minimumAvailable = sample
		}
		if h.successes == 0 || reading.freeInodes < h.minimumInodes.reading.freeInodes {
			h.minimumInodes = sample
		}
		h.successes++
	}
	h.samples[h.next] = sample
	h.next = (h.next + 1) % len(h.samples)
	if h.retained < len(h.samples) {
		h.retained++
	}
	if h.attempts == filesystemSampleAttempts {
		h.exhausted = true
	}
}

type filesystemSampler struct {
	stopRequest chan struct{}
	done        chan struct{}
	history     filesystemHistory
}

func startFilesystemSampler(root *os.File) *filesystemSampler {
	s := &filesystemSampler{stopRequest: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(filesystemSampleInterval)
		defer ticker.Stop()
		for {
			at := time.Now()
			reading, err := readFilesystem(root)
			s.history.record(at, reading, err)
			if s.history.exhausted || s.history.unavailable {
				return
			}
			select {
			case <-s.stopRequest:
				return
			case <-ticker.C:
			}
		}
	}()
	return s
}

func (s *filesystemSampler) stop() {
	select {
	case <-s.stopRequest:
	default:
		close(s.stopRequest)
	}
	<-s.done
}

type coverageObservation struct {
	temporary string
	root      *os.File
	openError error
	sampler   *filesystemSampler
}

func startCoverageObservation(temporary string) *coverageObservation {
	root, err := openDiagnosticRoot(temporary)
	o := &coverageObservation{temporary: temporary, root: root, openError: err}
	if err == nil {
		o.sampler = startFilesystemSampler(root)
	}
	return o
}

func (o *coverageObservation) finish(runError error, output io.Writer) {
	if o.sampler != nil {
		o.sampler.stop()
	}
	if o.root != nil {
		defer o.root.Close()
	}
	if runError != nil {
		o.report(output)
	}
}

func diagnosticError(err error) string {
	switch {
	case errors.Is(err, errFilesystemUnavailable):
		return "unavailable"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	default:
		return "io_error"
	}
}

type censusIssue uint16

const (
	censusEntryLimit censusIssue = 1 << iota
	censusDepthLimit
	censusTimeLimit
	censusMetadataError
	censusReadError
	censusUnavailable
	censusFilesystemBoundary
)

type treeSubtotal struct {
	entries        uint64
	files          uint64
	directories    uint64
	logicalBytes   uint64
	allocatedBytes uint64
}

type remainingTree struct {
	totals     [5]treeSubtotal
	visited    int
	symlinks   int
	special    int
	boundaries int
	errors     int
	issues     censusIssue
}

type diagnosticMetadata struct {
	mode           os.FileMode
	device         uint64
	logicalBytes   uint64
	allocatedBytes uint64
}

func collectRemainingTree(root *os.File, now func() time.Time) remainingTree {
	var result remainingTree
	deadline := now().Add(remainingTreeDuration)
	if root == nil {
		result.issues = censusUnavailable
		return result
	}
	metadata, err := readDiagnosticMetadata(root)
	if err != nil {
		result.metadataError(err)
		return result
	}
	result.walk(root, metadata.device, 0, 4, deadline, now)
	result.stopped(deadline, now)
	return result
}

func (r *remainingTree) metadataError(err error) {
	r.errors++
	r.issues |= censusMetadataError
	if errors.Is(err, errFilesystemUnavailable) {
		r.issues |= censusUnavailable
	}
}

func (r *remainingTree) stopped(deadline time.Time, now func() time.Time) bool {
	if r.visited >= remainingTreeEntries {
		r.issues |= censusEntryLimit
		return true
	}
	if !now().Before(deadline) {
		r.issues |= censusTimeLimit
		return true
	}
	return false
}

func (r *remainingTree) walk(dir *os.File, device uint64, depth, group int, deadline time.Time, now func() time.Time) {
	if depth >= remainingTreeDepth {
		r.issues |= censusDepthLimit
		return
	}
	for {
		if r.stopped(deadline, now) {
			return
		}
		batch := min(remainingTreeBatch, remainingTreeEntries-r.visited)
		entries, readErr := dir.ReadDir(batch)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			r.errors++
			r.issues |= censusReadError
		}
		for _, entry := range entries {
			if r.stopped(deadline, now) {
				return
			}
			r.visited++
			entryGroup := group
			if depth == 0 {
				switch entry.Name() {
				case "src":
					entryGroup = 0
				case "cache":
					entryGroup = 1
				case "modcache":
					entryGroup = 2
				case "gopath":
					entryGroup = 3
				default:
					entryGroup = 4
				}
			}
			r.visit(dir, entry.Name(), device, depth, entryGroup, deadline, now)
		}
		if readErr != nil {
			return
		}
	}
}

func (r *remainingTree) visit(parent *os.File, name string, device uint64, depth, group int, deadline time.Time, now func() time.Time) {
	entry, err := openDiagnosticEntry(parent, name)
	if err != nil {
		r.metadataError(err)
		return
	}
	defer entry.Close()
	metadata, err := readDiagnosticMetadata(entry)
	if err != nil {
		r.metadataError(err)
		return
	}
	if metadata.mode&os.ModeSymlink != 0 {
		r.symlinks++
		return
	}
	if metadata.device != device {
		r.boundaries++
		r.issues |= censusFilesystemBoundary
		return
	}
	total := &r.totals[group]
	total.entries++
	total.allocatedBytes += metadata.allocatedBytes
	switch {
	case metadata.mode.IsRegular():
		total.files++
		total.logicalBytes += metadata.logicalBytes
	case metadata.mode.IsDir():
		total.directories++
		if r.stopped(deadline, now) {
			return
		}
		dir, err := openDiagnosticDirectory(entry)
		if err != nil {
			r.metadataError(err)
			return
		}
		defer dir.Close()
		r.walk(dir, device, depth+1, group, deadline, now)
	default:
		r.special++
	}
}

type coverageReport struct {
	data      [coverageReportBytes]byte
	used      int
	truncated bool
}

const coverageReportTruncated = "incomplete=output_limit\n"

func (r *coverageReport) Write(p []byte) (int, error) {
	available := len(r.data) - len(coverageReportTruncated) - r.used
	if len(p) > available {
		r.truncated = true
	}
	r.used += copy(r.data[r.used:r.used+max(0, available)], p)
	return len(p), nil
}

func (r *coverageReport) quoted(value string) {
	r.Write([]byte{'"'})
	for _, ch := range value {
		if r.truncated {
			return
		}
		var encoded [16]byte
		quoted := strconv.AppendQuoteRune(encoded[:0], ch)
		if ch == '\'' {
			r.Write([]byte{'\''})
		} else if ch == '"' {
			r.Write([]byte{'\\', '"'})
		} else {
			r.Write(quoted[1 : len(quoted)-1])
		}
	}
	r.Write([]byte{'"', '\n'})
}

func (r *coverageReport) flush(output io.Writer) {
	if r.truncated {
		r.used += copy(r.data[r.used:], coverageReportTruncated)
	}
	output.Write(r.data[:r.used])
}

func (o *coverageObservation) report(output io.Writer) {
	var report coverageReport
	fmt.Fprintln(&report, "coverage filesystem observations (remaining tree, not peak; nested totals; no symlink or filesystem-boundary traversal)")
	fmt.Fprint(&report, "temporary_tree=")
	report.quoted(o.temporary)
	fmt.Fprintln(&report, "limits: interval_ms=250 attempts=14400 retained=16 entries=4096 batch=32 depth=32 census_ms=250 report_bytes=8192")
	fmt.Fprintln(&report, "census deadline is cooperative; filesystem calls and sampler join are not preemptible")
	fmt.Fprintln(&report, "sampling can miss spikes; child cleanup can remove work; host consumers are unknown")
	if o.openError != nil {
		fmt.Fprintf(&report, "filesystem unavailable: root=%s\n", diagnosticError(o.openError))
	}
	if o.sampler == nil {
		fmt.Fprintln(&report, "samples unavailable")
	} else {
		h := &o.sampler.history
		fmt.Fprintf(&report, "samples attempts=%d successful=%d errors=%d retained=%d exhausted=%t unavailable=%t\n", h.attempts, h.successes, h.failures, h.retained, h.exhausted, h.unavailable)
		if h.successes > 0 {
			writeFilesystemSample(&report, "minimum_free_blocks", h.minimumFree)
			writeFilesystemSample(&report, "minimum_available_blocks", h.minimumAvailable)
			writeFilesystemSample(&report, "minimum_free_inodes", h.minimumInodes)
		} else {
			fmt.Fprintln(&report, "filesystem identity and minima unavailable")
		}
		for i := range h.retained {
			index := (h.next - h.retained + i + len(h.samples)) % len(h.samples)
			writeFilesystemSample(&report, "sample", h.samples[index])
		}
	}
	census := collectRemainingTree(o.root, time.Now)
	fmt.Fprintf(&report, "remaining_tree entries=%d partial=%t errors=%d symlinks_skipped=%d special=%d filesystem_boundaries=%d\n", census.visited, census.issues != 0, census.errors, census.symlinks, census.special, census.boundaries)
	for _, issue := range []struct {
		flag censusIssue
		name string
	}{
		{censusEntryLimit, "entry_limit"},
		{censusDepthLimit, "depth_limit"},
		{censusTimeLimit, "time_limit"},
		{censusMetadataError, "metadata_error"},
		{censusReadError, "directory_read_error"},
		{censusUnavailable, "unavailable"},
		{censusFilesystemBoundary, "filesystem_boundary"},
	} {
		if census.issues&issue.flag != 0 {
			fmt.Fprintf(&report, "incomplete=%s\n", issue.name)
		}
	}
	for i, name := range [...]string{"src", "cache", "modcache", "gopath", "other"} {
		total := census.totals[i]
		fmt.Fprintf(&report, "remaining_subtotal=%s nested=true entries=%d files=%d directories=%d logical_file_bytes=%d allocated_bytes=%d\n", name, total.entries, total.files, total.directories, total.logicalBytes, total.allocatedBytes)
	}
	report.flush(output)
}

func writeFilesystemSample(output io.Writer, label string, sample filesystemSample) {
	if sample.failure != "" {
		fmt.Fprintf(output, "%s at=%s error=%s\n", label, sample.at.UTC().Format(time.RFC3339Nano), sample.failure)
		return
	}
	r := sample.reading
	fmt.Fprintf(output, "%s at=%s device=%d filesystem_type=%#x block_bytes=%d free_blocks=%d available_blocks=%d free_inodes=%d\n", label, sample.at.UTC().Format(time.RFC3339Nano), r.device, r.filesystemType, r.blockSize, r.freeBlocks, r.availableBlocks, r.freeInodes)
}
