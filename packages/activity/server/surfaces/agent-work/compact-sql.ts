import { shellCommandSql } from "./shell-command-sql";

function sqlString(value: string) {
  return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
}

const senderId = sqlString(
  "(?i)^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|ses_[A-Za-z0-9_-]+)$"
);
const codex = sqlString(
  String.raw`^(\S+) -> (\S+)\nMessage Type: MESSAGE\nTask name: ([^\n]+)\nSender: ([^\n]+)\nPayload:\n`
);
const ircRendered = sqlString("(?i)^<irc>\\s*Incoming IRC message from agent `([^`\\n]+)`:\\s*\\n");
const ircNative = sqlString(String.raw`^<irc from="[^"\r\n]+" agent="([^"\r\n]+)">`);
const envoyFrom = sqlString("(?m)^ {2}from: ([^\\r\\n\\x{2028}\\x{2029}]+)$");
const envoyID = sqlString(String.raw`(?m)^ {2}id: ([^\n]+)$`);
const envoyDispatch = sqlString("(?m)^ {2}dispatch:$");
const envoyDirect = sqlString(String.raw`^([^\s()]+)(?:\s+\([^\n]+\))?$`);
const envoyActor = sqlString(String.raw`(?m)^ {4}actor:\n {6}kind: session\n {6}id: ([^\n]+)$`);

const commandLimit = 300;

/** Returns the first 300 characters and whether another character followed them. */
export function boundCommand(command: string): string {
  return `arrayMap(sample -> (substringUTF8(sample, 1, ${commandLimit}), lengthUTF8(sample) > ${commandLimit}),
    [substringUTF8(ifNull(${command}, ''), 1, ${commandLimit + 1})])[1]`;
}

/** Names a tool call from a bounded command and its clipping flag. */
export function boundedCommandCategory(tool: string, bounded: string): string {
  const name = `ifNull(toString(${tool}), '')`;
  const shell = `lowerUTF8(${name}) IN ('bash', 'shell', 'exec_command', 'terminal', 'run_command')`;
  return `coalesce(nullIf(arrayMap(shellText -> ${shellCommandSql("shellText", `${bounded}.2`)},
    if(${shell}, [${bounded}.1], []))[1], ''), nullIf(${name}, ''), 'Unknown tool')`;
}

export const commandCategory = `arrayMap(bounded -> ${boundedCommandCategory("tool", "bounded")},
  [${boundCommand("command")}])[1]`;

export const deliveryFunctions = `
  (piece) -> replaceRegexpAll(extract(piece, ${envoyID}), '^"|"$', '') AS envelopeKey,
  (piece) -> replaceRegexpAll(trimBoth(extract(piece, ${envoyFrom})), '^"|"$', '') AS fromLabel,
  (piece) -> extract(fromLabel(piece), ${envoyDirect}) AS directID,
  (piece) -> (fromLabel(piece) = 'dispatch' OR startsWith(extract(piece, ${envoyID}), 'dispatch-')
    OR match(piece, ${envoyDispatch})) AS isRelay,
  (piece) -> if(isRelay(piece), coalesce(nullIf(extract(piece, ${envoyActor}), ''), directID(piece)), directID(piece)) AS actor,
  (id) -> if(match(id, ${senderId}), id, '') AS recordedID,
  (piece) -> coalesce(nullIf(extract(piece, ${ircRendered}), ''), extract(piece, ${ircNative})) AS ircAlias,
  (m, recipient) -> if(m[2] = recipient, recordedID(m[1]), '') AS codexPeer,
  (fields, recipient) -> if(empty(fields) OR fields[1] != fields[4] OR fields[2] != fields[3],
    ('', '', '', '', ''),
    ('', coalesce(nullIf(codexPeer(fields, recipient), ''), concat(fields[1], ' (unresolved)')), codexPeer(fields, recipient), 'codex-agent', 'message')) AS codexFact,
  (piece, role, recipient) -> multiIf(
    role = 'compaction', ('', 'Context compacted', '', '', 'compaction'),
    role = 'inter_agent', codexFact(extractGroups(piece, ${codex}), recipient),
    role = 'custom:irc:incoming' OR startsWith(piece, '<irc'),
      if(empty(ircAlias(piece)), ('', '', '', '', ''), ('', concat(substringUTF8(ircAlias(piece), 1, 200), ' (unresolved)'), '', 'irc', 'message')),
    startsWith(piece, 'envoy:\\n') AND notEmpty(fromLabel(piece)) AND notEmpty(extract(piece, ${envoyID})),
      (envelopeKey(piece), substringUTF8(coalesce(nullIf(recordedID(actor(piece)), ''),
        if(fromLabel(piece) = 'agent' OR notEmpty(recordedID(directID(piece))), 'Unknown sender', fromLabel(piece))), 1, 240),
        recordedID(actor(piece)), multiIf(isRelay(piece), 'dispatch-relay', notEmpty(recordedID(actor(piece))), 'envoy-agent', 'envoy'), 'message'),
    ('', '', '', '', '')) AS capturedFact`;
