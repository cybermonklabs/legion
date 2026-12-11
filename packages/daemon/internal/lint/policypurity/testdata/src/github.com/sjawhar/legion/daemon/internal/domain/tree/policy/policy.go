package policy

import (
	"context" // want ".+"
	"crypto/rand" // want ".+"
	"database/sql" // want ".+"
	randold "math/rand" // want ".+"
	randv2 "math/rand/v2" // want ".+"
	"net/http" // want ".+"
	"os" // want ".+"
	"os/exec" // want ".+"
	"sync" // want ".+"
	"sync/atomic" // want ".+"
	"syscall" // want ".+"
	"time"
	"unsafe" // want ".+"

	"example.com/foreign" // want ".+"
	"github.com/sjawhar/legion/daemon/internal/domain/ask/policy" // want ".+"
	"github.com/sjawhar/legion/daemon/internal/domain/tree/policy/sub" // want ".+"
	"github.com/sjawhar/legion/daemon/internal/domain/repos/store" // want ".+"
)

var (
	_ = context.Background
	_ = rand.Reader
	_ = sql.ErrNoRows
	_ = randold.Int
	_ = randv2.Int
	_ = http.MethodGet
	_ = os.Args
	_ = exec.Command
	_ sync.Mutex
	_ atomic.Int64
	_ syscall.Errno
	_ unsafe.Pointer
	_ = foreign.Value
	_ = policyask.Value
	_ = sub.Value
	_ = store.Value
)

func impure() {
	_ = time.Now() // want ".+"
	_ = time.Since(time.Time{}) // want ".+"
	_ = time.Until(time.Time{}) // want ".+"
	time.Sleep(0) // want ".+"
	_ = time.After(0) // want ".+"
	_ = time.Tick(1) // want ".+"
	_ = time.NewTimer(0) // want ".+"
	_ = time.NewTicker(1) // want ".+"
	go func() {}() // want ".+"
}
