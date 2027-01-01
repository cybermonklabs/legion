package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

var wrapServedForTest func(http.Handler) http.Handler

var shapeAgentForTest func(*goingagent.Agent)
