package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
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
				"`DISPATCH_OPEN_DOCUMENTS_LIMIT` sets that limit. " +
				"At startup, `dispatch: document rooms' limits` logs `open_documents_limit_bytes`, whether that setting " +
				"gave it, what a document is charged before and after its load, `max_doc_connections` " +
				"and `read_budget_bytes`. No Dispatch setting sets the cold-read cache budget directly. " +
				fmt.Sprintf("The budget is 1/%d of `GOMEMLIMIT`, with a minimum of %g MiB and a maximum of %g GiB. Without that setting, the budget is %g MiB.",
					docs.ColdReadBudgetDivisor, docs.ColdReadBudgetMin/float64(1<<20), docs.ColdReadBudgetMax/float64(1<<30), docs.ColdReadBudgetDefault/float64(1<<20))},
		{Name: "DISPATCH_OPEN_DOCUMENTS_LIMIT", Required: "no", Integer: positiveInteger,
			Default: fmt.Sprintf("1/%d of the process's memory limit, or `%d` (%g GiB) where no memory limit is known",
				docs.OpenDocumentsShare, docs.OpenDocumentsUnknownMemory, docs.OpenDocumentsUnknownMemory/float64(1<<30)),
			Description: "Bytes of memory that one process's open documents may be charged. A positive integer. " +
				"Dispatch charges a document for the memory it holds, so leave this unset unless pages are refused " +
				"as busy while the process has memory to spare. Keep it well under the process's memory limit: before " +
				"a collection, the heap can grow to twice what the documents hold. At the limit, the process closes open " +
				"documents that nothing uses. A page that opens another document then gets 4503 `DOC_BUSY` until there " +
				"is space. An agent's write, a save and a page that joins an open document are never refused. `/debug/vars` " +
				"shows `charged_bytes` and `limit_bytes` under `dispatch_rooms`."},
		{Name: "GOMEMLIMIT", Default: fmt.Sprintf("%d%% of the container's memory limit, or none where no such limit is known", memorybudget.GoLimitPercent), Required: "no",
			Description: "The memory at which the Go runtime starts to collect harder, in the runtime's own form, such as " +
				"`18GiB`; `off` sets none. A value here is also the process's memory limit, which the caches and the open " +
				"documents take their shares of. Without it, they take them of the container's memory limit. At startup, " +
				"`dispatch: memory limits` logs both as `go_memory_limit_bytes` and `memory_bytes`."},
	},
})
