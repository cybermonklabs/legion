//go:build unix

package catchuptest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/catchup"
)

type chainReading struct {
	rows    []catchup.ChainRow
	version uint64
}

// Chains supplies typed chain pages without declaring a stand-in for the role service's wire.
type Chains struct {
	mu         sync.Mutex
	readings   map[string]chainReading
	failures   map[string]map[int]error
	PageSize   int
	BeforePage func(context.Context, string, string)
}

func NewChains() *Chains {
	return &Chains{readings: map[string]chainReading{}, failures: map[string]map[int]error{}}
}

func (c *Chains) Set(sid string, rows ...catchup.ChainRow) {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.readings[sid]
	c.readings[sid] = chainReading{rows: slices.Clone(rows), version: old.version + 1}
}

func (c *Chains) FailPage(sid string, offset int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failures[sid] == nil {
		c.failures[sid] = map[int]error{}
	}
	c.failures[sid][offset] = err
}

func (c *Chains) ReadChain(ctx context.Context, sid, continuation string) (catchup.ChainPage, error) {
	if c.BeforePage != nil {
		c.BeforePage(ctx, sid, continuation)
	}
	if err := ctx.Err(); err != nil {
		return catchup.ChainPage{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	reading := c.readings[sid]
	offset := 0
	if continuation != "" {
		versionText, offsetText, ok := strings.Cut(continuation, ":")
		version, err := strconv.ParseUint(versionText, 10, 64)
		var offsetErr error
		offset, offsetErr = strconv.Atoi(offsetText)
		if !ok || err != nil || offsetErr != nil || offset < 0 {
			return catchup.ChainPage{}, fmt.Errorf("invalid test continuation %q", continuation)
		}
		if version != reading.version {
			return catchup.ChainPage{Restart: true}, nil
		}
	}
	if err := c.failures[sid][offset]; err != nil {
		return catchup.ChainPage{}, err
	}
	end := len(reading.rows)
	if c.PageSize > 0 {
		end = min(end, offset+c.PageSize)
	}
	if offset > end {
		return catchup.ChainPage{}, fmt.Errorf("test continuation offset %d past %d", offset, end)
	}
	page := catchup.ChainPage{Rows: slices.Clone(reading.rows[offset:end])}
	if end < len(reading.rows) {
		page.Continuation = fmt.Sprintf("%d:%d", reading.version, end)
	}
	return page, nil
}
