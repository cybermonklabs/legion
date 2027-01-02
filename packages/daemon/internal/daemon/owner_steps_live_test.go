//go:build e2e

package daemon

import (
	"fmt"
	"time"
)

func (p *liveProof) check(name string, body func()) {
	p.t.Helper()
	started := time.Now()
	fmt.Printf("== %s\n", name)
	defer func() {
		if p.t.Failed() {
			fmt.Printf("FAIL %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	}()
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}
