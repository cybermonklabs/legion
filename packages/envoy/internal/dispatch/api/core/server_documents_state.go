package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type ServerDocumentsState struct {
	UnguardedReplacements     *metrics.Counter `json:"-" dispatch:"private"`
	DocumentRepairs           *metrics.Counter `json:"-" dispatch:"private"`
	UnguardedFileReplacements *metrics.Counter `json:"-" dispatch:"private"`
}
