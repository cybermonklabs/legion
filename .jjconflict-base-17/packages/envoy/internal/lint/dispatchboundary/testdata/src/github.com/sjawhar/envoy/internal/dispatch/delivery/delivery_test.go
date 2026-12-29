package delivery

import (
	b "github.com/sjawhar/envoy/internal/bus"
	_ "github.com/sjawhar/envoy/internal/githubrepo/githubrepotest"
)

var _ = (*b.Client).JS
