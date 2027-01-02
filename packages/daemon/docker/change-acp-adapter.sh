#!/bin/sh
# change-acp-adapter.sh <directory with node_modules of an ACP adapter>: makes Legion's changes in the adapter.
# Each `change` below is one of them. A text that is not in the file exactly once stops the build: then the adapter
# is not the one that this script knows.
# After a change here, and for each new version of an adapter, of Claude Code or of Codex, run
# scripts/e2e/agent-view.sh --case message-ids with both programs: only a real run shows that the program keeps the ID.
set -eu
change() { # <file> <old text> <new text>
    awk -v old="$2" -v new="$3" '
        { while (i = index($0, old)) { printf "%s", substr($0, 1, i - 1) new; $0 = substr($0, i + length(old)); n++ } print }
        END { if (n != 1) { print "change-acp-adapter: this text is there " n + 0 " times, not once: " old >"/dev/stderr"; exit 1 } }' "$1" >"$1.new"
    cat "$1.new" >"$1" # not mv: the file stays executable
    rm "$1.new"
}
notice() { # <file>: the adapter's license, Apache 2.0, wants a changed file to say so
    sed -i '1a // Legion changed this file, with packages/daemon/docker/change-acp-adapter.sh.' "$1"
}
# The program saves a message under the ID that the launcher gives in _meta, and the answer to initialize says so.
key='"dev.theorem.legion/messageId"'
id="params._meta?.[$key]"
claude=$1/node_modules/@agentclientprotocol/claude-agent-acp/dist/v1/acp-agent.js
codex=$1/node_modules/@agentclientprotocol/codex-acp/dist/index.js
effort=$1/node_modules/@agentclientprotocol/claude-agent-acp/dist/session-effort.js
if [ -f "$claude" ]; then
    change "$claude" 'const promptUuid = randomUUID()' "const promptUuid = $id ?? randomUUID()"
    change "$claude" 'const steeredUuid = randomUUID()' "const steeredUuid = $id ?? randomUUID()"
    change "$claude" 'sessionRead: subagentForm(' "$key: true, sessionRead: subagentForm("
    # Each client can take a message back, not only JetBrains' AIR.
    change "$claude" '    supportsAirRewind() {' '    supportsAirRewind() { return true;'
    # A stop drops the steered messages of the active turn. Before the first word of the model the turn is not active yet,
    # and Claude Code would carry them out after the stop.
    change "$claude" 'abandoned.push(turn.promptUuid);' 'abandoned.push(turn.promptUuid); for (const uuid of turn.steeredEchoes ?? []) { this.trackOrphanCommand(session, uuid, "pending"); abandoned.push(uuid); }'
    notice "$claude"
    # The choice "default" of the effort says in its description which level Claude Code applies, as the choice
    # "default" of the model says which model. The value stays "default".
    change "$effort" '    if (option?.type !== "select" || option.currentValue === "default")' '    if (option?.type !== "select")'
    change "$effort" '    return configOptions.map((candidate) => candidate === option ? { ...option, currentValue: inEffect } : candidate);' '    if (option.currentValue === "default") return configOptions.map((candidate) => candidate === option ? { ...option, options: option.options.map((entry) => "value" in entry && entry.value === "default" ? { ...entry, description: effortLevelName(inEffect) } : entry) } : candidate); return configOptions.map((candidate) => candidate === option ? { ...option, currentValue: inEffect } : candidate);'
    notice "$effort"
elif [ -f "$codex" ]; then
    change "$codex" 'insertion?.clientUserMessageId,' "insertion?.clientUserMessageId ?? $id,"
    change "$codex" 'insertion?.messageId ?? randomUUID' "insertion?.messageId ?? $id ?? randomUUID"
    # The adapter builds the parameters of a steering request anew, and drops each other key of _meta.
    change "$codex" '_meta: { steering: { idleBehavior } }' '_meta: { ...meta3, steering: { idleBehavior } }'
    change "$codex" '[SESSION_READ_META_KEY]: sessionReadCapability(),' "$key: true, [SESSION_READ_META_KEY]: sessionReadCapability(),"
    change "$codex" 'this.peer.supportsRewind = clientSupportsAirCapability(params.clientCapabilities, AIR_SESSION_REWIND_KEY);' 'this.peer.supportsRewind = true;'
    notice "$codex"
else
    echo "change-acp-adapter: no adapter in $1" >&2
    exit 1
fi
