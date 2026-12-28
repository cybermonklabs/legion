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
	"RunIssueAskRepair":                   {1, "a leased repair loop that serves no request"},
	"runParentStatusRepairAtBoot":         {1, "a pass at start-up, which serves no request"},
	"register":                            {3, "marks the server's lifetime, on which its hubs and its detached work run"},
	"server.refreshSocketAccess":          {1, "asks whether anything is private or anyone limited, once for every open socket, and answers that alone"},
	"asSystemWork":                        {1, "marks a loop that cmd/dispatch runs (Background)"},
	"server.background":                   {4, "marks each loop that cmd/dispatch runs (Background)"},
	"server.relayIntent":                  {1, "the outbox relays a delivery that a write committed, for every recipient"},
	"server.renewRequestKey":              {1, "renews the lease of a keyed write on a timer beside the request, by its key alone"},
	"newDeliveryHub":                      {1, "one listening connection for every open page"},
	"eventStreamRelay.startLocked":        {1, "one listening connection for every subscriber"},
	"testHookFanout.dial":                 {1, "one listening connection for the test hooks"},
	"server.horizon":                      {2, "the event log's safe horizon, one for every reader, which holds no content"},
	"server.eventLogUnbrokenThrough":      {1, "a position in the whole event log: an id that the caller does not see is no gap in it"},
	"server.eventSeesUnknownReplySource":  {1, "answers only whether the supplied viewer sees every current project, to withhold copied reply text whose source cannot be identified"},
	"server.feedEvents":                   {1, "reads positions of the whole event log, and events that it shows the socket only after its viewer is asked for each"},
<<<<<<< OURS
	"systemLogRead":                       {1, "reads the whole log's identity, positions and replay bounds; emitted scoped rows are read again under the receiving request viewer"},
	"server.readDeliveryInputs":           {1, "reads the projects' keys, the keys that decide who sees a session and the issues of pull requests, for every live delivery view at once and also of what a view leaves out: the hub only compares them with those that a body was made from, and sends none of them"},
	"server.socketSeesEveryProject":       {1, "asks whether the socket's viewer sees every project, which a viewer that a policy hides a project from could not tell"},
	"server.viewerOf":                     {2, "resolves the caller's viewer, under which its statements then run, and reads whether an open tuple mark of its session must be worked off first"},
||||||| BASE
	"server.viewerOf":                     {2, "resolves the caller's viewer, under which its statements then run, and reads whether an open tuple mark of its session must be worked off first"},
=======
	"systemLogRead":                       {1, "reads the whole log's identity, positions and replay bounds; emitted scoped rows are read again under the receiving request viewer"},
	"server.viewerOf":                     {1, "resolves the caller's viewer, under which its statements then run"},
>>>>>>> THEIRS
	"server.requestViewerOf":              {2, "whether there is a database to resolve the caller's viewer on"},
	"actorAnswer.finish":                  {1, "whether there is a database to resolve the caller's viewer on"},
	"server.documentSocketViewer":         {1, "whether there is a database to resolve the caller's viewer on"},
	"server.brokerTokenActor":             {2, "reads a person pod's Sandbox assignment during broker authentication, before any viewer exists"},
	"server.recordSessionToken":           {2, "records the session-person tie proved by a broker token during authentication, before any viewer exists"},
	"server.recordSessionUse":             {1, "records a proven or writer-named session's immutable project and users before the request writes content"},
	"server.followSessionTuples":          {1, "reads whether an open tuple mark of a session must be worked off before the request reads or writes content"},
	"server.drainSessionTuples":           {1, "gives a marked session's graph tuples their present keys before the request reads or writes content"},
	"settleSessionTuples":                 {1, "runs the canonical tuple steps as the owner, each in a transaction of its own"},
	"server.resolvePersonalToken":         {1, "whether there is a database to read the caller's token on"},
	"server.personalTokenActor":           {1, "whether there is a database to read the caller's token on"},
	"server.lookUpPersonalToken":          {1, "reads the caller's token and records its use, before any viewer exists"},
	"server.documentSocketStillReadsRoom": {2, "asks whether the socket's credential still reads the document's project, and answers that alone"},
	"server.documentRoomReads":            {2, "answers only whether the admission credential still reads the protected document row before outgoing socket bytes"},
	"listenerSessionAccess":               {1, "records authenticated listener credential use before acknowledgement and checks stored item visibility for the receiving registration"},
	"server.postRecipientAccess":          {1, "checks a stored post against its receiving registration without exposing that post to the sender"},
	"server.receivingSessionReads":        {2, "checks a stored ask or definition against the writer session's receiving registration before that session is sent the side question"},
	"server.resumeSideQuestion":           {1, "owes a side question again where the check of its recipient failed, by its id and its claim's time alone, reading no content"},
	"server.startGoingRun":                {1, "stores the frames and the ending of the card that its own request recorded, by the card's id, also once the asker no longer sees it; the card's searches and bodies are read under the asker's viewer"},
	"server.shortCardStop":                {1, "whether the request's own card ended or a newer card of the same person replaced it, in a project that this credential may not see: it answers that reason alone"},
	"server.holdShortCard":                {1, "the lease of a person's one running card, which every process shares and a timer renews beside the request, and which holds no content"},
	"server.asOfGate":                     {1, "reads the database's clock before the caller is resolved"},
	"server.getBlockSchema":               {2, "the deployment's types, lens catalogue and display trees are public metadata, also for a caller with no credential"},
	"server.listLensKindsV2":              {2, "the deployment's lens catalogue and its display trees are public metadata, also for a caller with no credential"},
	"server.searchRead":                   {2, "reads which ranking the deployment's keyword search uses and which of its indexes are built, which is the same for every caller"},
	"server.sessionFillEnded":             {1, "answers only whether the fill of agent_sessions has ended, from a table that requests may not read"},
	"server.readPriorityShares":           {1, "reads the planner's statistics to choose a listing's statement, which pg_stats withholds from a role under row security; no answer shows them"},
	"server.insertSearchRecord":           {1, "stores a request's own search trace on the system pool after answering, so request RLS never blocks recording it"},
	"server.listenAgentAtItsDirectory":    {1, "the Going worker socket serves background runs outside any HTTP request"},
	"AgentListener.storeContext":          {1, "Going worker socket bookkeeping runs on the listener's system context after authorizing the run grant"},
	"server.drainSearchItemsBeforeSearch": {1, "applies the queue of the search table, for every project, where no worker of the process does"},
	"server.storeTreesDetached":           {2, "stores display trees after requests finish; partition creation and cache writes are server work, while request reads keep their viewer"},
	"server.writeRecipients":              {1, "names everyone a write reached as the outbox recorded it, which a limited member's answer then narrows"},
	"server.recordWritingCheck":           {2, "stores detached writing-check telemetry on the system store; it returns no stored row to the request"},
	"server.recoverDefinitionRecord":      {1, "resolves the saved requesting person's current grants before rechecking the definition subject under the request pool"},
	"server.backgroundModelRecord":        {2, "reads whether anything is restricted and the project of the subject's issue or document; the record itself is read under that project without a person or session exception"},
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
