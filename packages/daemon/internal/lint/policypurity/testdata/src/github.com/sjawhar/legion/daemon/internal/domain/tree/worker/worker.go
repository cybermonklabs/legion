package worker

import (
	"context"
	"time"
)

func work() {
	_ = context.Background()
	_ = time.Now()
	go func() {}()
}
