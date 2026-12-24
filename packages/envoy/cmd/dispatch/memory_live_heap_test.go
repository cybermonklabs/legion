//go:build memory

package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

var liveHeapServerEnv = []string{
	"GOGC=25",
	"GODEBUG=gctrace=1,gcstoptheworld=1",
}

func (p *memoryServer) tryLiveHeapAboveIdle(during func() error) (heapBounds, error) {
	if err := p.refuseWriter(); err != nil {
		return heapBounds{}, err
	}
	opened := time.Now()
	idle, beforeIdleMarker, err := p.tryCollect()
	if err != nil {
		return heapBounds{}, err
	}
	operationErr := during()
	last, _, err := p.tryCollect()
	if err != nil {
		return heapBounds{}, errors.Join(operationErr, err)
	}
	var bounds heapBounds
	finalGC := fmt.Sprintf("gc %d @", last.number)
	err = waitForMemory(p.waitCtx, p.testName, "the final collection's trace", func() (string, bool, error) {
		window := p.outputFrom(beforeIdleMarker)
		if !strings.Contains(window, finalGC) {
			return "", false, nil
		}
		if err := noBlockIndexPass(window, opened); err != nil {
			return "", true, err
		}
		var err error
		bounds, err = liveHeapFromTrace(idle, last, window)
		return "", true, err
	})
	return bounds, errors.Join(operationErr, err)
}

func recordColdLiveEdit(t *testing.T, name string, answer response, held int64) {
	t.Helper()
	t.Logf("%s: a cold one-word edit answered %d, %d MiB of live heap above idle", name, answer.status, held>>20)
	if answer.status != http.StatusOK {
		t.Errorf("%s: a cold one-word edit answered %d %.300s, want 200", name, answer.status, answer.body)
	}
}
