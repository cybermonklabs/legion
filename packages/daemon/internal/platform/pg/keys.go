package pg

import "slices"

type keyForm uint8

const (
	oneFixed keyForm = iota + 1
	oneText
	twoKey
)

type keyScope uint8

const (
	transaction keyScope = iota + 1
	session
)

type keyMode uint8

const (
	exclusive keyMode = iota + 1
	sharedAndExclusive
)

type Key struct{ *keyData }

type keyData struct {
	id          uint8
	name, label string
	form        keyForm
	namespace   string
	scope       keyScope
	mode        keyMode
	sql         string
}

const NamespaceLeader int32 = 1208002

const engineNamespace = "1208006"

var keyTable = []Key{
	{&keyData{id: 2, name: "intake_give_up_notice", label: "give_up_notice", form: oneText, namespace: "legion.intake_give_up_notice:", scope: transaction, mode: exclusive, sql: takeGiveUp}},
	{&keyData{id: 3, name: "outbox.lifecycle", label: "outbox_lifecycle", form: oneText, namespace: "legion.outbox.lifecycle:", scope: transaction, mode: exclusive, sql: takeLifecycle}},
	{&keyData{id: 4, name: "outbox.catch-up", label: "catch_up", form: oneText, namespace: "legion.outbox.catch-up:", scope: transaction, mode: exclusive, sql: takeCatchUp}},
	{&keyData{id: 5, name: "hook-prompts-message", label: "hook_prompts", form: oneText, namespace: "hook-prompts-message:", scope: transaction, mode: exclusive, sql: takeHookPrompts}},
	{&keyData{id: 6, name: "merge_read", label: "merge_read", form: oneFixed, namespace: `hashtext('legion.merge_read')`, scope: session, mode: exclusive, sql: tryMergeRead}},
	{&keyData{id: 7, name: "pause.issue", label: "pause_issue", form: twoKey, namespace: `hashtext('legion.pause.issue')`, scope: transaction, mode: exclusive, sql: takePause}},
	{&keyData{id: 8, name: "daemon", label: "project", form: oneText, namespace: "legion.daemon:", scope: session, mode: exclusive, sql: tryDaemon}},
	{&keyData{id: 9, name: "migrate", label: "migrate", form: oneFixed, namespace: "1208001", scope: transaction, mode: exclusive, sql: takeMigrate}},
	{&keyData{id: 10, name: "leader", label: "leader", form: twoKey, namespace: "1208002", scope: transaction, mode: sharedAndExclusive, sql: takeLeader}},
	{&keyData{id: 11, name: "claim_index_build", label: "claim_index_build", form: oneFixed, namespace: "4849322681856246872", scope: session, mode: exclusive, sql: tryClaimIndexBuild}},
	{&keyData{id: 12, name: "tree", label: "tree", form: twoKey, namespace: "1208003", scope: transaction, mode: exclusive, sql: takeTree}},
	{&keyData{id: 13, name: "barrier", label: "barrier", form: twoKey, namespace: "1208004", scope: transaction, mode: sharedAndExclusive, sql: takeBarrier}},
	{&keyData{id: 15, name: "engine", label: "engine", form: twoKey, namespace: engineNamespace, scope: transaction, mode: exclusive, sql: takeEngine}},
	{&keyData{id: 14, name: "session_evidence_table", label: "session_evidence_table", form: oneFixed, namespace: `hashtext('public.legion_session_evidence')`, scope: transaction, mode: exclusive, sql: takeEvidenceTable}},
	{&keyData{id: 16, name: "agentsession.workspace", label: "agentsession_workspace", form: twoKey, namespace: `hashtext('legion.agentsession.workspace')`, scope: transaction, mode: exclusive, sql: takeAgentSessionWorkspace}},
	{&keyData{id: 17, name: "agentsession.descendants", label: "agentsession_descendants", form: twoKey, namespace: `hashtext('legion.agentsession.descendants')`, scope: transaction, mode: exclusive, sql: takeAgentSessionDescendants}},
	{&keyData{id: 18, name: "worker.order", label: "worker_order", form: twoKey, namespace: `hashtext('legion.worker.order')`, scope: transaction, mode: sharedAndExclusive, sql: takeWorkerOrder}},
}

var (
	KeyIntakeGiveUpNotice = keyTable[0]
	KeyOutboxLifecycle    = keyTable[1]
	KeyOutboxCatchUp      = keyTable[2]
	KeyHookPromptsMessage = keyTable[3]
	KeyMergeRead          = keyTable[4]
	KeyPauseIssue         = keyTable[5]
	KeyDaemon             = keyTable[6]
	KeyMigrate            = keyTable[7]
	KeyLeader             = keyTable[8]
	KeyClaimIndexBuild    = keyTable[9]
	KeyTree               = keyTable[10]
	KeyBarrier            = keyTable[11]
	KeyEngine             = keyTable[12]
	KeyEvidenceTable      = keyTable[13]
)

var KeyAgentSessionWorkspace = keyTable[14]
var KeyAgentSessionDescendants = keyTable[15]

// KeyWorkerOrder orders the ends and the starts of the workers of one issue. Transactions that write ends share it
// (TakeWorkerOrderShared), so they never wait for each other. A start takes it alone for the moment in which it gets its number.
var KeyWorkerOrder = keyTable[16]

func Keys() []Key { return slices.Clone(keyTable) }

func (k Key) Name() string {
	if k.keyData == nil {
		return ""
	}
	return k.name
}

func (k Key) Label() string {
	if k.keyData == nil {
		return ""
	}
	return k.label
}
