package main

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

var _ = declareSettingGroup(settingGroup{
	Order: 31,
	Settings: []setting{
		{Name: "DISPATCH_MAX_DOC_CONNECTIONS", Default: "`1000`", Required: "no", Integer: positiveInteger,
			Description: "Most socket connections to document rooms the server holds at once. A positive integer." +
				" The limit is per process. Admission reserves a connection before loading the room. It counts open " +
				"connections and connections reserved by pending sockets. One more document socket opens and closes at " +
				"once with 4503 `DOC_BUSY`: the page says that Dispatch is busy, and connects by itself once a " +
				"connection leaves. A page over the limit on the memory of open documents gets the same answer. " +
				fmt.Sprintf("No Dispatch setting changes that limit: it is 1/%d of the process's memory limit, or %g GiB where no memory limit is known. ",
					docs.OpenDocumentsShare, docs.OpenDocumentsUnknownMemory/float64(1<<30)) +
				"At startup, `dispatch: document rooms' limits` logs `open_documents_limit_bytes`, `max_doc_connections` " +
				"and `read_budget_bytes`. No Dispatch setting sets the cold-read cache budget directly. " +
				fmt.Sprintf("The budget is 1/%d of the Go memory limit, with a minimum of %g MiB and a maximum of %g GiB. Without a Go memory limit, the budget is %g MiB.",
					docs.ColdReadBudgetDivisor, docs.ColdReadBudgetMin/float64(1<<20), docs.ColdReadBudgetMax/float64(1<<30), docs.ColdReadBudgetDefault/float64(1<<20))},
	},
})
