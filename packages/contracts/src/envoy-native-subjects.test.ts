import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  legacyPositionKeySubject,
  nativePositionDirectGetSubject,
  nativePositionKeySubject,
  predecessorProgressKeySubject,
  presenceKeySubject,
} from "./envoy-native-records";
import {
  AGENT_INPUT_CUT_SUBJECT,
  agentInputSubject,
  contextSubject,
  copyFenceSubject,
  daemonReadSubject,
  daemonReplyPrefix,
  deadLetterSubject,
  ENVOY_AUTHORITY_INDEX_SUBJECT,
  ENVOY_AUTHORITY_PASS_SUBJECT,
  ENVOY_CATCHUP_VISIBILITY_SUBJECT,
  ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES,
  ENVOY_DEAD_LETTER_PREFIX,
  ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_PRESENCE_BUCKET,
  ENVOY_ROLE_CHAIN_CALLERS,
  ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES,
  ENVOY_ROLE_CHAIN_VERB,
  ENVOY_ROLE_SERVICE_PREFIX,
  ENVOY_SESSION_ID_MAX_BYTES,
  ENVOY_TRANSFERS_BUCKET,
  envoyNativeFamilies,
  isLegacySessionId,
  isNativeSessionId,
  mailboxFenceSubject,
  parseAgentInputSubject,
  parseRoleChainSubject,
  projectWakeSubject,
  readNativeOrigin,
  repositoryAuthoritySubject,
  roleCatchupSubject,
  roleChainReplyPrefix,
  roleChainSubject,
  roleDeadLetterSubject,
  roleMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  sessionServiceSubject,
  transferKeySubject,
} from "./envoy-native-subjects";
import { RANDOM_ID_HEX_LENGTH } from "./envoy-native-text";
import {
  agentSubject,
  NATS_MAX_CONTROL_LINE_BYTES,
  NATS_SIZE_FIELD_MAX_DIGITS,
  NATS_SUBSCRIPTION_ID_MAX_DIGITS,
  NO_PROJECT,
  SUBJECT_MAX_BYTES,
} from "./subject";
import { subjectProject, subjectProjectFamilies } from "./subject-project";

// The native subject and agent-input vectors, fixtures/envoy-native/subjects.json and
// agent-input.json, which the Go builders run too (packages/envoy/listenerwire/native's
// subjects_vectors_test.go and agent_input_vectors_test.go): a case added for either language is
// run by both, so the two cannot drift apart.

function vectors<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}.json`), "utf8")
  ) as T;
}

type Args = readonly (string | number)[];

/** A builder of the session_id_bound section: its arguments hold `{sid}`, a session id of `fill`
 *  repeated, and its want, where it has one, holds it the same way. */
interface BoundCase {
  fn: string;
  args: string[];
  want?: string;
  refuses?: false;
}

const subjects = vectors<{
  families: string[];
  builders: { fn: string; args: Args; want: string }[];
  refused: { fn: string; args: Args }[];
  sessionIds: { sid: string; native: boolean; legacy: boolean }[];
  wakes: { project: string; private: boolean; want?: string; refused?: boolean }[];
  session_id_bound: {
    native_max_bytes: number;
    legacy_max_bytes: number;
    control_line_max_bytes: number;
    reply_suffix_max_bytes: number;
    size_field_max_digits: number;
    subscription_id_max_digits: number;
    fill: string;
    native: BoundCase[];
    legacy: BoundCase[];
  };
  role_chain: {
    identity_max_bytes: number;
    subject_max_bytes: number;
    control_line_max_bytes: number;
    reply_suffix_max_bytes: number;
    size_field_max_digits: number;
    fill: string;
    parse: { subject: string; caller?: string; identity?: string; refused?: boolean }[];
  };
}>("subjects");

const agentInput = vectors<{
  build: { token: string; session: string; kind: string; want?: string; refused?: boolean }[];
  parse: {
    subject: string;
    class: string;
    input?: Record<string, string>;
    reason?: string;
  }[];
  origin: {
    name: string;
    mailbox: string;
    subject: string;
    project: string;
    session: string;
    agent_input?: Record<string, string>;
    refused?: string;
  }[];
}>("agent-input");

const text = (args: Args, i: number) => args[i] as string;

const builders: Record<string, (args: Args) => string> = {
  sessionMailboxSubject: (a) => sessionMailboxSubject(text(a, 0), text(a, 1)),
  roleMailboxSubject: (a) => roleMailboxSubject(text(a, 0), text(a, 1)),
  sessionLiveSubject: (a) => sessionLiveSubject(text(a, 0), text(a, 1)),
  repositoryAuthoritySubject: (a) => repositoryAuthoritySubject(text(a, 0), text(a, 1)),
  contextSubject: (a) => contextSubject(text(a, 0), text(a, 1)),
  sessionServiceSubject: (a) => sessionServiceSubject(text(a, 0), text(a, 1), text(a, 2)),
  roleCatchupSubject: (a) => roleCatchupSubject(text(a, 0), text(a, 1)),
  roleChainSubject: (a) => roleChainSubject(text(a, 0), text(a, 1)),
  roleChainReplyPrefix: (a) => roleChainReplyPrefix(text(a, 0), text(a, 1)),
  sessionReplyPrefix: (a) => sessionReplyPrefix(text(a, 0), text(a, 1)),
  copyFenceSubject: (a) => copyFenceSubject(a[0] as number),
  mailboxFenceSubject: (a) => mailboxFenceSubject(a[0] as number),
  deadLetterSubject: (a) => deadLetterSubject(text(a, 0), text(a, 1)),
  roleDeadLetterSubject: (a) => roleDeadLetterSubject(text(a, 0), text(a, 1)),
  transferKeySubject: (a) => transferKeySubject(text(a, 0)),
  daemonReadSubject: (a) => daemonReadSubject(text(a, 0)),
  daemonReplyPrefix: (a) => daemonReplyPrefix(text(a, 0)),
  agentSubject: (a) => agentSubject(text(a, 0), text(a, 1)),
  authorityPassSubject: () => ENVOY_AUTHORITY_PASS_SUBJECT,
  authorityIndexSubject: () => ENVOY_AUTHORITY_INDEX_SUBJECT,
  agentInputCutSubject: () => AGENT_INPUT_CUT_SUBJECT,
  catchupVisibilitySubject: () => ENVOY_CATCHUP_VISIBILITY_SUBJECT,
  presenceKeySubject: (a) => presenceKeySubject(text(a, 0), text(a, 1)),
  legacyPositionKeySubject: (a) => legacyPositionKeySubject(text(a, 0)),
  nativePositionKeySubject: (a) => nativePositionKeySubject(text(a, 0), text(a, 1)),
  nativePositionDirectGetSubject: (a) => nativePositionDirectGetSubject(text(a, 0), text(a, 1)),
  predecessorProgressKeySubject: (a) =>
    predecessorProgressKeySubject(text(a, 0), text(a, 1), text(a, 2)),
  agentInputSubject: (a) => agentInputSubject(text(a, 0), text(a, 1), text(a, 2)),
};

// Each section held at least this many rows when this was written: a read that finds a handful,
// or none, passes while covering nothing.
test("the shared vectors hold every section", () => {
  expect(subjects.builders.length).toBeGreaterThanOrEqual(31);
  expect(subjects.refused.length).toBeGreaterThanOrEqual(30);
  expect(subjects.sessionIds.length).toBeGreaterThanOrEqual(29);
  expect(subjects.session_id_bound.native.length).toBeGreaterThanOrEqual(14);
  expect(subjects.wakes.length).toBeGreaterThanOrEqual(7);
  expect(agentInput.build.length).toBeGreaterThanOrEqual(10);
  expect(agentInput.parse.length).toBeGreaterThanOrEqual(22);
  expect(agentInput.origin.length).toBeGreaterThanOrEqual(11);
});

test("each native builder writes its vector's subject and refuses each refused argument", () => {
  for (const { fn, args, want } of subjects.builders) {
    const build = builders[fn];
    if (build === undefined) throw new Error(`the vectors name a builder, ${fn}, with no twin`);
    expect({ fn, args, got: build(args) }).toEqual({ fn, args, got: want });
  }
  for (const { fn, args } of subjects.refused) {
    const build = builders[fn];
    if (build === undefined) throw new Error(`the vectors name a builder, ${fn}, with no twin`);
    expect(() => build(args), `${fn}(${JSON.stringify(args)})`).toThrow();
  }
});

// Every native family and the transfer key subject answer no project; a presence or position key
// subject names no row, so a row added for those buckets fails here.
test("each native family has a row of subjectProject, and each native subject names no project", () => {
  expect(envoyNativeFamilies()).toEqual(subjects.families);
  const rows = subjectProjectFamilies();
  for (const family of subjects.families) {
    expect(rows).toContain(family);
    const subject = family.endsWith(">") ? `${family.slice(0, -1)}x` : family;
    expect({ subject, read: subjectProject(subject) }).toEqual({
      subject,
      read: { project: NO_PROJECT, repo: "", ok: true },
    });
  }
  for (const { fn, args, want } of subjects.builders) {
    const read = subjectProject(want);
    if (
      want.startsWith("notifications.envoy.") ||
      want.startsWith(`$KV.${ENVOY_TRANSFERS_BUCKET}.`)
    ) {
      expect({ want, project: read.project, ok: read.ok }).toEqual({
        want,
        project: NO_PROJECT,
        ok: true,
      });
    } else if (
      want.startsWith(`$KV.${ENVOY_PRESENCE_BUCKET}.`) ||
      want.startsWith(`$KV.${ENVOY_POSITIONS_BUCKET}.`)
    ) {
      expect({ want, read }).toEqual({ want, read: { project: "", repo: "", ok: false } });
    } else if (want.startsWith("$KV.")) {
      throw new Error(
        `${fn} writes ${want}, a key subject of a bucket this test names no answer for`
      );
    }
    if (fn === "roleMailboxSubject") expect(want.split(".")[4]).toBe(text(args, 0));
  }
});

// A native family answers no project whatever its tokens hold, a project key among them: a row
// that read a token after the family's prefix as a project would answer one here.
test("each native family's names answer no project even where a token is a project key", () => {
  for (const family of subjects.families.filter((candidate) => candidate.endsWith(">"))) {
    const subject = `${family.slice(0, -1)}INFRA.INFRA`;
    expect({ subject, read: subjectProject(subject) }).toEqual({
      subject,
      read: { project: NO_PROJECT, repo: "", ok: true },
    });
  }
});

const NO_PROJECT_READ = { project: NO_PROJECT, repo: "", ok: true };
const roleDeadLetters = subjects.builders.filter((row) => row.fn === "roleDeadLetterSubject");
const sessionDeadLetters = subjects.builders.filter((row) => row.fn === "deadLetterSubject");

// A role's dead-letter subject holds `r`, its project and its role after ENVOY_DEAD_LETTER_PREFIX,
// three tokens, and a session context's holds its session and context, two, a session id `r`'s
// included, so `notifications.envoy.deadletter.r.*.*` and `notifications.envoy.deadletter.*.*`
// match no common subject. Each subject is built here from its vector's arguments, so a builder
// that drops the `r` token fails here and not only at its vector. Both forms answer no project
// through the dead-letter family's one row.
describe("TestRoleDeadLetterSubjectsAreDisjointFromSessionSubjects", () => {
  const tokensAfterPrefix = (subject: string) =>
    subject.startsWith(ENVOY_DEAD_LETTER_PREFIX)
      ? subject.slice(ENVOY_DEAD_LETTER_PREFIX.length).split(".")
      : [];

  test("the vectors hold both forms, the session id r's among them", () => {
    expect(roleDeadLetters.length).toBeGreaterThanOrEqual(3);
    expect(sessionDeadLetters.map((row) => row.args[0])).toContain("r");
  });

  test("a role dead-letter subject has three tokens after the prefix and a session one two", () => {
    for (const { args } of roleDeadLetters) {
      const subject = roleDeadLetterSubject(text(args, 0), text(args, 1));
      expect({ subject, tokens: tokensAfterPrefix(subject) }).toEqual({
        subject,
        tokens: ["r", text(args, 0), text(args, 1)],
      });
    }
    for (const { args } of sessionDeadLetters) {
      const subject = deadLetterSubject(text(args, 0), text(args, 1));
      expect({ subject, tokens: tokensAfterPrefix(subject) }).toEqual({
        subject,
        tokens: [text(args, 0), text(args, 1)],
      });
    }
  });

  test("both forms answer no project through the dead-letter family's one row", () => {
    expect(
      subjectProjectFamilies().filter((family) => family.startsWith(ENVOY_DEAD_LETTER_PREFIX))
    ).toEqual([`${ENVOY_DEAD_LETTER_PREFIX}>`]);
    for (const { fn, args } of [...roleDeadLetters, ...sessionDeadLetters]) {
      const subject = builders[fn]?.(args) ?? "";
      expect({ subject, read: subjectProject(subject) }).toEqual({
        subject,
        read: NO_PROJECT_READ,
      });
    }
  });
});

// The refusal of a role one byte longer is the whole-subject bound's only when the vectors also
// hold that role a byte shorter, whose subject is exactly SUBJECT_MAX_BYTES.
test("the role dead-letter vectors hold a subject of SUBJECT_MAX_BYTES and refuse its role a byte longer", () => {
  const longest = roleDeadLetters.find(({ want }) => utf8Bytes(want) === SUBJECT_MAX_BYTES);
  if (longest === undefined) {
    throw new Error("no role dead-letter vector is SUBJECT_MAX_BYTES long");
  }
  const [project, role] = [text(longest.args, 0), text(longest.args, 1)];
  const longer = subjects.refused.filter(
    ({ fn, args }) =>
      fn === "roleDeadLetterSubject" &&
      args[0] === project &&
      text(args, 1).startsWith(role) &&
      utf8Bytes(text(args, 1)) === utf8Bytes(role) + 1
  );
  expect(longer.length).toBe(1);
});

// The one shared vector of builder `fn` is `want`, the subject constant is it, and the subject is
// a native family of its own whose subjectProject row answers no project.
function literalFamilyVectors(fn: string, want: string, constant: string): void {
  const rows = subjects.builders.filter((row) => row.fn === fn);
  expect(rows.map((row) => row.want)).toEqual([want]);
  expect(constant).toBe(want);
  expect(subjects.families).toContain(want);
  expect(subjectProjectFamilies()).toContain(want);
  expect(subjectProject(want)).toEqual(NO_PROJECT_READ);
}

// The catch-up visibility subject is one literal subject with no token after it, a family of its
// own that subjectProject names as it is and reads as no project.
describe("TestCatchupVisibilitySubjectVectors", () => {
  test("the builder's subject is its vector's, and its own row answers no project", () => {
    literalFamilyVectors(
      "catchupVisibilitySubject",
      "notifications.envoy.catchup.visibility",
      ENVOY_CATCHUP_VISIBILITY_SUBJECT
    );
  });
});

// The authority index subject is one literal subject with no token after it, a family of its own
// that subjectProject names as it is and reads as no project, as the pass subject is.
describe("TestAuthorityIndexSubjectVectors", () => {
  test("the builder's subject is its vector's, and its own row answers no project", () => {
    literalFamilyVectors(
      "authorityIndexSubject",
      "notifications.envoy.authority.index",
      ENVOY_AUTHORITY_INDEX_SUBJECT
    );
  });
});

test(`a session id is one subject token of at most ${ENVOY_NATIVE_SESSION_ID_MAX_BYTES} bytes on the native path and ${ENVOY_SESSION_ID_MAX_BYTES} on the legacy path`, () => {
  for (const { sid, native, legacy } of subjects.sessionIds) {
    expect({ sid, native: isNativeSessionId(sid), legacy: isLegacySessionId(sid) }).toEqual({
      sid,
      native,
      legacy,
    });
  }
});

// Every builder that takes a session id, each in the session_id_bound section: a builder added
// here without a case there, or a case of a builder gone, fails.
const SESSION_ID_BUILDERS = [
  "sessionMailboxSubject",
  "sessionLiveSubject",
  "contextSubject",
  "deadLetterSubject",
  "sessionReplyPrefix",
  "sessionServiceSubject",
  "roleCatchupSubject",
  "transferKeySubject",
  "presenceKeySubject",
  "nativePositionKeySubject",
  "nativePositionDirectGetSubject",
  "predecessorProgressKeySubject",
  "agentInputSubject",
  "agentSubject",
  "legacyPositionKeySubject",
];

const bound = subjects.session_id_bound;

/** `row`'s builder called with a session id of `bytes` bytes of the fill. */
function buildAt(row: BoundCase, bytes: number): string {
  const build = builders[row.fn];
  if (build === undefined) throw new Error(`the vectors name a builder, ${row.fn}, with no twin`);
  const sid = bound.fill.repeat(bytes);
  return build(row.args.map((arg) => arg.replaceAll("{sid}", sid)));
}

// The session_id_bound section names every builder that takes a session id, and its bounds and the
// inputs of the native bound are the exported ones, which the Go test holds to the same section.
test("the session-id bound vectors name every builder that takes a session id, with the exported bounds and limits", () => {
  expect({
    native: ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
    legacy: ENVOY_SESSION_ID_MAX_BYTES,
    controlLine: NATS_MAX_CONTROL_LINE_BYTES,
    replySuffix: ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES,
    sizeField: NATS_SIZE_FIELD_MAX_DIGITS,
    subscriptionId: NATS_SUBSCRIPTION_ID_MAX_DIGITS,
  }).toEqual({
    native: bound.native_max_bytes,
    legacy: bound.legacy_max_bytes,
    controlLine: bound.control_line_max_bytes,
    replySuffix: bound.reply_suffix_max_bytes,
    sizeField: bound.size_field_max_digits,
    subscriptionId: bound.subscription_id_max_digits,
  });
  expect({
    controlLine: bound.control_line_max_bytes,
    replySuffix: bound.reply_suffix_max_bytes,
  }).toEqual({
    controlLine: 4096,
    replySuffix: 66,
  });
  expect([...new Set([...bound.native, ...bound.legacy].map((row) => row.fn))].sort()).toEqual(
    [...SESSION_ID_BUILDERS].sort()
  );
});

/** One whole protocol line a client sends: its verb, each argument after a space, and CRLF. */
function clientLine(verb: string, ...args: string[]): string {
  return `${verb} ${args.join(" ")}\r\n`;
}

/** A context id for the reply prefixes of the bound's lines. */
const BOUND_CTX = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace";

// The inputs of the bound, built as their sources build them: the native libraries' reply suffix, a
// dot and a 128-bit hexadecimal inbox id, then a dot and a request id of the same form; the largest
// size field nats-server's parseSize reads, 999,999,999; and nats.go's largest subscription id, the
// largest int64.
const NATIVE_REPLY_SUFFIX = `.${"a".repeat(RANDOM_ID_HEX_LENGTH)}.${"b".repeat(RANDOM_ID_HEX_LENGTH)}`;
const LARGEST_SIZE = "999999999";
const LARGEST_SUBSCRIPTION_ID = (2n ** 63n - 1n).toString();

/** What a session's client sends for a session id of `bytes` bytes of the fill: each session
 *  subject the bound's native cases build, each reply subject (the session's reply prefix and the
 *  native reply suffix) and each line that carries them. The session subjects are built by string
 *  from the case at the bound when `bytes` is past it, where the builders refuse the session id. A
 *  builder that refuses a session id at or below the bound is an entry no limit admits. */
function sentAt(bytes: number): { name: string; text: string; limit: number }[] {
  const sid = bound.fill.repeat(bytes);
  const atBound = bound.fill.repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const withSid = (built: string) =>
    bytes > ENVOY_NATIVE_SESSION_ID_MAX_BYTES ? built.replace(atBound, sid) : built;
  const at = Math.min(bytes, ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const reply = withSid(sessionReplyPrefix(bound.fill.repeat(at), BOUND_CTX)) + NATIVE_REPLY_SUFFIX;
  const sent = [{ name: "the reply subject", text: reply, limit: SUBJECT_MAX_BYTES }];
  for (const row of bound.native) {
    const name = `${row.fn}(${row.args.join(", ")})`;
    let subject: string;
    try {
      subject = withSid(buildAt(row, at));
    } catch (error) {
      const why = (error as Error).message.split(":")[0];
      sent.push({ name: `${name} refused at ${at} bytes (${why})`, text: "x", limit: 0 });
      continue;
    }
    sent.push(
      { name, text: subject, limit: SUBJECT_MAX_BYTES },
      {
        name: `PUB of ${name}`,
        text: clientLine("PUB", subject, reply, LARGEST_SIZE),
        limit: NATS_MAX_CONTROL_LINE_BYTES,
      },
      {
        name: `HPUB of ${name}`,
        text: clientLine("HPUB", subject, reply, LARGEST_SIZE, LARGEST_SIZE),
        limit: NATS_MAX_CONTROL_LINE_BYTES,
      },
      {
        name: `SUB of ${name}`,
        text: clientLine("SUB", subject, LARGEST_SUBSCRIPTION_ID),
        limit: NATS_MAX_CONTROL_LINE_BYTES,
      }
    );
  }
  sent.push({
    name: "SUB of the reply subject",
    text: clientLine("SUB", reply, LARGEST_SUBSCRIPTION_ID),
    limit: NATS_MAX_CONTROL_LINE_BYTES,
  });
  return sent;
}

// The twin of TestNativeSessionIDBoundFitsEveryLine. Each line is measured whole: its verb, its
// spaces and its closing CRLF, a few bytes more than the argument nats-server measures against its
// max_control_line. The bound is derived from the two limits with the builders: each subject's,
// reply subject's and line's length at a one-byte and a two-byte session id gives what each byte
// of the id adds, and so the longest id for which it fits its limit. That is the exported bound, at
// it every subject and line fits, among them a presence put's request on the presence key of the
// longest instance id, and one byte past it the builders refuse the id and the same subjects and
// lines built by string break a limit, so the bound is the largest that fits.
test("the native session-id bound is derived from both limits: at it every subject and whole line fits, one byte past it one does not", () => {
  // nats.go's and nats.js's mux suffix, a dot, a 22-character NUID, a dot and an 8-character token,
  // and nats.js's inbox with no mux, a dot and a NUID, are within the native libraries' suffix.
  expect(`.${"N".repeat(22)}.${"t".repeat(8)}`.length).toBeLessThanOrEqual(
    NATIVE_REPLY_SUFFIX.length
  );
  expect(`.${"N".repeat(22)}`.length).toBeLessThanOrEqual(NATIVE_REPLY_SUFFIX.length);

  const one = sentAt(1);
  const two = sentAt(2);
  let derived = Number.POSITIVE_INFINITY;
  one.forEach(({ text, limit }, i) => {
    const perByte = utf8Bytes(two[i]?.text ?? "") - utf8Bytes(text);
    if (perByte > 0) {
      derived = Math.min(derived, Math.floor((limit - utf8Bytes(text)) / perByte) + 1);
    }
  });

  // A presence put's request: HPUB on the presence key of the longest instance id, whose token is
  // 86 characters, with the longest reply subject.
  const instance = bound.native.find((row) => row.fn === "presenceKeySubject" && row.args[1] !== "")
    ?.args[1];
  const atTheBound = sentAt(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const presencePut = atTheBound.find(
    ({ name }) => name === `HPUB of presenceKeySubject({sid}, ${instance})`
  );
  const over = ({ text, limit }: { text: string; limit: number }) => utf8Bytes(text) > limit;
  const accepted = bound.native.flatMap((row) => {
    if (row.refuses === false) return [];
    try {
      buildAt(row, ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1);
      return [row.fn];
    } catch {
      return [];
    }
  });
  // Every check at once, so a failure names each part that broke: the inputs as their sources
  // build them, the derived bound, the presence put's whole line at the bound, every subject and
  // whole line past its limit at the bound, every builder that takes the id one byte past it, and
  // whether anything breaks one byte past it.
  expect({
    replySuffix: NATIVE_REPLY_SUFFIX.length,
    sizeField: LARGEST_SIZE.length,
    subscriptionId: LARGEST_SUBSCRIPTION_ID.length,
    derived,
    belowThePresenceKeyAlone: ENVOY_NATIVE_SESSION_ID_MAX_BYTES < 3926,
    admitsEveryLegacyId: ENVOY_NATIVE_SESSION_ID_MAX_BYTES >= ENVOY_SESSION_ID_MAX_BYTES + 1,
    instanceIdBytes: utf8Bytes(instance ?? ""),
    presencePutLineFits:
      presencePut !== undefined && utf8Bytes(presencePut.text) <= NATS_MAX_CONTROL_LINE_BYTES,
    overTheLimitAtTheBound: atTheBound
      .filter(over)
      .map(
        ({ name, text, limit }) => `${name}: ${utf8Bytes(text)} bytes, measured whole, > ${limit}`
      ),
    acceptedOneBytePastTheBound: accepted,
    somethingBreaksOneBytePastTheBound: sentAt(ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1).some(over),
  }).toEqual({
    replySuffix: ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES,
    sizeField: NATS_SIZE_FIELD_MAX_DIGITS,
    subscriptionId: NATS_SUBSCRIPTION_ID_MAX_DIGITS,
    derived: ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
    belowThePresenceKeyAlone: true,
    admitsEveryLegacyId: true,
    instanceIdBytes: ENVOY_CLIENT_INSTANCE_ID_MAX_BYTES,
    presencePutLineFits: true,
    overTheLimitAtTheBound: [],
    acceptedOneBytePastTheBound: [],
    somethingBreaksOneBytePastTheBound: true,
  });
});

// Each native builder takes a 254-byte session id, past the legacy bound, and one at the native
// bound, to a subject of at most SUBJECT_MAX_BYTES, the presence key of the longest instance id
// among them, and refuses one a byte past the bound; the legacy key takes the legacy bound and
// refuses a byte more. Today's agentSubject checks no session id, so it is only built.
test("each native builder takes a session id up to the native bound and refuses a longer one", () => {
  for (const row of bound.native) {
    for (const bytes of [ENVOY_SESSION_ID_MAX_BYTES + 1, ENVOY_NATIVE_SESSION_ID_MAX_BYTES]) {
      const got = buildAt(row, bytes);
      expect(utf8Bytes(got), `${row.fn} at ${bytes} bytes`).toBeLessThanOrEqual(SUBJECT_MAX_BYTES);
      if (row.want !== undefined) {
        expect({ fn: row.fn, bytes, got }).toEqual({
          fn: row.fn,
          bytes,
          got: row.want.replaceAll("{sid}", bound.fill.repeat(bytes)),
        });
      }
    }
    if (row.refuses !== false) {
      expect(
        () => buildAt(row, ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1),
        `${row.fn} one byte past the native bound`
      ).toThrow();
    }
  }
  for (const row of bound.legacy) {
    expect(buildAt(row, ENVOY_SESSION_ID_MAX_BYTES)).toBe(
      (row.want ?? "").replaceAll("{sid}", bound.fill.repeat(ENVOY_SESSION_ID_MAX_BYTES))
    );
    expect(() => buildAt(row, ENVOY_SESSION_ID_MAX_BYTES + 1), row.fn).toThrow();
  }
});

const chain = subjects.role_chain;
const CHAIN_BUILDERS = ["roleChainSubject", "roleChainReplyPrefix"];

// The twin of TestRoleChainSubjectVectors. The role_chain section's identity bound and the inputs
// it is derived from are the exported ones. For each builder and each caller the vectors build an
// identity at the bound and refuse that identity a byte longer, so the refusal is the bound's. The
// parser reads each request subject the vectors build back to its caller and identity, refuses
// each parse case the vectors refuse, and refuses each request subject built by string from a
// refused row's arguments, so it refuses whatever the builders refuse.
describe("TestRoleChainSubjectVectors", () => {
  test("the section's identity bound and its inputs are the exported ones", () => {
    expect({
      identity: ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES,
      subject: SUBJECT_MAX_BYTES,
      controlLine: NATS_MAX_CONTROL_LINE_BYTES,
      replySuffix: ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES,
      sizeField: NATS_SIZE_FIELD_MAX_DIGITS,
    }).toEqual({
      identity: chain.identity_max_bytes,
      subject: chain.subject_max_bytes,
      controlLine: chain.control_line_max_bytes,
      replySuffix: chain.reply_suffix_max_bytes,
      sizeField: chain.size_field_max_digits,
    });
  });

  test("each builder builds each caller's identity at the bound and refuses it a byte longer", () => {
    const missing: string[] = [];
    for (const fn of CHAIN_BUILDERS) {
      for (const caller of ENVOY_ROLE_CHAIN_CALLERS) {
        const atBound = subjects.builders.find(
          (row) =>
            row.fn === fn &&
            row.args[0] === caller &&
            utf8Bytes(text(row.args, 1)) === ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES
        );
        if (atBound === undefined) {
          missing.push(
            `${fn}(${caller}, an identity of ${ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES} bytes)`
          );
          continue;
        }
        const identity = text(atBound.args, 1);
        const longer = subjects.refused.some(
          (row) =>
            row.fn === fn &&
            row.args[0] === caller &&
            text(row.args, 1).startsWith(identity) &&
            utf8Bytes(text(row.args, 1)) === utf8Bytes(identity) + 1
        );
        if (!longer) missing.push(`a refused ${fn}(${caller}, that identity and one byte more)`);
      }
    }
    expect(missing).toEqual([]);
  });

  test("parseRoleChainSubject reads each request subject back and refuses whatever the builders refuse", () => {
    expect(chain.parse.length).toBeGreaterThanOrEqual(12);
    for (const row of chain.parse) {
      expect<unknown>({ subject: row.subject, got: parseRoleChainSubject(row.subject) }).toEqual({
        subject: row.subject,
        got: row.refused ? undefined : { caller: row.caller, identity: row.identity },
      });
    }
    for (const { args, want } of subjects.builders.filter((row) => row.fn === "roleChainSubject")) {
      expect<unknown>({ want, got: parseRoleChainSubject(want) }).toEqual({
        want,
        got: { caller: text(args, 0), identity: text(args, 1) },
      });
    }
    for (const { args } of subjects.refused.filter((row) => row.fn === "roleChainSubject")) {
      const subject = `${ENVOY_ROLE_SERVICE_PREFIX}${ENVOY_ROLE_CHAIN_VERB}.${text(args, 0)}.${text(args, 1)}`;
      expect({ subject, got: parseRoleChainSubject(subject) }).toEqual({ subject, got: undefined });
    }
  });
});

/** What a chain caller sends for an identity of `bytes` bytes of the fill: each caller's request
 *  subject and reply subject (its reply prefix and the native reply suffix), and the PUB and HPUB
 *  lines that carry them. Past the bound, where the builders refuse the identity, each is the one
 *  at the bound with the longer identity put in by string. */
function chainSentAt(bytes: number): { name: string; text: string; limit: number }[] {
  const at = Math.min(bytes, ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES);
  const atBound = chain.fill.repeat(ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES);
  const withIdentity = (built: string) =>
    bytes > ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES
      ? built.replace(atBound, chain.fill.repeat(bytes))
      : built;
  return ENVOY_ROLE_CHAIN_CALLERS.flatMap((caller) => {
    const identity = chain.fill.repeat(at);
    const subject = withIdentity(roleChainSubject(caller, identity));
    const reply = withIdentity(roleChainReplyPrefix(caller, identity)) + NATIVE_REPLY_SUFFIX;
    return [
      { name: `${caller}'s request subject`, text: subject, limit: SUBJECT_MAX_BYTES },
      { name: `${caller}'s reply subject`, text: reply, limit: SUBJECT_MAX_BYTES },
      {
        name: `PUB of ${caller}'s request`,
        text: clientLine("PUB", subject, reply, LARGEST_SIZE),
        limit: NATS_MAX_CONTROL_LINE_BYTES,
      },
      {
        name: `HPUB of ${caller}'s request`,
        text: clientLine("HPUB", subject, reply, LARGEST_SIZE, LARGEST_SIZE),
        limit: NATS_MAX_CONTROL_LINE_BYTES,
      },
    ];
  });
}

// The chain identity bound is derived from both limits with the builders, as the native session-id
// bound is: each subject's, reply subject's and line's length at a one-byte and a two-byte identity
// gives what each byte of it adds, and so the longest identity for which it fits its limit. That is
// the exported bound. At it every subject and whole line of both callers fits; one byte past it
// both builders refuse the identity for each caller, and the same subjects and lines built by
// string break a limit, so the bound is the largest that fits.
test("the chain identity bound is derived from both limits: at it every subject and whole line fits, one byte past it one does not", () => {
  const one = chainSentAt(1);
  const two = chainSentAt(2);
  let derived = Number.POSITIVE_INFINITY;
  one.forEach(({ text, limit }, i) => {
    const perByte = utf8Bytes(two[i]?.text ?? "") - utf8Bytes(text);
    if (perByte > 0) {
      derived = Math.min(derived, Math.floor((limit - utf8Bytes(text)) / perByte) + 1);
    }
  });
  const over = ({ text, limit }: { text: string; limit: number }) => utf8Bytes(text) > limit;
  const past = chain.fill.repeat(ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES + 1);
  const accepted = ENVOY_ROLE_CHAIN_CALLERS.flatMap((caller) =>
    [roleChainSubject, roleChainReplyPrefix].flatMap((build) => {
      try {
        build(caller, past);
        return [`${build.name}(${caller})`];
      } catch {
        return [];
      }
    })
  );
  expect({
    replySuffix: NATIVE_REPLY_SUFFIX.length,
    sizeField: LARGEST_SIZE.length,
    derived,
    overTheLimitAtTheBound: chainSentAt(ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES)
      .filter(over)
      .map(
        ({ name, text, limit }) => `${name}: ${utf8Bytes(text)} bytes, measured whole, > ${limit}`
      ),
    acceptedOneBytePastTheBound: accepted,
    somethingBreaksOneBytePastTheBound: chainSentAt(ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES + 1).some(
      over
    ),
  }).toEqual({
    replySuffix: ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES,
    sizeField: NATS_SIZE_FIELD_MAX_DIGITS,
    derived: ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES,
    overTheLimitAtTheBound: [],
    acceptedOneBytePastTheBound: [],
    somethingBreaksOneBytePastTheBound: true,
  });
});

test("a project's wake goes through legionProjectToken, and a private one keeps its prefix", () => {
  for (const row of subjects.wakes) {
    const wake = () => projectWakeSubject(row.project, row.private);
    if (row.refused) {
      expect(wake, row.project).toThrow();
    } else {
      expect<unknown>({ project: row.project, got: wake() }).toEqual({
        project: row.project,
        got: row.want,
      });
    }
  }
});

test("agentInputSubject builds each family subject and refuses what its vector refuses", () => {
  for (const row of agentInput.build) {
    const build = () => agentInputSubject(row.token, row.session, row.kind);
    if (row.refused) {
      expect(build, JSON.stringify(row)).toThrow();
    } else {
      expect<unknown>({ row, got: build() }).toEqual({ row, got: row.want });
    }
  }
});

test("parseAgentInputSubject tells the family, a malformed subject and one outside apart", () => {
  for (const row of agentInput.parse) {
    const want: unknown =
      row.class === "agent_input"
        ? { class: "agent_input", input: row.input }
        : row.class === "malformed"
          ? { class: "malformed", reason: row.reason }
          : { class: "outside" };
    expect<unknown>({ subject: row.subject, got: parseAgentInputSubject(row.subject) }).toEqual({
      subject: row.subject,
      got: want,
    });
    if (row.class === "agent_input") {
      expect(subjectProject(row.subject).project).toBe(row.input?.project ?? "");
    }
  }
});

test("readNativeOrigin gives each copy its origin, or its agent_input_refused case", () => {
  for (const row of agentInput.origin) {
    const got = readNativeOrigin({
      mailboxSubject: row.mailbox,
      originSubject: row.subject,
      originProject: row.project,
      session: row.session,
    });
    const want: unknown = row.refused
      ? { refused: { reason: "agent_input_refused", case: row.refused } }
      : {
          origin: {
            subject: row.subject,
            project: row.project,
            ...(row.agent_input ? { agentInput: row.agent_input } : {}),
          },
        };
    expect<unknown>({ name: row.name, got }).toEqual({ name: row.name, got: want });
  }
});

// The Go builders take a fence partition as a uint64 (native.CopyFenceSubject and
// native.MailboxFenceSubject), and buildFanoutMarkerHeader and buildFanoutCopyHeader here write the
// mailbox fence of any bigint partition up to 2^64 - 1. These are the subjects the Go builders write
// for 2^53 and 2^64 - 1; 2^64 - 1 is no number JavaScript holds exactly, so it goes in as a bigint.
for (const [partition, copyFence, mailboxFence] of [
  [
    9007199254740992,
    "notifications.envoy.fanout.owner.9007199254740992",
    "notifications.envoy.mailbox.fence.9007199254740992",
  ],
  [
    18446744073709551615n as unknown as number,
    "notifications.envoy.fanout.owner.18446744073709551615",
    "notifications.envoy.mailbox.fence.18446744073709551615",
  ],
] as const) {
  test(`copyFenceSubject(${partition}) is the Go builder's subject`, () => {
    expect(copyFenceSubject(partition)).toBe(copyFence);
  });
  test(`mailboxFenceSubject(${partition}) is the Go builder's subject`, () => {
    expect(mailboxFenceSubject(partition)).toBe(mailboxFence);
  });
}

// A number past 2^53 is written as the exact uint64 it holds, never as String's shortest decimal
// (1152921504606847000 for 2^60), and a partition that is no uint64 is refused, whichever type it
// comes in.
test("a fence partition is written as its exact uint64, and one that is no uint64 is refused", () => {
  expect(copyFenceSubject(2 ** 60)).toBe("notifications.envoy.fanout.owner.1152921504606846976");
  expect(mailboxFenceSubject(0n)).toBe("notifications.envoy.mailbox.fence.0");
  for (const partition of [
    -1,
    -1n,
    0.5,
    Number.NaN,
    Number.POSITIVE_INFINITY,
    Number.NEGATIVE_INFINITY,
    2 ** 64,
    2n ** 64n,
  ]) {
    expect(() => copyFenceSubject(partition)).toThrow();
    expect(() => mailboxFenceSubject(partition)).toThrow();
  }
});
