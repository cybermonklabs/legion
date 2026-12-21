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
	shared
)

// Key identifies one registered advisory lock. Its metadata describes the SQL
// form, namespace, scope and mode without exposing raw lock SQL to callers.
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

// NamespaceLeader is the first half of the leader epoch's two-key lock.
const NamespaceLeader int32 = 1208002

// NamespaceRewindAnswer isolates rewind confirmations from the single-key lock space.
const NamespaceRewindAnswer int32 = 1208003

// keyTable is the complete inventory. Two-key locks reserve a namespace here.
var keyTable = []Key{
	{&keyData{id: 1, name: "apply_fact", label: "apply_fact", form: oneFixed, namespace: `hashtext('legion.apply_fact')`, scope: transaction, mode: exclusive, sql: takeApplyFact}},
	{&keyData{id: 2, name: "intake_give_up_notice", label: "give_up_notice", form: oneText, namespace: "legion.intake_give_up_notice:", scope: transaction, mode: exclusive, sql: takeGiveUp}},
	{&keyData{id: 3, name: "outbox.lifecycle", label: "outbox_lifecycle", form: oneText, namespace: "legion.outbox.lifecycle:", scope: transaction, mode: exclusive, sql: takeLifecycle}},
	{&keyData{id: 4, name: "outbox.catch-up", label: "catch_up", form: oneText, namespace: "legion.outbox.catch-up:", scope: transaction, mode: exclusive, sql: takeCatchUp}},
	{&keyData{id: 5, name: "hook-prompts-message", label: "hook_prompts", form: oneText, namespace: "hook-prompts-message:", scope: transaction, mode: exclusive, sql: takeHookPrompts}},
	{&keyData{id: 6, name: "merge_read", label: "merge_read", form: oneFixed, namespace: `hashtext('legion.merge_read')`, scope: session, mode: exclusive, sql: tryMergeRead}},
	{&keyData{id: 7, name: "pause.issue", label: "pause_issue", form: twoKey, namespace: `hashtext('legion.pause.issue')`, scope: transaction, mode: exclusive, sql: takePause}},
	{&keyData{id: 8, name: "daemon", label: "project", form: oneText, namespace: "legion.daemon:", scope: session, mode: exclusive, sql: tryDaemon}},
	// The migration lock's number is arbitrary and fixed: all daemons must agree.
	{&keyData{id: 9, name: "migrate", label: "migrate", form: oneFixed, namespace: "1208001", scope: transaction, mode: exclusive, sql: takeMigrate}},
	{&keyData{id: 10, name: "leader", label: "leader", form: twoKey, namespace: "1208002", scope: transaction, mode: sharedAndExclusive, sql: takeLeader}},
	// The session key store.Store.BuildClaimIndexes holds on its own connection while it builds,
	// so two builders never race on one index of claims and one never drops the INVALID index
	// another still builds. It is "CLAIMIDX" as a 64-bit key (0x434C41494D494458): past every key
	// hashtext gives, and distinct from the migration lock.
	{&keyData{id: 11, name: "claim_index_build", label: "claim_index_build", form: oneFixed, namespace: "4849322681856246872", scope: session, mode: exclusive, sql: tryClaimIndexBuild}},
	{&keyData{id: 12, name: "agentsession.workspace", label: "agentsession_workspace", form: twoKey, namespace: `hashtext('legion.agentsession.workspace')`, scope: transaction, mode: exclusive, sql: takeAgentSessionWorkspace}},
	{&keyData{id: 13, name: "agentsession.rewind_answer", label: "agentsession_rewind_answer", form: twoKey, namespace: "1208003", scope: transaction, mode: shared, sql: takeAgentSessionRewindAnswer}},
}

var (
	KeyApplyFact                = keyTable[0]
	KeyIntakeGiveUpNotice       = keyTable[1]
	KeyOutboxLifecycle          = keyTable[2]
	KeyOutboxCatchUp            = keyTable[3]
	KeyHookPromptsMessage       = keyTable[4]
	KeyMergeRead                = keyTable[5]
	KeyPauseIssue               = keyTable[6]
	KeyDaemon                   = keyTable[7]
	KeyMigrate                  = keyTable[8]
	KeyLeader                   = keyTable[9]
	KeyClaimIndexBuild          = keyTable[10]
	KeyAgentSessionWorkspace    = keyTable[11]
	KeyAgentSessionRewindAnswer = keyTable[12]
)

// Keys returns a copy of the complete registry.
func Keys() []Key { return slices.Clone(keyTable) }

// Name returns the registry name of the key.
func (k Key) Name() string {
	if k.keyData == nil {
		return ""
	}
	return k.name
}

// Label returns the key's metrics label.
func (k Key) Label() string {
	if k.keyData == nil {
		return ""
	}
	return k.label
}
