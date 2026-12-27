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

var systemUses = map[string]systemUse{
	"NewDeps":                             {8, "builds what the server's own work holds: the GitHub client's rate limits, which every process shares, the GitHub links of people, which are read before any viewer exists, and the importer that syncs the architecture of every project"},
	"Deps.systemWork":                     {3, "makes the Deps of a loop that serves no request"},
	"NewGateReader":                       {1, "the merge bot's reader of results, which serves no request"},
	"NewMergeBotTeller":                   {1, "the merge bot's comments, which serve no request"},
	"DeliveryRankCutover":                 {1, "a pass at start-up, which serves no request"},
<<<<<<< 05a4f6ee
	"RunIssueAskRepair":                   {1, "a periodic pass on a lease over the asks of every closed and reopened issue, which serves no request"},
	"runParentStatusRepairAtBoot":         {1, "a pass at start-up, which serves no request; its comment names no issue of another project"},
	"server.warmCommentLists":             {1, "fills the comment list cache at start-up, which serves no request: a request reads the list under its own viewer before it takes a cached row"},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"RepairIssueAsks":                     {1, "a pass at start-up, which serves no request"},
	"RepairParentStatuses":                {1, "a pass at start-up, which serves no request"},
=======
	"RunIssueAskRepair":                   {1, "a leased repair loop that serves no request"},
	"runParentStatusRepairAtBoot":         {1, "a pass at start-up, which serves no request"},
>>>>>>> origin/legion/i19-e812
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
<<<<<<< 05a4f6ee
	"systemLogRead":                       {1, "reads the whole log's identity, positions and replay bounds; emitted scoped rows are read again under the receiving request viewer"},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	"server.eventSeesUnknownReplySource":  {1, "answers only whether the supplied viewer sees every current project, to withhold copied reply text whose source cannot be identified"},
>>>>>>> origin/legion/i19-e812
	"server.feedEvents":                   {1, "reads positions of the whole event log, and events that it shows the socket only after its viewer is asked for each"},
	"server.viewerOf":                     {2, "resolves the caller's viewer, under which its statements then run, and reads whether an open tuple mark of its session must be worked off first"},
	"server.requestViewerOf":              {2, "whether there is a database to resolve the caller's viewer on"},
<<<<<<< 05a4f6ee
	"actorAnswer.finish":                  {1, "whether there is a database to resolve the caller's viewer before projecting session actors"},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	"actorAnswer.finish":                  {1, "whether there is a database to resolve the caller's viewer on"},
>>>>>>> origin/legion/i19-e812
	"server.documentSocketViewer":         {1, "whether there is a database to resolve the caller's viewer on"},
	"server.brokerTokenActor":             {2, "reads a person pod's Sandbox assignment during broker authentication, before any viewer exists"},
	"server.recordSessionToken":           {2, "records the session-person tie proved by a broker token during authentication, before any viewer exists"},
<<<<<<< 05a4f6ee
	"server.recordSessionUse":             {1, "records verified or writer-named session use apart from the request's transaction, without resolving or changing its content viewer"},
	"server.followSessionTuples":          {1, "asks privacy only for an open session mark, after the independent use commits"},
	"server.drainSessionTuples":           {1, "repairs a marked session's tuple keys in independent canonical step transactions before protected content"},
	"settleSessionTuples":                 {1, "removes request-write commit hooks and marks canonical session-tuple repair as system work"},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"server.recordProvenSession":          {1, "records a broker-proved session's immutable project tie during authentication, before any viewer exists"},
=======
	"server.recordSessionUse":             {1, "records a proven or writer-named session's immutable project and users before the request writes content"},
	"server.finishSessionUse":             {1, "reads whether an open tuple mark of a named session must be worked off before the request writes content"},
	"server.drainSessionTuples":           {1, "gives a marked session's graph tuples their present keys before the request reads or writes content"},
	"settleSessionTuples":                 {1, "runs the canonical tuple steps as the owner, each in a transaction of its own"},
>>>>>>> origin/legion/i19-e812
	"server.resolvePersonalToken":         {1, "whether there is a database to read the caller's token on"},
	"server.personalTokenActor":           {1, "whether there is a database to read the caller's token on"},
	"server.lookUpPersonalToken":          {1, "reads the caller's token and records its use, before any viewer exists"},
	"server.documentSocketStillReadsRoom": {2, "asks whether the socket's credential still reads the document's project, and answers that alone"},
	"server.documentRoomReads":            {2, "answers only whether the admission credential still reads the protected document row before outgoing socket bytes"},
	"listenerSessionAccess":               {1, "records authenticated listener credential use before acknowledgement and checks stored item visibility for the receiving registration"},
	"server.postRecipientAccess":          {1, "checks a stored post against its receiving registration without exposing that post to the sender"},
	"server.sendSystemFrame":              {2, "checks a stored definition against the writer session's receiving registration before the listener sends that session the side question"},
	"server.resumeSideQuestion":           {1, "owes a side question again where the check of its recipient failed, by its id and its claim's time alone, reading no content"},
	"server.recoverDefinitionRecord":      {1, "resolves what the person who asked sees now, under which the stopped Define's subject is then read"},
	"server.backgroundModelRecord":        {3, "reads whether anything is restricted and the subject's recorded project; the record itself is read under that project without a person or session exception"},
	"server.recordWritingCheck":           {2, "stores the record of a check of a person's writing, which no request reads"},
	"server.startGoingRun":                {1, "stores the frames and the ending of the card that its own request recorded, by the card's id, also once the asker no longer sees it; the card's searches and bodies are read under the asker's viewer"},
	"server.shortCardStop":                {1, "whether the request's own card ended or a newer card of the same person replaced it, in a project that this credential may not see: it answers that reason alone"},
	"server.holdShortCard":                {1, "the lease of a person's one running card, which every process shares and a timer renews beside the request, and which holds no content"},
	"server.asOfGate":                     {1, "reads the database's clock before the caller is resolved"},
	"server.getBlockSchema":               {1, "the types of the deployment, which each caller reads, a limited member and one with no credential among them"},
	"server.listLensKindsV2":              {1, "the types of the deployment, which each caller reads, a limited member and one with no credential among them"},
	"server.searchItemsReady":             {1, "checks the process-wide search_items fill status before serving a search"},
	"server.searchRead":                   {2, "reads which ranking the deployment's keyword search uses and which of its indexes are built, which is the same for every caller"},
	"server.sessionFillEnded":             {1, "answers only whether the fill of agent_sessions has ended, from a table that requests may not read"},
	"server.readPriorityShares":           {1, "reads the planner's statistics to choose a listing's statement, which pg_stats withholds from a role under row security; no answer shows them"},
	"server.insertSearchRecord":           {1, "stores a request's own search trace on the system pool after answering, so request RLS never blocks recording it"},
	"server.drainSearchItemsBeforeSearch": {1, "applies the queue of the search table, for every project, where no worker of the process does"},
	"server.storeTreesDetached":           {2, "stores display trees after requests finish; partition creation and cache writes are server work, while request reads keep their viewer"},
	"server.writeRecipients":              {1, "names everyone a write reached as the outbox recorded it, which a limited member's answer then narrows"},
<<<<<<< 05a4f6ee
	"server.eventSeesUnknownReplySource":  {1, "authoritatively checks whether an open viewer sees every project before exposing an unplaced reply quote"},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	"server.recordWritingCheck":           {2, "stores detached writing-check telemetry on the system store; it returns no stored row to the request"},
=======
	"server.recordWritingCheck":           {2, "stores detached writing-check telemetry on the system store; it returns no stored row to the request"},
	"server.recoverDefinitionRecord":      {1, "resolves the saved requesting person's current grants before rechecking the definition subject under the request pool"},
	"server.backgroundModelRecord":        {3, "checks for private projects or restricted members and reads only the subject's recorded project key to construct a subject-project-only viewer for reviewer.BuildRecord"},
>>>>>>> origin/legion/i19-e812
}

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
