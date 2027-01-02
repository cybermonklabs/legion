package store_test

import (
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func init() { store.SetServerTemplateForTest(storetest.ServerTemplate) }
