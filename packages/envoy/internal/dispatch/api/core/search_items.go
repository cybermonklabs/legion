package core

import (
	"time"
)

const SearchItemsWorkerGap = time.Second

const (
	SearchItemsWorkerRetry    = time.Second
	SearchItemsWorkerRetryMax = time.Minute
)
