//go:build testhooks

package callerfixture

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func watchQuietDocuments(atEnd func(func()), database *store.Store, served *api.ServerForTest, documents *docs.Service) {
	testserver.AddQuietServer(atEnd, database, &testserver.QuietServer{Served: served, Documents: documents})
}
