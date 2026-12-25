package api

import (
	"errors"
	"io"
	"net/http"
	"net/netip"
	"runtime/metrics"
	"runtime/pprof"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
)

const (
	heapProfileCooldown         = 3 * time.Second
	heapProfileWriteTimeout     = 5 * time.Second
	heapProfileMinHeadroom      = 512 << 20
	heapProfileEncodingOverhead = 16 << 20
	heapProfileEncodingFactor   = 4
	heapProfileMaxBytes         = 4 << 20
)

type heapProfileInputs struct {
	readHeadroom func() (uint64, bool)
	readBuckets  func() (uint64, bool)
	write        func(io.Writer) error
}

func (inputs heapProfileInputs) withDefaults() heapProfileInputs {
	if inputs.readHeadroom == nil {
		inputs.readHeadroom = memoryguard.SelfMemoryHeadroom
	}
	if inputs.readBuckets == nil {
		inputs.readBuckets = profilingBucketBytes
	}
	if inputs.write == nil {
		inputs.write = pprof.WriteHeapProfile
	}
	return inputs
}

func profilingBucketBytes() (uint64, bool) {
	samples := [...]metrics.Sample{{Name: "/memory/classes/profiling/buckets:bytes"}}
	metrics.Read(samples[:])
	value := samples[0].Value
	if value.Kind() != metrics.KindUint64 {
		return 0, false
	}
	return value.Uint64(), true
}

func (s *server) heapProfile(w http.ResponseWriter, r *http.Request) {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !peer.Addr().Unmap().IsLoopback() {
		s.refuse(w, r, http.StatusForbidden, "heap profile requires a loopback socket peer")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		s.refuse(w, r, http.StatusMethodNotAllowed, "heap profile requires GET")
		return
	}
	if r.ProtoMajor == 1 && r.ContentLength != 0 {
		w.Header().Set("Connection", "close")
	}
	if !s.heapProfileMu.TryLock() {
		s.refuse(w, r, http.StatusTooManyRequests, "heap profile capture in progress")
		return
	}
	defer s.heapProfileMu.Unlock()

	started := s.now()
	if started.Before(s.nextHeapProfileAt) {
		s.refuse(w, r, http.StatusTooManyRequests, "heap profile attempts must start at least three seconds apart")
		return
	}
	s.nextHeapProfileAt = started.Add(heapProfileCooldown)

	headroom, ok := s.heapProfileInputs.readHeadroom()
	if !ok || headroom < heapProfileMinHeadroom {
		s.refuse(w, r, http.StatusServiceUnavailable, "heap profile requires at least 512 MiB of verified memory cgroup headroom")
		return
	}
	surplus := headroom - heapProfileMinHeadroom
	buckets, ok := s.heapProfileInputs.readBuckets()
	if !ok || surplus < heapProfileEncodingOverhead ||
		buckets > (surplus-heapProfileEncodingOverhead)/heapProfileEncodingFactor {
		s.refuse(w, r, http.StatusServiceUnavailable, "heap profile requires a verified runtime profiling bucket size that fits the encoding budget above the memory reserve")
		return
	}

	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(heapProfileWriteTimeout)); err != nil {
		s.refuse(w, r, http.StatusServiceUnavailable, "heap profile requires a socket write deadline")
		return
	}
	defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()

	var profile heapProfileBuffer
	err = s.heapProfileInputs.write(&profile)
	status, body := http.StatusOK, profile.bytes
	if profile.oversized || err != nil {
		message := errHeapProfileTooLarge.Error()
		if !profile.oversized {
			s.log.WarnContext(r.Context(), "encode heap profile", "error", err)
			message = "heap profile encoding failed"
		}
		refusal := &heldAnswer{header: w.Header()}
		s.refuse(refusal, r, http.StatusServiceUnavailable, message)
		status, body = refusal.status, refusal.body.Bytes()
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		s.log.WarnContext(r.Context(), "write heap profile response", "error", err)
		return
	}
	if err := controller.Flush(); err != nil {
		s.log.WarnContext(r.Context(), "flush heap profile response", "error", err)
	}
}

var errHeapProfileTooLarge = errors.New("heap profile exceeds 4 MiB")

type heapProfileBuffer struct {
	bytes     []byte
	oversized bool
}

func (b *heapProfileBuffer) Write(p []byte) (int, error) {
	if b.oversized || len(p) > heapProfileMaxBytes-len(b.bytes) {
		b.oversized = true
		return 0, errHeapProfileTooLarge
	}
	if size := len(b.bytes) + len(p); size > cap(b.bytes) {
		grown := make([]byte, len(b.bytes), min(heapProfileMaxBytes, max(size, 2*cap(b.bytes))))
		copy(grown, b.bytes)
		b.bytes = grown
	}
	b.bytes = append(b.bytes, p...)
	return len(p), nil
}
