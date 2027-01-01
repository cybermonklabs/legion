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
  brokerWakeSubject,
  contextSubject,
  copyFenceSubject,
  daemonReadSubject,
  daemonReplyPrefix,
  deadLetterSubject,
  dispatchAgentSubject,
  dispatchEndpointSubject,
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
  mergeStateSubject,
  noticeSubject,
  parseAgentInputSubject,
  parseMergeStateSubject,
  parseRoleChainSubject,
  projectWakeSubject,
  type RoleCallVerb,
  readNativeOrigin,
  repositoryAuthoritySubject,
  roleCallSubject,
  roleChainReplyPrefix,
  roleChainSubject,
  roleDeadLetterSubject,
  roleHoldersSubject,
  roleMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  sessionServiceReplyPrefix,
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

function vectors<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}.json`), "utf8")
  ) as T;
}

type Args = readonly (string | number)[];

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
  parsers: { fn: string; subject: string; want: string[] | null }[];
  sessionIds: { sid: string; native: boolean; legacy: boolean }[];
  merge_state_bound: { fill: string; repeat: number; bytes: number; valid: boolean }[];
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
    parsers: { fn: string; subject: string; want: string[] }[];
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
  roleCallSubject: (a) => roleCallSubject(text(a, 0) as RoleCallVerb, text(a, 1), text(a, 2)),
  roleHoldersSubject: (a) => roleHoldersSubject(text(a, 0)),
  sessionServiceReplyPrefix: (a) => sessionServiceReplyPrefix(text(a, 0), text(a, 1)),
  roleChainSubject: (a) => roleChainSubject(text(a, 0), text(a, 1)),
  roleChainReplyPrefix: (a) => roleChainReplyPrefix(text(a, 0), text(a, 1)),
  dispatchEndpointSubject: (a) => dispatchEndpointSubject(text(a, 0), text(a, 1)),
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
  brokerWakeSubject: (a) => brokerWakeSubject(text(a, 0)),
  noticeSubject: (a) => noticeSubject(text(a, 0), text(a, 1)),
  presenceKeySubject: (a) => presenceKeySubject(text(a, 0), text(a, 1)),
  legacyPositionKeySubject: (a) => legacyPositionKeySubject(text(a, 0)),
  nativePositionKeySubject: (a) => nativePositionKeySubject(text(a, 0), text(a, 1)),
  nativePositionDirectGetSubject: (a) => nativePositionDirectGetSubject(text(a, 0), text(a, 1)),
  predecessorProgressKeySubject: (a) =>
    predecessorProgressKeySubject(text(a, 0), text(a, 1), text(a, 2)),
  agentInputSubject: (a) => agentInputSubject(text(a, 0), text(a, 1), text(a, 2)),
  mergeStateSubject: (a) => mergeStateSubject(text(a, 0), text(a, 1), text(a, 2), text(a, 3)),
  dispatchAgentSubject: (a) => dispatchAgentSubject(text(a, 0), text(a, 1)),
};

test("the shared vectors hold every section", () => {
  expect(subjects.builders.length).toBeGreaterThanOrEqual(56);
  expect(subjects.refused.length).toBeGreaterThanOrEqual(81);
  expect(subjects.parsers.length).toBeGreaterThanOrEqual(48);
  expect(subjects.sessionIds.length).toBeGreaterThanOrEqual(29);
  expect(subjects.merge_state_bound.length).toBeGreaterThanOrEqual(4);
  expect(subjects.session_id_bound.native.length).toBeGreaterThanOrEqual(20);
  expect(subjects.wakes.length).toBeGreaterThanOrEqual(8);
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
  for (const { fn, args } of [
    ...subjects.refused,
    { fn: "mergeStateSubject", args: ["a\ud800b", "widgets", "7", "ses_a"] },
    { fn: "mergeStateSubject", args: ["acme", "a\ud800b", "7", "ses_a"] },
  ]) {
    const build = builders[fn];
    if (build === undefined) throw new Error(`the vectors name a builder, ${fn}, with no twin`);
    expect(() => build(args), `${fn}(${JSON.stringify(args)})`).toThrow();
  }
});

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
    if (fn === "noticeSubject" || fn === "dispatchAgentSubject") {
      expect({ want, project: read.project, ok: read.ok }).toEqual({
        want,
        project: text(args, 0),
        ok: true,
      });
    } else if (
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

function literalFamilyVectors(fn: string, want: string, constant: string): void {
  const rows = subjects.builders.filter((row) => row.fn === fn);
  expect(rows.map((row) => row.want)).toEqual([want]);
  expect(constant).toBe(want);
  expect(subjects.families).toContain(want);
  expect(subjectProjectFamilies()).toContain(want);
  expect(subjectProject(want)).toEqual(NO_PROJECT_READ);
}

describe("TestCatchupVisibilitySubjectVectors", () => {
  test("the builder's subject is its vector's, and its own row answers no project", () => {
    literalFamilyVectors(
      "catchupVisibilitySubject",
      "notifications.envoy.catchup.visibility",
      ENVOY_CATCHUP_VISIBILITY_SUBJECT
    );
  });
});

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

const SESSION_ID_BUILDERS = [
  "sessionMailboxSubject",
  "sessionLiveSubject",
  "contextSubject",
  "deadLetterSubject",
  "sessionReplyPrefix",
  "sessionServiceSubject",
  "roleCallSubject",
  "sessionServiceReplyPrefix",
  "transferKeySubject",
  "presenceKeySubject",
  "nativePositionKeySubject",
  "nativePositionDirectGetSubject",
  "predecessorProgressKeySubject",
  "agentInputSubject",
  "agentSubject",
  "legacyPositionKeySubject",
  "brokerWakeSubject",
  "noticeSubject",
  "mergeStateSubject",
  "dispatchAgentSubject",
];

const bound = subjects.session_id_bound;

function buildAt(row: BoundCase, bytes: number): string {
  const build = builders[row.fn];
  if (build === undefined) throw new Error(`the vectors name a builder, ${row.fn}, with no twin`);
  const sid = bound.fill.repeat(bytes);
  return build(row.args.map((arg) => arg.replaceAll("{sid}", sid)));
}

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

function clientLine(verb: string, ...args: string[]): string {
  return `${verb} ${args.join(" ")}\r\n`;
}

const BOUND_CTX = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace";

const NATIVE_REPLY_SUFFIX = `.${"a".repeat(RANDOM_ID_HEX_LENGTH)}.${"b".repeat(RANDOM_ID_HEX_LENGTH)}`;
const LARGEST_SIZE = "999999999";
const LARGEST_SUBSCRIPTION_ID = (2n ** 63n - 1n).toString();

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

function largestTokenWithin(linesAt: (bytes: number) => { text: string; limit: number }[]): number {
  const one = linesAt(1);
  const two = linesAt(2);
  let largest = Number.POSITIVE_INFINITY;
  one.forEach(({ text, limit }, i) => {
    const perByte = utf8Bytes(two[i]?.text ?? "") - utf8Bytes(text);
    if (perByte > 0) {
      largest = Math.min(largest, Math.floor((limit - utf8Bytes(text)) / perByte) + 1);
    }
  });
  return largest;
}

test("the native session-id bound is derived from both limits: at it every subject and whole line fits, one byte past it one does not", () => {
  expect(`.${"N".repeat(22)}.${"t".repeat(8)}`.length).toBeLessThanOrEqual(
    NATIVE_REPLY_SUFFIX.length
  );
  expect(`.${"N".repeat(22)}`.length).toBeLessThanOrEqual(NATIVE_REPLY_SUFFIX.length);

  const derived = largestTokenWithin(sentAt);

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

  test("each builder builds each caller's identity at the bound whose bytes outnumber its characters, and refuses it a byte longer", () => {
    const multiByte = (identity: string, bytes: number) =>
      utf8Bytes(identity) === bytes && utf8Bytes(identity) > [...identity].length;
    const missing: string[] = [];
    for (const fn of CHAIN_BUILDERS) {
      for (const caller of ENVOY_ROLE_CHAIN_CALLERS) {
        const atBound = subjects.builders.find(
          (row) =>
            row.fn === fn &&
            row.args[0] === caller &&
            multiByte(text(row.args, 1), ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES)
        );
        if (atBound === undefined) {
          missing.push(
            `${fn}(${caller}, an identity of ${ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES} bytes and fewer characters)`
          );
          continue;
        }
        const identity = text(atBound.args, 1);
        const longer = subjects.refused.some(
          (row) =>
            row.fn === fn &&
            row.args[0] === caller &&
            text(row.args, 1).startsWith(identity) &&
            multiByte(text(row.args, 1), utf8Bytes(identity) + 1)
        );
        if (!longer) missing.push(`a refused ${fn}(${caller}, that identity and one byte more)`);
      }
    }
    expect(missing).toEqual([]);
  });

  test("parseRoleChainSubject reads each request subject back and refuses whatever the builders refuse", () => {
    expect(chain.parse.length).toBeGreaterThanOrEqual(16);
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

test("the chain identity bound is derived from both limits: at it every subject and whole line fits, one byte past it one does not", () => {
  const derived = largestTokenWithin(chainSentAt);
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
    derived: ENVOY_ROLE_CHAIN_IDENTITY_MAX_BYTES,
    overTheLimitAtTheBound: [],
    acceptedOneBytePastTheBound: [],
    somethingBreaksOneBytePastTheBound: true,
  });
});

test("a public project's wake goes through legionProjectToken, and a private one is the shared wake behind the project's prefix", () => {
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

test("a private project's wake subject takes the longest key that fits and refuses one byte more", () => {
  const longest = "A".repeat(SUBJECT_MAX_BYTES - projectWakeSubject("A", true).length + 1);
  expect(projectWakeSubject(longest, true)).toHaveLength(SUBJECT_MAX_BYTES);
  expect(() => projectWakeSubject(`${longest}A`, true)).toThrow("longer than");
});

test("parseMergeStateSubject reads back mergeStateSubject's tokens and refuses every other subject", () => {
  const rows = subjects.parsers.filter((row) => row.fn === "parseMergeStateSubject");
  expect(rows.length).toBeGreaterThanOrEqual(17);
  expect({
    accepted: rows.some((row) => row.want !== null),
    refused: rows.some((row) => row.want === null),
  }).toEqual({ accepted: true, refused: true });
  expect({
    valid: subjects.merge_state_bound.some((row) => row.valid),
    invalid: subjects.merge_state_bound.some((row) => !row.valid),
  }).toEqual({ valid: true, invalid: true });
  for (const { subject, want } of rows) {
    const [owner, repo, pullRequest, sid] = want ?? [];
    expect({ subject, got: parseMergeStateSubject(subject) }).toEqual({
      subject,
      got: want === null ? undefined : { owner, repo, pullRequest, sid },
    });
  }
  for (const row of subjects.merge_state_bound) {
    const repo = row.fill.repeat(row.repeat);
    const subject = `notifications.github._._.merge_state.ses_a.acme.${repo}.7`;
    expect(utf8Bytes(subject)).toBe(row.bytes);
    const build = () => mergeStateSubject("acme", repo, "7", "ses_a");
    if (row.valid) {
      expect(build()).toBe(subject);
    } else {
      expect(build).toThrow();
    }
    expect(parseMergeStateSubject(subject), `${row.fill}: ${row.bytes} bytes`).toEqual(
      row.valid ? { owner: "acme", repo, pullRequest: "7", sid: "ses_a" } : undefined
    );
  }
});

test("parseMergeStateSubject reads a session id at the native bound back and refuses one a byte longer", () => {
  const rows = bound.parsers.filter((row) => row.fn === "parseMergeStateSubject");
  expect(rows.length).toBeGreaterThanOrEqual(1);
  for (const row of rows) {
    for (const bytes of [
      ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
      ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1,
    ]) {
      const sid = bound.fill.repeat(bytes);
      const [owner, repo, pullRequest, read] = row.want.map((token) =>
        token.replaceAll("{sid}", sid)
      );
      expect(
        parseMergeStateSubject(row.subject.replaceAll("{sid}", sid)),
        `${row.subject} with a ${bytes}-byte session id`
      ).toEqual(
        bytes <= ENVOY_NATIVE_SESSION_ID_MAX_BYTES
          ? { owner, repo, pullRequest, sid: read }
          : undefined
      );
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
