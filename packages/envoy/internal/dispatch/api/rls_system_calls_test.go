package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type systemUse struct {
	uses int
	why  string
}

// systemUses lists each function of this package that uses the system store, or marks a context as
// the server's own work, with how often it does and why it may: a statement it sends there reads
// past every policy.
var systemUses = map[string]systemUse{
	"NewDeps":                             {7, "builds what the server's own work holds: the GitHub client's rate limits, which every process shares, the GitHub links of people, which are read before any viewer exists, and the importer that syncs the architecture of every project"},
	"Deps.systemWork":                     {3, "makes the Deps of a loop that serves no request"},
	"NewGateReader":                       {1, "the merge bot's reader of results, which serves no request"},
	"NewMergeBotTeller":                   {1, "the merge bot's comments, which serve no request"},
	"DeliveryRankCutover":                 {1, "a pass at start-up, which serves no request"},
	"RepairIssueAsks":                     {1, "a pass at start-up, which serves no request"},
	"RepairParentStatuses":                {1, "a pass at start-up, which serves no request"},
	"register":                            {3, "marks the server's lifetime, on which its hubs and its detached work run"},
	"asSystemWork":                        {1, "marks a loop that cmd/dispatch runs (Background)"},
	"server.background":                   {4, "marks each loop that cmd/dispatch runs (Background)"},
	"server.relayIntent":                  {1, "the outbox relays a delivery that a write committed, for every recipient"},
	"server.renewRequestKey":              {1, "renews the lease of a keyed write on a timer beside the request, by its key alone"},
	"newDeliveryHub":                      {1, "one listening connection for every open page"},
	"eventStreamRelay.startLocked":        {1, "one listening connection for every subscriber"},
	"testHookFanout.dial":                 {1, "one listening connection for the test hooks"},
	"server.horizon":                      {2, "the event log's safe horizon, one for every reader, which holds no content"},
	"server.eventLogUnbrokenThrough":      {1, "a position in the whole event log: an id that the caller does not see is no gap in it"},
	"systemLogRead":                       {1, "reads the whole log's identity, positions and replay bounds; emitted scoped rows are read again under the receiving request viewer"},
	"server.feedEvents":                   {1, "reads positions of the whole event log, and events that it shows the socket only after its viewer is asked for each"},
	"server.eventSeesUnknownReplySource":  {1, "asks whether the caller sees every project, which a caller that a policy hides a project from could not tell"},
	"server.searchCoverage":               {1, "asks whether the caller sees every project, which a caller that a policy hides a project from could not tell"},
	"server.viewerOf":                     {1, "resolves the caller's viewer, under which its statements then run"},
	"server.requestViewerOf":              {2, "whether there is a database to resolve the caller's viewer on"},
	"server.documentSocketViewer":         {1, "whether there is a database to resolve the caller's viewer on"},
	"server.brokerTokenActor":             {2, "reads a person pod's Sandbox assignment during broker authentication, before any viewer exists"},
	"server.recordSessionToken":           {2, "records the session-person tie proved by a broker token during authentication, before any viewer exists"},
	"server.resolvePersonalToken":         {1, "whether there is a database to read the caller's token on"},
	"server.personalTokenActor":           {1, "whether there is a database to read the caller's token on"},
	"server.lookUpPersonalToken":          {2, "reads the caller's token and records its use, before any viewer exists"},
	"server.documentSocketStillReadsRoom": {2, "asks whether the socket's credential still reads the document's project, and answers that alone"},
	"server.documentRoomReads":            {2, "answers only whether the admission credential still reads the protected document row before outgoing socket bytes"},
	"listenerSessionAccess":               {1, "records authenticated listener credential use before acknowledgement and checks stored item visibility for the receiving registration"},
	"server.postRecipientAccess":          {1, "checks a stored post against its receiving registration without exposing that post to the sender"},
	"server.asOfGate":                     {1, "reads the database's clock before the caller is resolved"},
	"server.getBlockSchema":               {1, "the types of the deployment, which each caller reads, a limited member and one with no credential among them"},
	"server.listLensKindsV2":              {1, "the types of the deployment, which each caller reads, a limited member and one with no credential among them"},
	"server.drainSearchItemsBeforeSearch": {1, "applies the queue of the search table, for every project, where no worker of the process does"},
	"server.systemPool":                   {3, "the privacy state of a project and a store's acknowledgement of it, for a store that must be told of a private project it does not see"},
	"server.storeTreesDetached":           {2, "stores display trees after requests finish; partition creation and cache writes are server work, while request reads keep their viewer"},
	"server.writeRecipients":              {1, "names everyone a write reached as the outbox recorded it, which a limited member's answer then narrows"},
}

// TestTheAPIsSystemCallsAreTheListedOnes: a function of this package that uses the system store is
// in systemUses, which says why. A statement of a request belongs on Deps.Store.
func TestTheAPIsSystemCallsAreTheListedOnes(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	fset := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			function, isFunction := decl.(*ast.FuncDecl)
			if !isFunction {
				continue
			}
			ast.Inspect(function, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.SelectorExpr:
					if slices.Contains([]string{"System", "systemWork", "WithSystemWork"}, node.Sel.Name) {
						found[functionName(function)]++
					}
				case *ast.CallExpr:
					if called, ok := node.Fun.(*ast.Ident); ok && called.Name == "asSystemWork" {
						found[functionName(function)]++
					}
				}
				return true
			})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if listed := systemUses[name]; listed.uses != found[name] {
			t.Errorf("%s uses the system store %d times, and systemUses lists %d: send a request's statement on Deps.Store, or list why it reads past every policy", name, found[name], listed.uses)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(systemUses)) {
		if found[name] == 0 {
			t.Errorf("systemUses lists %s, which does not use the system store", name)
		}
	}
}

func functionName(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + function.Name.Name
	}
	return function.Name.Name
}
