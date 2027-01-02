//go:build testhooks

package apitest

import (
	"bytes"
)

var EventStreamsAsked = map[string]string{
	"a definition's": "/definitions/{id}",
	"a rewrite's":    "/asks/{id}/rewrite",
	"a definition's, at its replaced address":   "/definitions/{id}/stream",
	"a rewrite's, at its replaced address":      "/asks/{id}/rewrites/stream",
	"an answer's":                               "/going-requests/{id}/stream",
	"a quiet command run's":                     "/going-runs/{id}/events",
	"an answer's, at its own address":           "/assistant-runs/{id}",
	"a quiet command run's, at its own address": "/assistant-runs/{id}",
}

type StartedSink struct {
	*GoingStreamSink
	Started    chan struct{}
	Wrote      func()
	HeaderHeld bool
	Unflushed  bytes.Buffer
}

func (s *StartedSink) WriteHeader(int) {
	s.HeaderHeld = true
	close(s.Started)
}

func (s *StartedSink) Write(p []byte) (int, error) {
	defer s.Wrote()
	return s.Unflushed.Write(p)
}

func (s *StartedSink) Flush() {
	s.HeaderHeld = false
	_, _ = s.Unflushed.WriteTo(s.GoingStreamSink)
	s.GoingStreamSink.Flush()
}
