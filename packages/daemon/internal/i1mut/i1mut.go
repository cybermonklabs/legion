package i1mut

import (
	"fmt"
	"os"
	"strconv"
	"sync"
)

var (
	active = func() int { n, err := strconv.Atoi(os.Getenv("I1_MUT")); if err != nil { return -1 }; return n }()
	hitTo  = os.Getenv("I1_HIT")
	mu     sync.Mutex
	seen   = map[int]bool{}
)

func C(n int, v bool) bool {
	if v && hitTo != "" {
		mu.Lock()
		if !seen[n] {
			seen[n] = true
			if f, err := os.OpenFile(hitTo, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				fmt.Fprintf(f, "%d\n", n)
				f.Close()
			}
		}
		mu.Unlock()
	}
	if n == active {
		return false
	}
	return v
}
