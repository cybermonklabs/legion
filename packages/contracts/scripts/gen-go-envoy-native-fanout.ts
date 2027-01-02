import * as fanout from "../src/envoy-native-fanout";
import { goImports, type Root, renderGoForms } from "./gen-go-envoy-native-forms";
import { checkListed, goConstBlock, goWordList } from "./gen-go-words";

type Listed = Readonly<Record<string, readonly [string, number]>>;
const SIZES: Listed = {
  FANOUT_SLICES: ["FanoutSlices", fanout.FANOUT_SLICES],
  FANOUT_STEPS_MAX: ["FanoutStepsMax", fanout.FANOUT_STEPS_MAX],
  FANOUT_PROCESS_MAX_BYTES: ["FanoutProcessMaxBytes", fanout.FANOUT_PROCESS_MAX_BYTES],
  FANOUT_NEW_SESSION_NAMES: ["FanoutNewSessionNames", fanout.FANOUT_NEW_SESSION_NAMES],
};
const QUESTION: Listed = {
  FANOUT_QUESTION_VERSION: ["FanoutQuestionVersion", fanout.FANOUT_QUESTION_VERSION],
  FANOUT_TOPIC_MAX_BYTES: ["FanoutTopicMaxBytes", fanout.FANOUT_TOPIC_MAX_BYTES],
  FANOUT_REFUSAL_REASON_MAX_BYTES: [
    "FanoutRefusalReasonMaxBytes",
    fanout.FANOUT_REFUSAL_REASON_MAX_BYTES,
  ],
};
const SUBJECTS: Listed = {
  FANOUT_KEY_MAX_BYTES: ["FanoutKeyMaxBytes", fanout.FANOUT_KEY_MAX_BYTES],
  FANOUT_ROW_SUBJECT_MAX_BYTES: ["FanoutRowSubjectMaxBytes", fanout.FANOUT_ROW_SUBJECT_MAX_BYTES],
  FANOUT_BEHIND_SUBJECT_MAX_BYTES: [
    "FanoutBehindSubjectMaxBytes",
    fanout.FANOUT_BEHIND_SUBJECT_MAX_BYTES,
  ],
  FANOUT_PLACE_SUBJECT_MAX_BYTES: [
    "FanoutPlaceSubjectMaxBytes",
    fanout.FANOUT_PLACE_SUBJECT_MAX_BYTES,
  ],
  FANOUT_OWNER_SUBJECT_MAX_BYTES: [
    "FanoutOwnerSubjectMaxBytes",
    fanout.FANOUT_OWNER_SUBJECT_MAX_BYTES,
  ],
  FANOUT_SIGN_SUBJECT_MAX_BYTES: [
    "FanoutSignSubjectMaxBytes",
    fanout.FANOUT_SIGN_SUBJECT_MAX_BYTES,
  ],
  FANOUT_LOSS_SUBJECT_MAX_BYTES: [
    "FanoutLossSubjectMaxBytes",
    fanout.FANOUT_LOSS_SUBJECT_MAX_BYTES,
  ],
};
const VALUES: Listed = {
  FANOUT_ROW_MAX_BYTES: ["FanoutRowMaxBytes", fanout.FANOUT_ROW_MAX_BYTES],
  FANOUT_PLACE_MAX_BYTES: ["FanoutPlaceMaxBytes", fanout.FANOUT_PLACE_MAX_BYTES],
  FANOUT_OWNER_MAX_BYTES: ["FanoutOwnerMaxBytes", fanout.FANOUT_OWNER_MAX_BYTES],
  FANOUT_BEHIND_MAX_BYTES: ["FanoutBehindMaxBytes", fanout.FANOUT_BEHIND_MAX_BYTES],
  FANOUT_SIGN_MAX_BYTES: ["FanoutSignMaxBytes", fanout.FANOUT_SIGN_MAX_BYTES],
  FANOUT_LOSS_MAX_BYTES: ["FanoutLossMaxBytes", fanout.FANOUT_LOSS_MAX_BYTES],
};
const TABLES = [
  "FANOUT_BUCKET",
  "FANOUT_LOSS_STORES",
  "FANOUT_BEHIND_REASONS",
  "FANOUT_STOP_CAUSES",
  "FANOUT_SEES",
  "FANOUT_INCOMPLETE_REASONS",
  "FANOUT_REFUSAL_CODES",
  "FANOUT_KEYS",
  "FANOUT_WIRE_FORMS",
];
const ROOTS: Readonly<Record<string, Root>> = {
  ...Object.fromEntries(
    Object.values(VALUES).map(([go]) => [go.replace(/MaxBytes$/, ""), "exported"])
  ),
  FanoutQuestion: "message",
  FanoutAnswer: "message",
};

const DOCS = {
  FanoutListEntry:
    "FanoutListEntry names one entry on a session's list subject, as a row keeps it.",
  FanoutListID:
    "FanoutListID names a list entry by its identity: its own log number and its Envoy-List-Write id.",
  FanoutSubagentBeforeList:
    "FanoutSubagentBeforeList is a row's note of the first subagent message that came before the session had a list or end that counted.",
  FanoutRow:
    "FanoutRow is the value of newest.<slice>.<session>: the session's newest copy or gap entry, the list entries that the slice took, and the notes a takeover needs.",
  FanoutStop: "FanoutStop says why and since when a slice stands still.",
  FanoutBegan:
    "FanoutBegan names the log identity and number of a slice's first place under this bucket.",
  FanoutPlace:
    "FanoutPlace is the value of place.<slice>: the slice's place in the log and in the mailboxes, which one write stores.",
  FanoutOwner: "FanoutOwner is the value of owner.<slice>: the process that owns the slice.",
  FanoutNameCount:
    "FanoutNameCount is the mail that waited for one of a new session's direct names at its first list.",
  FanoutNewSession:
    "FanoutNewSession is the mail that waited for a new session at its first list, which a takeover counts by again.",
  FanoutBehind:
    "FanoutBehind is the value of behind.<slice>.<session>: a session whose copies wait, with its own place and the list in force there.",
  FanoutSign:
    "FanoutSign is the value of sign.<slice>: a loss sign that the slice noted. Beside the number and its stored time it holds a digest for a copy or a log message, a write id for a list entry, the three values of the look for the slice's stored place, and nothing for a number of which the owner knows only the stored time.",
  FanoutLoss:
    "FanoutLoss is the value of loss.<store>: the loss value of the log or of the mailboxes.",
  FanoutRequester:
    "FanoutRequester is for whom a question is asked. The grant lets only Dispatch ask, so fan-out takes the asker's word for it.",
  FanoutQuestion:
    "FanoutQuestion asks who follows a topic. Dispatch publishes it on natsgrant.FanoutAsk with a reply subject of its own. A member that a build does not know is refused, so that nobody takes a wider answer for the one asked for.",
  FanoutFollower:
    "FanoutFollower is a session whose list in force follows the topic of a question.",
  FanoutRefusal: "FanoutRefusal is why a question, or one slice's part of it, has no answer.",
  FanoutAnswer:
    "FanoutAnswer is one slice's answer to a FanoutQuestion, for its own sessions at one place of the log. An asker gets one from each slice that has an owner, and its result is whole only where every slice gave one without incomplete.",
};

function constants(comment: string, listed: Listed): string {
  return goConstBlock(comment, Object.values(listed));
}

export function renderEnvoyNativeFanoutGo(): string {
  checkListed("src/envoy-native-fanout.ts", fanout, [
    ...Object.keys(SIZES),
    ...Object.keys(QUESTION),
    ...Object.keys(SUBJECTS),
    ...Object.keys(VALUES),
    ...TABLES,
  ]);
  const keys = Object.entries(fanout.FANOUT_KEYS)
    .map(([kind, { prefix, names }]) => {
      const p = JSON.stringify(prefix);
      const [params, call, of] =
        names === "session"
          ? [
              "slice int, session string",
              `fanoutSessionKey(${p}, slice, session)`,
              "a session in a slice",
            ]
          : names === "slice"
            ? ["slice int", `fanoutSliceKey(${p}, slice)`, "a slice"]
            : ["store string", `fanoutStoreKey(${p}, store)`, "a store of FanoutLossStores"];
      return `// Fanout${kind}Key names the ${prefix} value of ${of} in FanoutBucket.
func Fanout${kind}Key(${params}) (string, error) { return ${call} }`;
    })
    .join("\n\n");
  const body = `// FanoutBucket holds fan-out's stored values. Generated from FANOUT_BUCKET.
const FanoutBucket = ${JSON.stringify(fanout.FANOUT_BUCKET)}

${constants("// The numbers of fan-out's slices and the bounds of its values' parts.", SIZES)}
${constants("// The version of a question and its answer, and the bounds of their parts.", QUESTION)}
${constants(
  "// The longest key that fan-out's key functions make, and the longest subject of each of fan-out's\n// keys, its bucket's $KV. prefix included.",
  SUBJECTS
)}
${constants("// The most bytes of an encoding of each of fan-out's stored values.", VALUES)}
// The stores that a loss value names. Generated from FANOUT_LOSS_STORES.
${goWordList("FanoutLossStore", "fanoutLossStores", "store", "FANOUT_LOSS_STORES", fanout.FANOUT_LOSS_STORES)}

${keys}

${renderGoForms(fanout.FANOUT_WIRE_FORMS, DOCS, ROOTS)}
`;
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-native-fanout.ts) from
// src/envoy-native-fanout.ts. DO NOT EDIT.

package native

${goImports(body)}

${body}`;
}
