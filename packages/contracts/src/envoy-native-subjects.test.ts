import { expect, test } from "bun:test";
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
  ENVOY_AUTHORITY_PASS_SUBJECT,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_POSITIONS_BUCKET,
  ENVOY_PRESENCE_BUCKET,
  ENVOY_SESSION_ID_MAX_BYTES,
  ENVOY_TRANSFERS_BUCKET,
  envoyNativeFamilies,
  isLegacySessionId,
  isNativeSessionId,
  mailboxFenceSubject,
  parseAgentInputSubject,
  projectWakeSubject,
  readNativeOrigin,
  repositoryAuthoritySubject,
  roleMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  sessionServiceSubject,
  transferKeySubject,
} from "./envoy-native-subjects";
import { roleSessionSubject } from "./envoy-native-roles";
import { agentSubject, NO_PROJECT, SUBJECT_MAX_BYTES } from "./subject";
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
    fill: string;
    native: BoundCase[];
    legacy: BoundCase[];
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
  roleSessionSubject: (a) => roleSessionSubject(text(a, 0), text(a, 1), text(a, 2)),
  sessionReplyPrefix: (a) => sessionReplyPrefix(text(a, 0), text(a, 1)),
  copyFenceSubject: (a) => copyFenceSubject(a[0] as number),
  mailboxFenceSubject: (a) => mailboxFenceSubject(a[0] as number),
  deadLetterSubject: (a) => deadLetterSubject(text(a, 0), text(a, 1)),
  transferKeySubject: (a) => transferKeySubject(text(a, 0)),
  daemonReadSubject: (a) => daemonReadSubject(text(a, 0)),
  daemonReplyPrefix: (a) => daemonReplyPrefix(text(a, 0)),
  agentSubject: (a) => agentSubject(text(a, 0), text(a, 1)),
  authorityPassSubject: () => ENVOY_AUTHORITY_PASS_SUBJECT,
  agentInputCutSubject: () => AGENT_INPUT_CUT_SUBJECT,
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

test("a session id is one subject token of at most 3,926 bytes on the native path and 253 on the legacy path", () => {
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

// The native session-id bound is computed from the builders: each subject's length at a one-byte
// session id and at a two-byte one gives how many bytes each byte of the id adds, and so the
// longest id for which it fits SUBJECT_MAX_BYTES; a digest key adds none and bounds nothing. The
// least of those is the bound, so a builder whose subject grows lowers it and fails here, and a
// bound taken from the session mailbox subject alone, 3,931, fails as well.
test("the native session-id bound is the largest session id for which every session subject fits", () => {
  expect(ENVOY_NATIVE_SESSION_ID_MAX_BYTES).toBe(bound.native_max_bytes);
  expect(ENVOY_SESSION_ID_MAX_BYTES).toBe(bound.legacy_max_bytes);
  expect(ENVOY_NATIVE_SESSION_ID_MAX_BYTES).toBeLessThanOrEqual(3926);
  expect([...new Set([...bound.native, ...bound.legacy].map((row) => row.fn))].sort()).toEqual(
    [...SESSION_ID_BUILDERS].sort()
  );
  let computed = Number.POSITIVE_INFINITY;
  for (const row of bound.native) {
    const one = buildAt(row, 1).length;
    const perByte = buildAt(row, 2).length - one;
    if (perByte > 0) {
      computed = Math.min(computed, Math.floor((SUBJECT_MAX_BYTES - one) / perByte) + 1);
    }
  }
  expect(computed).toBe(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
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
