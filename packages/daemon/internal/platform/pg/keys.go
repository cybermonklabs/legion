package pg

// Key identifies one registered advisory lock.
type Key struct{ id uint8 }

var (
	KeyApplyFact          = Key{1}
	KeyIntakeGiveUpNotice = Key{2}
	KeyOutboxLifecycle    = Key{3}
	KeyOutboxCatchUp      = Key{4}
	KeyHookPromptsMessage = Key{5}
	KeyMergeRead          = Key{6}
	KeyPauseIssue         = Key{7}
	KeyDaemon             = Key{8}
	// KeyMigrate serializes migrations; its fixed number needs only to agree across daemons.
	KeyMigrate = Key{9}
	KeyLeader  = Key{10}
)

// NamespaceLeader is the first half of the leader epoch's two-key lock.
const NamespaceLeader int32 = 1208002

var keyNames = [...]struct{ name, label string }{
	{},
	{"apply_fact", "apply_fact"},
	{"intake_give_up_notice", "give_up_notice"},
	{"outbox.lifecycle", "outbox_lifecycle"},
	{"outbox.catch-up", "catch_up"},
	{"hook-prompts-message", "hook_prompts"},
	{"merge_read", "merge_read"},
	{"pause.issue", "pause_issue"},
	{"daemon", "project"},
	{"migrate", "migrate"},
	{"leader", "leader"},
}

// Keys returns all registered keys.
func Keys() []Key {
	return []Key{KeyApplyFact, KeyIntakeGiveUpNotice, KeyOutboxLifecycle, KeyOutboxCatchUp, KeyHookPromptsMessage, KeyMergeRead, KeyPauseIssue, KeyDaemon, KeyMigrate, KeyLeader}
}

// Name returns the registry name of the key.
func (k Key) Name() string {
	if int(k.id) >= len(keyNames) {
		return ""
	}
	return keyNames[k.id].name
}

// Label returns the key's metrics label.
func (k Key) Label() string {
	if int(k.id) >= len(keyNames) {
		return ""
	}
	return keyNames[k.id].label
}
