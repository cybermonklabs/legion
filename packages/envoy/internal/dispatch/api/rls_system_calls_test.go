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
	"NewDeps":                             {8, "builds what the server's own work holds: the GitHub client's rate limits, which every process shares, the GitHub links of people, which are read before any viewer exists, and the importer that syncs the architecture of every project"},
	"Deps.systemWork":                     {3, "makes the Deps of a loop that serves no request"},
	"NewGateReader":                       {1, "the merge bot's reader of results, which serves no request"},
	"NewMergeBotTeller":                   {1, "the merge bot's comments, which serve no request"},
	"DeliveryRankCutover":                 {1, "a pass at start-up, which serves no request"},
	"RunIssueAskRepair":                   {1, "a periodic pass on a lease over the asks of every closed and reopened issue, which serves no request"},
	"runParentStatusRepairAtBoot":         {1, "a pass at start-up, which serves no request; its comment names no issue of another project"},
	"server.warmCommentLists":             {1, "fills the comment list cache at start-up, which serves no request: a request reads the list under its own viewer before it takes a cached row"},
	"register":                            {3, "marks the server's lifetime, on which its hubs and its detached work run"},
	"asSystemWork":                        {1, "marks a loop that cmd/dispatch runs (Background)"},
	"server.background":                   {4, "marks each loop that cmd/dispatch runs (Background)"},
	"server.listenAgentAtItsDirectory":    {1, "the lifetime of the server's own agent process, which works the runs of every person: a call that reads or writes a run's content first asks what the run's person sees, and its reads run the routes under that person's viewer"},
	"AgentListener.storeContext":          {1, "ends, parks or frees a run by its lease for the server's own agent process, also once the run's person no longer sees it, and answers none of its content"},
	"server.relayIntent":                  {1, "the outbox relays a delivery that a write committed, for every recipient"},
	"server.renewRequestKey":              {1, "renews the lease of a keyed write on a timer beside the request, by its key alone"},
	"newDeliveryHub":                      {1, "one listening connection for every open page"},
	"eventStreamRelay.startLocked":        {1, "one listening connection for every subscriber"},
	"testHookFanout.dial":                 {1, "one listening connection for the test hooks"},
	"server.horizon":                      {2, "the event log's safe horizon, one for every reader, which holds no content"},
	"server.eventLogUnbrokenThrough":      {1, "a position in the whole event log: an id that the caller does not see is no gap in it"},
	"systemLogRead":                       {1, "reads the whole log's identity, positions and replay bounds; emitted scoped rows are read again under the receiving request viewer"},
	"server.feedEvents":                   {1, "reads positions of the whole event log, and events that it shows the socket only after its viewer is asked for each"},
	"server.readDeliveryInputs":           {1, "reads the projects' keys, the keys that decide who sees a session and the issues of pull requests, for every live delivery view at once and also of what a view leaves out: the hub only compares them with those that a body was made from, and sends none of them"},
	"server.eventSeesUnknownReplySource":  {1, "asks whether the caller sees every project, which a caller that a policy hides a project from could not tell"},
	"server.socketSeesEveryProject":       {1, "asks whether the socket's viewer sees every project, which a viewer that a policy hides a project from could not tell"},
	"server.viewerOf":                     {2, "resolves the caller's viewer, under which its statements then run, once its session's tuple keys follow the session"},
	"server.requestViewerOf":              {2, "whether there is a database to resolve the caller's viewer on"},
	"server.documentSocketViewer":         {1, "whether there is a database to resolve the caller's viewer on"},
	"server.brokerTokenActor":             {2, "reads a person pod's Sandbox assignment during broker authentication, before any viewer exists"},
	"server.recordSessionToken":           {2, "records the session-person tie proved by a broker token during authentication, before any viewer exists"},
	"server.recordSessionUse":             {1, "records verified or writer-named session use apart from the request's transaction, without resolving or changing its content viewer"},
	"server.finishSessionUse":             {1, "whether the deployment is public, before a recorded session's tuple keys are finished"},
	"server.drainSessionTuples":           {1, "finishes the stored keys of a session's graph tuples by its id alone, reading no content"},
	"settleSessionTuples":                 {1, "finishes the stored keys of a session's graph tuples by its id alone, reading no content"},
	"server.resolvePersonalToken":         {1, "whether there is a database to read the caller's token on"},
	"server.personalTokenActor":           {1, "whether there is a database to read the caller's token on"},
	"server.lookUpPersonalToken":          {1, "reads the caller's token and records its use, before any viewer exists"},
	"server.documentSocketStillReadsRoom": {2, "asks whether the socket's credential still reads the document's project, and answers that alone"},
	"server.documentRoomReads":            {2, "answers only whether the admission credential still reads the protected document row before outgoing socket bytes"},
	"listenerSessionAccess":               {1, "records authenticated listener credential use before acknowledgement and checks stored item visibility for the receiving registration"},
	"server.postRecipientAccess":          {1, "checks a stored post against its receiving registration without exposing that post to the sender"},
	"server.receivingSessionReads":        {2, "checks a stored ask or definition against the writer session's receiving registration before that session is sent the side question"},
	"server.resumeSideQuestion":           {1, "owes a side question again where the check of its recipient failed, by its id and its claim's time alone, reading no content"},
	"server.recoverDefinitionRecord":      {1, "resolves what the person who asked sees now, under which the stopped Define's subject is then read"},
	"server.backgroundModelRecord":        {2, "reads whether anything is restricted and the project of the subject's issue or document; the record itself is read under that project without a person or session exception"},
	"server.recordWritingCheck":           {1, "stores the record of a check of a person's writing, which no request reads"},
	"server.startGoingRun":                {1, "stores the frames and the ending of the card that its own request recorded, by the card's id, also once the asker no longer sees it; the card's searches and bodies are read under the asker's viewer"},
	"server.shortCardStop":                {1, "whether the request's own card ended or a newer card of the same person replaced it, in a project that this credential may not see: it answers that reason alone"},
	"server.holdShortCard":                {1, "the lease of a person's one running card, which every process shares and a timer renews beside the request, and which holds no content"},
	"server.asOfGate":                     {1, "reads the database's clock before the caller is resolved"},
	"server.getBlockSchema":               {2, "the deployment's types, lens catalogue and display trees are public metadata, also for a caller with no credential"},
	"server.listLensKindsV2":              {2, "the deployment's lens catalogue and its display trees are public metadata, also for a caller with no credential"},
	"server.searchRead":                   {2, "which ranking the boot settled on and which search indexes are built, one answer for every search, which holds no content"},
	"server.drainSearchItemsBeforeSearch": {1, "applies the queue of the search table, for every project, where no worker of the process does"},
	"server.searchItemsReady":             {1, "whether the fill of the search table has ended, one fact for every project, in a table that no request reads"},
	"server.readPriorityShares":           {1, "reads the planner's statistics of the stored priorities, which PostgreSQL shows to no role that row security holds, to choose which of two equal reads runs"},
	"server.insertSearchRecord":           {1, "stores the record of a search once its handler has answered, which no request may insert; a request reads the records under their own policy"},
	"server.storeTreesDetached":           {2, "stores display trees after requests finish; partition creation and cache writes are server work, while request reads keep their viewer"},
	"server.writeRecipients":              {1, "names everyone a write reached as the outbox recorded it, which a limited member's answer then narrows"},
	"actorAnswer.finish":                  {1, "whether there is a database to resolve the reader on, before the session actors of a held answer are hidden"},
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
