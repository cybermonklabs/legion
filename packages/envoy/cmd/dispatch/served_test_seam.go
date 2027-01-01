package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

var wrapServedForTest func(http.Handler) http.Handler

var wrapAgentWireForTest func(goingagent.Wire) goingagent.Wire

var shapeAgentForTest func(*goingagent.Agent)
