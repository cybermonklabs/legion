//go:build testhooks

package storetest

import (
	"os"

	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
)

func init() {
	advisorystore.RecordTo(os.Getenv(advisorystore.RecordEnv))
}
