import * as marks from "../src/envoy-native-marks";
import {
  ANSWERED_KEY_PREFIX,
  END_ANSWERED_MAX_BYTES,
  ENDS_IDENTITY_KEY,
  FANOUT_BUCKET,
  FANOUT_FENCE_KEY,
  FANOUT_IDENTITY_KEY,
  FANOUT_IDENTITY_RECORD_MAX_BYTES,
  HELD_KEY_PREFIX,
  HELD_MAX_BYTES,
  IDENTITY_RECORD_MAX_BYTES,
  LANE_MESSAGE_KINDS,
  LANE_MESSAGE_MAX_BYTES,
  LANE_MSG_ID_KINDS,
  MARK_ACTOR_MAX_BYTES,
  MARK_ACTOR_PATTERN,
  MARK_COPY_KEY_PREFIX,
  MARK_COPY_MAX_BYTES,
  MARK_END_CASES,
  MARK_END_KEY_PREFIX,
  MARK_END_MAX_BYTES,
  MARK_END_OPERATOR_SUFFIX,
  MARK_ENDS_BUCKET,
  MARK_FANOUT_RECORDS,
  MARK_HELD_CHANGES,
  MARK_HELD_KEY_PREFIX,
  MARK_HELD_MAX_BYTES,
  MARK_HOST_MAX_BYTES,
  MARK_KEYED_END_CASES,
  MARK_OWNER_MAX_BYTES,
  MARK_OWNER_PATTERN,
  MARK_PRIOR_ENDS_MAX,
  MARK_PROJECTS_MAX,
  MARK_RECORD_KEY_PREFIX,
  MARK_RECORD_MAX_BYTES,
  MARK_REFUSAL_REASONS,
  MARK_RESTORED_BUCKETS,
  MARK_SOURCE_MAX_BYTES,
  MARK_TITLE_MAX_BYTES,
  MARK_UNKEYED_END_CASES,
  MARK_WIRE_TYPES,
  MARK_WIRE_VERSION,
  MARKS_BUCKET,
  MARKS_FANOUT_FENCE_MAX_BYTES,
  MARKS_IDENTITY_KEY,
  MARKS_RECONCILED_KEY,
  MARKS_RECONCILED_MAX_BYTES,
  MARKS_REPAIR_KEY,
  MARKS_REPAIR_KEY_PREFIX,
  MARKS_REPAIR_MAX_BYTES,
  MARKS_REPAIR_PARTITION_MAX_BYTES,
  MOVE_BACK_ERROR_MAX_BYTES,
  MOVE_BACK_OPS,
  MOVE_BACK_REPLY_MAX_BYTES,
  MOVE_BACK_REQUEST_MAX_BYTES,
  MOVE_BACK_RETIRE_RESULTS,
  MOVE_BACK_RUN_ID_MAX_BYTES,
  MOVE_BACK_RUN_ID_PATTERN,
  RECONCILE_GEN_KEY,
  RECONCILE_GEN_MAX_BYTES,
  ROLE_LANE_MSG_ID_KINDS,
  ROLE_LANE_MSG_ID_PREFIX,
  WAKE_KEY_BYTES,
  WAKE_KEY_KEY,
  WAKE_KEY_VALUE_MAX_BYTES,
} from "../src/envoy-native-marks";
import { goNamedValues, goRegexp, goWord } from "./gen-go-words";

type Names<T> = Partial<Record<keyof typeof marks, T>>;

/** Each closed list: the prefix of its words' Go names, the Go list, whether the list declares
 *  its words or names the words another list declared, and its words. */
const WORDS = {
  MARK_END_CASES: ["MarkEndCase", "markEndCases", true, MARK_END_CASES],
  MARK_KEYED_END_CASES: ["MarkEndCase", "markKeyedEndCases", false, MARK_KEYED_END_CASES],
  MARK_UNKEYED_END_CASES: ["MarkEndCase", "markUnkeyedEndCases", false, MARK_UNKEYED_END_CASES],
  MARK_REFUSAL_REASONS: ["MarkRefusal", "markRefusalReasons", true, MARK_REFUSAL_REASONS],
  LANE_MSG_ID_KINDS: ["LaneKind", "laneMsgIDKinds", true, LANE_MSG_ID_KINDS],
  ROLE_LANE_MSG_ID_KINDS: ["LaneKind", "roleLaneMsgIDKinds", true, ROLE_LANE_MSG_ID_KINDS],
  LANE_MESSAGE_KINDS: ["LaneKind", "laneMessageKinds", false, LANE_MESSAGE_KINDS],
  MARK_FANOUT_RECORDS: ["MarkFanoutRecord", "markFanoutRecords", true, MARK_FANOUT_RECORDS],
  MARK_HELD_CHANGES: ["MarkHeldChange", "markHeldChanges", true, MARK_HELD_CHANGES],
  MARK_RESTORED_BUCKETS: ["", "markRestoredBuckets", false, MARK_RESTORED_BUCKETS],
  MOVE_BACK_OPS: ["MoveBackOp", "moveBackOps", true, MOVE_BACK_OPS],
  MOVE_BACK_RETIRE_RESULTS: [
    "MoveBackRetire",
    "moveBackRetireResults",
    true,
    MOVE_BACK_RETIRE_RESULTS,
  ],
} as const satisfies Names<readonly [string, string, boolean, readonly string[]]>;

const KEYS = {
  MARKS_BUCKET: ["MarksBucket", MARKS_BUCKET],
  MARK_ENDS_BUCKET: ["EndsBucket", MARK_ENDS_BUCKET],
  FANOUT_BUCKET: ["FanoutBucket", FANOUT_BUCKET],
  MARK_RECORD_KEY_PREFIX: ["MarkRecordKeyPrefix", MARK_RECORD_KEY_PREFIX],
  MARK_COPY_KEY_PREFIX: ["MarkCopyKeyPrefix", MARK_COPY_KEY_PREFIX],
  MARK_HELD_KEY_PREFIX: ["MarkHeldKeyPrefix", MARK_HELD_KEY_PREFIX],
  HELD_KEY_PREFIX: ["HeldKeyPrefix", HELD_KEY_PREFIX],
  MARK_END_KEY_PREFIX: ["EndKeyPrefix", MARK_END_KEY_PREFIX],
  MARK_END_OPERATOR_SUFFIX: ["EndOperatorSuffix", MARK_END_OPERATOR_SUFFIX],
  ANSWERED_KEY_PREFIX: ["AnsweredKeyPrefix", ANSWERED_KEY_PREFIX],
  MARKS_REPAIR_KEY_PREFIX: ["MarksRepairKeyPrefix", MARKS_REPAIR_KEY_PREFIX],
  MARKS_REPAIR_KEY: ["MarksRepairKey", MARKS_REPAIR_KEY],
  MARKS_IDENTITY_KEY: ["MarksIdentityKey", MARKS_IDENTITY_KEY],
  FANOUT_IDENTITY_KEY: ["FanoutIdentityKey", FANOUT_IDENTITY_KEY],
  ENDS_IDENTITY_KEY: ["EndsIdentityKey", ENDS_IDENTITY_KEY],
  RECONCILE_GEN_KEY: ["ReconcileGenKey", RECONCILE_GEN_KEY],
  FANOUT_FENCE_KEY: ["FanoutFenceKey", FANOUT_FENCE_KEY],
  WAKE_KEY_KEY: ["WakeKeyKey", WAKE_KEY_KEY],
  MARKS_RECONCILED_KEY: ["MarksReconciledKey", MARKS_RECONCILED_KEY],
} as const satisfies Names<readonly [string, string]>;

const BOUNDS = {
  MARK_OWNER_MAX_BYTES: ["MarkOwnerMaxBytes", MARK_OWNER_MAX_BYTES],
  MARK_ACTOR_MAX_BYTES: ["MarkActorMaxBytes", MARK_ACTOR_MAX_BYTES],
  MARK_HOST_MAX_BYTES: ["MarkHostMaxBytes", MARK_HOST_MAX_BYTES],
  MARK_TITLE_MAX_BYTES: ["MarkTitleMaxBytes", MARK_TITLE_MAX_BYTES],
  MARK_PROJECTS_MAX: ["MarkProjectsMax", MARK_PROJECTS_MAX],
  MARK_PRIOR_ENDS_MAX: ["MarkPriorEndsMax", MARK_PRIOR_ENDS_MAX],
  MOVE_BACK_RUN_ID_MAX_BYTES: ["MoveBackRunIDMaxBytes", MOVE_BACK_RUN_ID_MAX_BYTES],
  MOVE_BACK_ERROR_MAX_BYTES: ["MoveBackErrorMaxBytes", MOVE_BACK_ERROR_MAX_BYTES],
  WAKE_KEY_BYTES: ["WakeKeyBytes", WAKE_KEY_BYTES],
} as const satisfies Names<readonly [string, number]>;

const PATTERNS = {
  MARK_OWNER_PATTERN: ["markOwnerPattern", MARK_OWNER_PATTERN],
  MARK_ACTOR_PATTERN: ["markActorPattern", MARK_ACTOR_PATTERN],
  MOVE_BACK_RUN_ID_PATTERN: ["moveBackRunIDPattern", MOVE_BACK_RUN_ID_PATTERN],
} as const satisfies Names<readonly [string, RegExp]>;

const MAX_BYTES = {
  MARK_SOURCE_MAX_BYTES: ["MarkSourceMaxBytes", MARK_SOURCE_MAX_BYTES],
  MARK_RECORD_MAX_BYTES: ["MarkRecordMaxBytes", MARK_RECORD_MAX_BYTES],
  MARK_COPY_MAX_BYTES: ["MarkCopyMaxBytes", MARK_COPY_MAX_BYTES],
  MARK_END_MAX_BYTES: ["MarkEndMaxBytes", MARK_END_MAX_BYTES],
  END_ANSWERED_MAX_BYTES: ["EndAnsweredMaxBytes", END_ANSWERED_MAX_BYTES],
  LANE_MESSAGE_MAX_BYTES: ["LaneMessageMaxBytes", LANE_MESSAGE_MAX_BYTES],
  MARK_HELD_MAX_BYTES: ["MarkHeldMaxBytes", MARK_HELD_MAX_BYTES],
  HELD_MAX_BYTES: ["HeldMaxBytes", HELD_MAX_BYTES],
  IDENTITY_RECORD_MAX_BYTES: ["IdentityRecordMaxBytes", IDENTITY_RECORD_MAX_BYTES],
  FANOUT_IDENTITY_RECORD_MAX_BYTES: [
    "FanoutIdentityRecordMaxBytes",
    FANOUT_IDENTITY_RECORD_MAX_BYTES,
  ],
  MARKS_RECONCILED_MAX_BYTES: ["MarksReconciledMaxBytes", MARKS_RECONCILED_MAX_BYTES],
  RECONCILE_GEN_MAX_BYTES: ["ReconcileGenMaxBytes", RECONCILE_GEN_MAX_BYTES],
  MARKS_FANOUT_FENCE_MAX_BYTES: ["FanoutFenceMaxBytes", MARKS_FANOUT_FENCE_MAX_BYTES],
  WAKE_KEY_VALUE_MAX_BYTES: ["WakeKeyValueMaxBytes", WAKE_KEY_VALUE_MAX_BYTES],
  MARKS_REPAIR_PARTITION_MAX_BYTES: [
    "MarksRepairPartitionMaxBytes",
    MARKS_REPAIR_PARTITION_MAX_BYTES,
  ],
  MARKS_REPAIR_MAX_BYTES: ["MarksRepairMaxBytes", MARKS_REPAIR_MAX_BYTES],
  MOVE_BACK_REQUEST_MAX_BYTES: ["MoveBackRequestMaxBytes", MOVE_BACK_REQUEST_MAX_BYTES],
  MOVE_BACK_REPLY_MAX_BYTES: ["MoveBackReplyMaxBytes", MOVE_BACK_REPLY_MAX_BYTES],
} as const satisfies Names<readonly [string, number]>;

const RENDERED = new Set<string>([
  "MARK_WIRE_VERSION",
  "MARK_WIRE_TYPES",
  "ROLE_LANE_MSG_ID_PREFIX",
  ...Object.keys(WORDS),
  ...Object.keys(KEYS),
  ...Object.keys(BOUNDS),
  ...Object.keys(PATTERNS),
  ...Object.keys(MAX_BYTES),
]);

function constants(names: Record<string, readonly [string, string | number]>): string {
  return Object.values(names)
    .map(([go, value]) => `\t${go} = ${JSON.stringify(value)}`)
    .join("\n");
}

function words(list: keyof typeof WORDS): string {
  const [prefix, variable, declares, values] = WORDS[list];
  const names = values.map((value) =>
    prefix === "" ? JSON.stringify(value) : `${prefix}${goWord(value)}`
  );
  const named = declares ? `const (\n${goNamedValues(prefix, values)}\n)\n\n` : "";
  return `${named}// ${variable} is every word of ${list}, in its order.
var ${variable} = []string{${names.join(", ")}}`;
}

export function renderEnvoyNativeMarksGo(): string {
  for (const name of Object.keys(marks)) {
    if (/^[A-Z][A-Z0-9_]*$/.test(name) && !RENDERED.has(name)) {
      throw new Error(`${name} has no Go name`);
    }
  }
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-native-marks.ts) from
// src/envoy-native-marks.ts. DO NOT EDIT.

package native

import "regexp"

// MarkWireVersion is the version of every mark record that carries v. Generated from
// MARK_WIRE_VERSION.
const MarkWireVersion = ${MARK_WIRE_VERSION}

// MarkWireTypes is every type of the mark's records, by name, each a table of the shared vectors.
// Generated from MARK_WIRE_TYPES.
var MarkWireTypes = []string{${MARK_WIRE_TYPES.map((type) => JSON.stringify(type)).join(", ")}}

// The cases of an end: (a) and (b), an owner's and an operator's end key, which hold no other;
// (c), the session's own retirement of the mark's contexts; (m), the move back's retire, neither of
// which has a key. Generated from MARK_END_CASES, MARK_KEYED_END_CASES and MARK_UNKEYED_END_CASES.
${words("MARK_END_CASES")}

${words("MARK_KEYED_END_CASES")}

${words("MARK_UNKEYED_END_CASES")}

// The reasons fan-out refuses a mark. Generated from MARK_REFUSAL_REASONS.
${words("MARK_REFUSAL_REASONS")}

// The words that begin the Nats-Msg-Id of a message fan-out stores on an owner lane: a re-store is
// stored as a marked_mail message, and its id takes the word marked_mail_rewake, since its inputs
// have the form of a copy wake's. Generated from LANE_MSG_ID_KINDS.
${words("LANE_MSG_ID_KINDS")}

// The words that begin the Nats-Msg-Id of a message the role service stores on an owner lane.
// Generated from ROLE_LANE_MSG_ID_KINDS.
${words("ROLE_LANE_MSG_ID_KINDS")}

// RoleLaneMsgIDPrefix is the role service's owner-lane message-id namespace. Generated from
// ROLE_LANE_MSG_ID_PREFIX.
const RoleLaneMsgIDPrefix = ${JSON.stringify(ROLE_LANE_MSG_ID_PREFIX)}

// Every kind of message on an owner lane. Generated from LANE_MESSAGE_KINDS.
${words("LANE_MESSAGE_KINDS")}

// What a reconcile after a new identity of envoy_fanout alone found of the session's record.
// Generated from MARK_FANOUT_RECORDS.
${words("MARK_FANOUT_RECORDS")}

// Which store's identity changed for a held session: envoy_session_marks, envoy_fanout or both.
// Generated from MARK_HELD_CHANGES.
${words("MARK_HELD_CHANGES")}

// The buckets of the mark and the keys in them: a prefix with a session, an owner or a partition
// after it, or a literal key; an operator's end key is an owner's with EndOperatorSuffix. Generated
// from the buckets and keys of src/envoy-native-marks.ts.
const (
${constants(KEYS)}
)

// The buckets a restore wake names. Generated from MARK_RESTORED_BUCKETS.
${words("MARK_RESTORED_BUCKETS")}

// The move back's operations and the results of retire. Generated from MOVE_BACK_OPS and
// MOVE_BACK_RETIRE_RESULTS.
${words("MOVE_BACK_OPS")}

${words("MOVE_BACK_RETIRE_RESULTS")}

// The bounds of the mark's fields: an owner token's, an actor's and a run id's bytes, the display
// fields' and an error's UTF-8 bytes, the most project keys and earlier ends, and the random bytes
// of wake-key. Generated from the bounds of src/envoy-native-marks.ts.
const (
${constants(BOUNDS)}
)

// An owner token, an actor UID and a run id, each 1 to its bound's bytes of its characters.
// Generated from MARK_OWNER_PATTERN, MARK_ACTOR_PATTERN and MOVE_BACK_RUN_ID_PATTERN.
var (
${Object.values(PATTERNS)
  .map(([go, pattern]) => `\t${go} = ${goRegexp(pattern)}`)
  .join("\n")}
)

// The encoded size of each type's largest committed vector, every text at its longest encoding.
// MarkCopyMaxBytes, V, is MarkRecordMaxBytes, 96 bytes of the copy's own, a prior at a tombstone's
// size and pending at its bound. Generated from the *_MAX_BYTES of src/envoy-native-marks.ts.
const (
${constants(MAX_BYTES)}
)
`;
}
