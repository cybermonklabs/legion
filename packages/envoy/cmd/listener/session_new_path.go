package main

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/sessionpath"
)

const newPathLookEvery = 5 * time.Minute

type newPathLooks struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (l *newPathLooks) recent(string, time.Time) bool { return false }

func (m *sessionDelivery) lookAtNewPath(context.Context, string, sessionpath.Told) sessionpath.There {
	return sessionpath.NothingThere
}
