import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamHistoryPage,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { AgentStreamChildren } from "@legion/pi-shared/agent-stream-children";
import type { HostSessionFiles, SessionContext } from "@legion/pi-shared/pi-types";
import { settledInRealTime } from "@legion/test-fixtures/fake-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { SubagentTranscripts } from "./subagent-transcripts";
import { createTranscriptSources, TRANSCRIPT_SOURCES_WAIT_MS } from "./transcript-sources";

const temporary = temporaryDirectories("transcript-sources");
let root = "";
const bucket = (name: string): string => path.join(root, name);

beforeEach(() => {
  root = temporary();
});

afterEach(() => {
  jest.useRealTimers();
});

interface Header {
  readonly id: string;
  readonly parentSession?: unknown;
  readonly seanceSource?: string;
  readonly additionalDirectories?: readonly string[];
}

function fileOf(id: string, project = "project"): string {
  return path.join(bucket(project), `2026-12-28T00-00-00-000Z_${id}.jsonl`);
}

function lines(...rows: readonly object[]): string {
  return rows.map((row) => `${JSON.stringify(row)}\n`).join("");
}

function headerLine(header: Header): object {
  const record = { type: "session", version: 3, timestamp: "2026-12-28T00:00:00.000Z", cwd: root };
  return { ...record, ...header };
}

function saved(header: Header, project = "project", ...entries: readonly object[]): string {
  const file = fileOf(header.id, project);
  mkdirSync(path.dirname(file), { recursive: true });
  const title = { type: "title", v: 1, title: "", updatedAt: "2026-12-28T00:00:00.000Z", pad: " " };
  writeFileSync(file, lines(title, headerLine(header), ...entries));
  return file;
}

const said = (text: string): object => ({
  type: "message",
  message: { role: "user", content: [{ type: "text", text }] },
});

const imported = {
  type: "custom",
  customType: "foreign_session_import",
  data: { source: "claude", sourceId: "claude-session", sourcePath: "/x/claude-session.jsonl" },
};

const mode = (name: string, data?: object): object => ({ type: "mode_change", mode: name, data });
const PLANNING = mode("plan", { planFilePath: "local://case-plan.md" });
const APPROVED = mode("none", { approvedPlanFilePath: "local://case-plan.md" });
const withoutRecord = [
  { ...said("Its question"), id: "claude-0001-user-1" },
  { ...said("Another question"), id: "codex-1" },
  { ...said("A third question"), id: "agy-1" },
];
const speaksOfModels = {
  type: "message",
  message: { role: "toolResult", content: [], details: { model: { id: "claude-sonnet-4-5" } } },
};

const files: HostSessionFiles = {
  findSessionFiles: async (id, sessionsRoot) =>
    sessionsRoot === undefined
      ? []
      : [...new Bun.Glob(`*/*_${id}*.jsonl`).scanSync({ absolute: true, cwd: sessionsRoot })],
};

type Manager = SessionContext["sessionManager"];

interface Kept {
  readonly file?: string;
  readonly entries?: readonly unknown[];
  readonly skipped?: number;
}

function manager(header: Header | null | undefined, options: Kept = {}): Manager {
  const id = header?.id ?? "unread";
  const shown = header && headerLine(header);
  return {
    ensureOnDisk: async () => undefined,
    getEntries: () => options.entries ?? [],
    getSessionFile: () => options.file,
    getSessionId: () => id,
    ...(options.skipped === undefined ? {} : { loadedMalformedRecords: options.skipped }),
    ...(shown === undefined
      ? {}
      : { getHeader: () => shown as { readonly parentSession?: string } | null }),
  };
}

async function sourcesOf(
  header: Header | null | undefined,
  options: Kept = {},
  hostFiles: () => HostSessionFiles | undefined = () => files
): Promise<{ readonly first: TranscriptSources; readonly read: TranscriptSources }> {
  const session = manager(header, options);
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: hostFiles,
    session: () => session,
  });
  const first = sources.current(session.getSessionId());
  await sources.reading();
  return { first, read: sources.current(session.getSessionId()) };
}

test("a session whose header names no parent comes from none", async () => {
  const file = saved({ id: "root" });
  expect((await sourcesOf({ id: "root" }, { file })).read).toEqual({ kind: "none" });
});

test("a chain of forks names each session, by the id or the path that each header holds", async () => {
  saved({ id: "grandparent" });
  const parent = saved({ id: "parent", parentSession: "grandparent" }, "another-project");
  const file = saved({ id: "fork", parentSession: parent });
  const { first, read } = await sourcesOf({ id: "fork", parentSession: parent }, { file });
  expect(read).toEqual({ kind: "sessions", sessions: ["parent", "grandparent"] });
  expect(first).toEqual({ kind: "incomplete", sessions: ["parent"] });
});

test("a parent whose header cannot be read is named, and the list says that it may lack some", async () => {
  const incomplete: TranscriptSources = { kind: "incomplete", sessions: ["gone"] };
  for (const parentSession of ["gone", fileOf("gone")]) {
    const file = saved({ id: "orphan", parentSession });
    expect((await sourcesOf({ id: "orphan", parentSession }, { file })).read).toEqual(incomplete);
  }
  saved({ id: "middle", parentSession: "gone" });
  const file = saved({ id: "leaf", parentSession: "middle" });
  expect((await sourcesOf({ id: "leaf", parentSession: "middle" }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: ["middle", "gone"],
  });
});

test("a path that holds no id names nothing, and is no transcript from none", async () => {
  const parentSession = path.join(root, "imported.jsonl");
  writeFileSync(parentSession, lines(headerLine({ id: "parent" })));
  const file = saved({ id: "fork", parentSession });
  expect((await sourcesOf({ id: "fork", parentSession }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: [],
  });
});

test("a host that shows no header, or serves no way to read another session's, cannot tell", async () => {
  for (const header of [undefined, null]) {
    expect((await sourcesOf(header)).read).toEqual({ kind: "incomplete", sessions: [] });
  }
  saved({ id: "root" });
  const fork = { id: "fork", parentSession: "root" };
  expect((await sourcesOf(fork, { file: saved(fork) }, () => undefined)).read).toEqual({
    kind: "incomplete",
    sessions: ["root"],
  });
});

test("headers that name each other end the chain as a list that may lack some", async () => {
  saved({ id: "one", parentSession: "two" });
  const file = saved({ id: "two", parentSession: "one" });
  expect((await sourcesOf({ id: "two", parentSession: "one" }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: ["one"],
  });
});

test("a chain past the bound is read no further, and is no complete list", async () => {
  const chain = Array.from({ length: 130 }, (_, index) => `link-${index + 1_000}`);
  for (const [index, id] of chain.entries()) {
    const parentSession = chain[index + 1];
    saved({ id, ...(parentSession === undefined ? {} : { parentSession }) });
  }
  let searches = 0;
  const counting: HostSessionFiles = {
    findSessionFiles: (id, sessionsRoot) => {
      searches += 1;
      return files.findSessionFiles(id, sessionsRoot);
    },
  };
  const session = manager(
    { id: "link-1000", parentSession: "link-1001" },
    { file: fileOf("link-1000") }
  );
  const read = Promise.withResolvers<void>();
  const sources = createTranscriptSources({
    changed: () => read.resolve(),
    files: () => counting,
    session: () => session,
  });
  sources.current("link-1000");
  await read.promise;
  expect(sources.current("link-1000")).toEqual({
    kind: "incomplete",
    sessions: chain.slice(1, 101),
  });
  expect(searches).toBe(100);
});

test("a session that the host imported from another agent names that one's session, and cannot tell what it came from", async () => {
  const file = saved({ id: "imported" }, "project", said("Its question"), imported);
  expect((await sourcesOf({ id: "imported" }, { file })).read).toEqual({
    kind: "incomplete",
    sessions: ["claude-session"],
  });
});

const CHAIN: TranscriptSources = { kind: "sessions", sessions: ["parent", "root"] };
const NAMED: TranscriptSources = { kind: "incomplete", sessions: ["parent", "root"] };
const PARENT_ALONE: TranscriptSources = { kind: "incomplete", sessions: ["parent"] };
const IMPORTED: TranscriptSources = {
  kind: "incomplete",
  sessions: ["parent", "root", "claude-session"],
};
const MIB = 1 << 20;

function acrossTheBorder(file: string): void {
  const begin = Bun.file(file).size + lines(said("")).length;
  const name = lines(imported).indexOf("foreign_session_import");
  appendFileSync(file, lines(said("y".repeat(MIB - begin - name - 8)), imported));
}

test.each<[string, TranscriptSources, (parent: string, root: string, fork: string) => void]>([
  ["is whole", CHAIN, () => undefined],
  [
    "has a header far longer than the host's own reader reads",
    CHAIN,
    () => {
      const additionalDirectories = Array.from(
        { length: 1_500 },
        (_, at) => `/work/directory-${at}`
      );
      saved({ id: "parent", additionalDirectories, parentSession: "root" });
    },
  ],
  [
    "only speaks of an import",
    CHAIN,
    (parent) => appendFileSync(parent, lines(said(JSON.stringify(imported)))),
  ],
  [
    "holds an import entry in the parent's file",
    { kind: "incomplete", sessions: ["parent", "claude-session", "root"] },
    (parent) => appendFileSync(parent, lines(said("x".repeat(3 * MIB)), imported, said("more"))),
  ],
  [
    "holds an import entry across two reads of the last file",
    IMPORTED,
    (_, last) => acrossTheBorder(last),
  ],
  [
    "holds an import entry that cannot be parsed",
    NAMED,
    (_, last) => appendFileSync(last, JSON.stringify(imported).slice(0, -20)),
  ],
  [
    "began with a plan that was approved in another session",
    NAMED,
    (_, last) => appendFileSync(last, lines(APPROVED, said("Plan approved."))),
  ],
  [
    "began with such a plan and later made one of its own",
    NAMED,
    (_, last) => appendFileSync(last, lines(APPROVED, said("Go."), PLANNING, APPROVED)),
  ],
  [
    "made and approved its own plan",
    CHAIN,
    (_, last) => appendFileSync(last, lines(PLANNING, said("Plan it."), mode("none"), APPROVED)),
  ],
  [
    "holds an approval that cannot be parsed",
    NAMED,
    (_, last) => appendFileSync(last, JSON.stringify(APPROVED).slice(0, -2)),
  ],
  [
    "was a subagent of another session",
    NAMED,
    (_, last) => appendFileSync(last, lines({ type: "session_init", task: "Look at it." })),
  ],
  ...withoutRecord.map((entry): [string, TranscriptSources, (_: string, last: string) => void] => [
    `holds the imported entry ${entry.id} and no import record`,
    NAMED,
    (_, last) => appendFileSync(last, lines(entry)),
  ]),
  [
    "only names a model whose id begins as an imported entry's",
    CHAIN,
    (parent) => appendFileSync(parent, lines(speaksOfModels)),
  ],
  [
    "holds another session at the parent's path",
    PARENT_ALONE,
    (parent) => writeFileSync(parent, lines(headerLine({ id: "other" }))),
  ],
  [
    "finds the parent's id in two files",
    PARENT_ALONE,
    (parent) => {
      writeFileSync(parent, lines(headerLine({ id: "other" })));
      for (const project of ["copied-to", "copied-again"]) {
        saved({ id: "parent", parentSession: "root" }, project);
      }
    },
  ],
  [
    "has a cut header",
    PARENT_ALONE,
    (parent) => writeFileSync(parent, '{"type":"session","id":"par'),
  ],
  [
    "has a header whose parent is no text",
    NAMED,
    (_, last) => writeFileSync(last, lines(headerLine({ id: "root", parentSession: 7 }))),
  ],
  [
    "does not begin with a header",
    NAMED,
    (_, last) => writeFileSync(last, lines(said("first"), headerLine({ id: "root" }))),
  ],
  [
    "holds another session in the session's own file",
    PARENT_ALONE,
    (_parent, _root, fork) => writeFileSync(fork, lines(headerLine({ id: "other" }))),
  ],
])(
  "a chain that %s says that it is whole only where each file proves it",
  async (_chain, sources, change) => {
    const last = saved({ id: "root" });
    const parent = saved({ id: "parent", parentSession: "root" });
    const fork = saved({ id: "fork", parentSession: parent });
    change(parent, last, fork);
    const { read } = await sourcesOf({ id: "fork", parentSession: parent }, { file: fork });
    expect(read).toEqual(sources);
  }
);

const CONTROLS = [{ type: "model_change" }, { type: "thinking_level_change" }];

test.each<[string, TranscriptSources, Header | null, readonly object[]]>([
  ["has no words", { kind: "none" }, { id: "new" }, CONTROLS],
  [
    "holds a plugin's own record",
    { kind: "none" },
    { id: "new" },
    [{ type: "custom", customType: "envoy-followed" }],
  ],
  ["holds a message", UNKNOWN_TRANSCRIPT_SOURCES, { id: "new" }, [...CONTROLS, said("before")]],
  [
    "holds a card",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "new" },
    [{ type: "custom_message", content: "before" }],
  ],
  [
    "holds an entry of a kind that nobody knows",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "new" },
    [{ type: "carried_over" }],
  ],
  ["holds an import entry", UNKNOWN_TRANSCRIPT_SOURCES, { id: "new" }, [imported]],
  [
    "names a parent",
    { kind: "incomplete", sessions: ["before"] },
    { id: "new", parentSession: "before" },
    CONTROLS,
  ],
  ["shows no header", UNKNOWN_TRANSCRIPT_SOURCES, null, []],
  ...[7, null, {}].map((parentSession): [string, TranscriptSources, Header, readonly object[]] => [
    `names the parent ${JSON.stringify(parentSession)}, which is no text`,
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "new", parentSession },
    CONTROLS,
  ]),
  [
    "holds the model of an imported session and no import record",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "new" },
    [{ type: "model_change", id: "claude-0001-model" }],
  ],
])(
  "a session that is not on disk and %s when the plugin sees it begin",
  async (_state, sources, header, entries) => {
    const places: Kept[] = [{}, { file: fileOf("never-written") }, { skipped: 0 }];
    for (const place of places) {
      const session = manager(header, { entries, ...place });
      const reader = createTranscriptSources({
        changed: () => undefined,
        files: () => files,
        session: () => session,
      });
      reader.began(session);
      await reader.reading();
      expect(reader.current(session.getSessionId())).toEqual(sources);
    }
  }
);

test("a session that is not on disk, and that nobody saw begin, cannot tell", async () => {
  expect((await sourcesOf({ id: "unseen" })).read).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
  const file = fileOf("unseen");
  expect((await sourcesOf({ id: "unseen" }, { file })).read).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

const WORDS = [...CONTROLS, said("before")];

test.each<[string, TranscriptSources, Header, Kept]>([
  ["was resumed", { kind: "none" }, { id: "kept" }, { entries: WORDS, skipped: 0 }],
  [
    "holds an import entry",
    { kind: "incomplete", sessions: ["claude-session"] },
    { id: "kept" },
    { entries: [...WORDS, imported], skipped: 0 },
  ],
  [
    "holds an import entry that names no session",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: [...WORDS, { type: "custom", customType: "foreign_session_import" }], skipped: 0 },
  ],
  ...withoutRecord.map((entry): [string, TranscriptSources, Header, Kept] => [
    `holds the imported entry ${entry.id} and no import record`,
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: [...WORDS, entry], skipped: 0 },
  ]),
  [
    "began with a plan that was approved in another session",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: [...CONTROLS, APPROVED, said("Plan approved.")], skipped: 0 },
  ],
  [
    "made and approved its own plan",
    { kind: "none" },
    { id: "kept" },
    { entries: [PLANNING, said("Plan it."), mode("none"), APPROVED], skipped: 0 },
  ],
  [
    "is not named for itself by its file, as the transcript of an advisor",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    {
      entries: WORDS,
      file: "/sessions/project/2026-12-28T00-00-00-000Z_watched/__advisor.jsonl",
      skipped: 0,
    },
  ],
  [
    "has a parent that is on no disk either",
    { kind: "incomplete", sessions: ["gone"] },
    { id: "kept", parentSession: "/sessions/project/2026-12-28T00-00-00-000Z_gone.jsonl" },
    { entries: WORDS, skipped: 0 },
  ],
  [
    "lost a record as the host read it",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: WORDS, skipped: 1 },
  ],
  [
    "comes from a host that does not count the records it lost",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: WORDS },
  ],
  [
    "has no entry left, as one that the host has closed",
    UNKNOWN_TRANSCRIPT_SOURCES,
    { id: "kept" },
    { entries: [], skipped: 0 },
  ],
])(
  "a session that the host keeps in a database and that %s is known as far as the host's own list proves it",
  async (_state, sources, header, kept) => {
    const { read } = await sourcesOf(header, { file: fileOf("kept"), ...kept });
    expect(read).toEqual(sources);
  }
);

test("the header of another session proves nothing for the one that the host serves", async () => {
  const other = manager({ id: "other" }, { entries: WORDS, file: fileOf("kept"), skipped: 0 });
  const session: Manager = { ...other, getSessionId: () => "kept" };
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  expect(sources.current("kept")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

test("a fork that the host keeps in a database is whole where its parent's file proves the rest", async () => {
  saved({ id: "root" });
  const parentSession = saved({ id: "parent", parentSession: "root" });
  const kept = { entries: WORDS, file: fileOf("fork"), skipped: 0 };
  expect((await sourcesOf({ id: "fork", parentSession }, kept)).read).toEqual({
    kind: "sessions",
    sessions: ["parent", "root"],
  });
});

test("the host's list is asked for once, and a registration waits for nothing where it proves the whole", async () => {
  for (const [header, entries, kind] of [
    [{ id: "kept" }, WORDS, "none"],
    [{ id: "kept" }, [...WORDS, imported], "incomplete"],
    [{ id: "kept", parentSession: "gone" }, WORDS, "incomplete"],
  ] as const) {
    let lists = 0;
    const session: Manager = {
      ...manager(header, { file: fileOf("kept"), skipped: 0 }),
      getEntries: () => {
        lists += 1;
        return entries;
      },
    };
    const sources = createTranscriptSources({
      changed: () => undefined,
      files: () => files,
      session: () => session,
    });
    const waited = sources.reading();
    if (kind === "none") expect(waited).toBeUndefined();
    await waited;
    for (const _registration of [2, 3, 4]) {
      void sources.reading();
      expect(sources.current("kept").kind).toBe(kind);
      await new Promise((resolve) => setImmediate(resolve));
    }
    expect(lists).toBe(1);
  }
});

test("a list that the host has not read whole is asked for again at the next registration", async () => {
  let read = false;
  const session: Manager = {
    ...manager({ id: "kept" }, { file: fileOf("kept"), skipped: 0 }),
    getEntries: () => {
      if (!read) throw new Error("the entries before the newest compaction are not loaded");
      return WORDS;
    },
  };
  const changes: TranscriptSources[] = [];
  const sources = createTranscriptSources({
    changed: () => changes.push(sources.current("kept")),
    files: () => files,
    session: () => session,
  });
  sources.began(session);
  await sources.reading();
  expect(sources.current("kept")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);

  read = true;
  void sources.reading();
  expect(changes).toEqual([{ kind: "none" }]);
});

test("a session whose older entries the host has not read yet is read from its file, from the start", async () => {
  for (const [entries, sources] of [
    [[APPROVED, said("Plan approved.")], UNKNOWN_TRANSCRIPT_SOURCES],
    [[PLANNING, said("Plan it."), APPROVED], { kind: "none" }],
  ] as const) {
    const file = saved({ id: "long" }, "project", ...entries);
    const session: Manager = {
      ...manager({ id: "long" }, { file, skipped: 0 }),
      getEntries: () => {
        throw new Error("the entries before the newest compaction are not loaded");
      },
    };
    const reader = createTranscriptSources({
      changed: () => undefined,
      files: () => files,
      session: () => session,
    });
    reader.began(session);
    await reader.reading();
    expect(reader.current("long")).toEqual(sources);
  }
});

test.each<[string, (id: string) => Kept]>([
  ["in memory", () => ({})],
  ["in a database", (id) => ({ file: fileOf(id), skipped: 0 })],
  ["on disk", (id) => ({ file: saved({ id }), skipped: 0 })],
  ["on disk, in a host that does not count the records it lost", (id) => ({ file: saved({ id }) })],
])(
  "a new session that the host keeps %s names the session that was left once the host writes that one's plan into it",
  async (_place, kept) => {
    for (const before of [[], [said("A card that came first.")]]) {
      let session = manager({ id: "planner" }, { entries: [PLANNING], ...kept("planner") });
      const changes: TranscriptSources[] = [];
      const reader = createTranscriptSources({
        changed: (id) => changes.push(reader.current(id)),
        files: () => files,
        session: () => session,
      });
      reader.began(session);
      await reader.reading();
      expect(reader.current("planner")).toEqual({ kind: "none" });

      const entries: object[] = [...CONTROLS];
      session = manager({ id: "executor" }, { entries, ...kept("executor") });
      reader.began(session);
      await reader.reading();
      expect(reader.current("executor")).toEqual({ kind: "none" });

      changes.length = 0;
      entries.push(...before);
      reader.grew();
      expect(changes).toEqual([]);
      entries.push(APPROVED, said("Plan approved."));
      reader.grew();
      const sources: TranscriptSources = { kind: "sessions", sessions: ["planner"] };
      expect(changes).toEqual([sources]);
      reader.grew();
      expect(changes).toEqual([sources]);
      expect(reader.current("executor")).toEqual(sources);
    }
  }
);

test.each<[string, readonly object[], TranscriptSources]>([
  ["an import record", [imported], { kind: "incomplete", sessions: ["claude-session"] }],
  ["an imported entry", withoutRecord.slice(0, 1), UNKNOWN_TRANSCRIPT_SOURCES],
  [
    "the entry of a subagent",
    [{ type: "session_init", task: "Look at it." }],
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  [
    "an approved plan and an imported entry",
    [APPROVED, ...withoutRecord.slice(0, 1)],
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
])(
  "a new session that comes to hold %s cannot tell, and does not name the session that was left",
  async (_sign, written, sources) => {
    let session = manager({ id: "before" }, { file: saved({ id: "before" }), skipped: 0 });
    const reader = createTranscriptSources({
      changed: () => undefined,
      files: () => files,
      session: () => session,
    });
    reader.began(session);
    await reader.reading();
    expect(reader.current("before")).toEqual({ kind: "none" });

    const entries: object[] = [...CONTROLS];
    session = manager({ id: "after" }, { entries, file: fileOf("after"), skipped: 0 });
    reader.began(session);
    expect(reader.current("after")).toEqual({ kind: "none" });
    entries.push(...written);
    reader.grew();
    expect(reader.current("after")).toEqual(sources);
  }
);

test("the look at each message and each registration reads the host's live list of entries, and copies none of it", async () => {
  const entries: object[] = [...CONTROLS];
  let copies = 0;
  const session: Manager = {
    ...manager({ id: "watched" }, { file: fileOf("watched"), skipped: 0 }),
    getEntries: () => {
      copies += 1;
      return [...entries];
    },
    getEntriesView: () => entries,
  };
  const reader = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  reader.began(session);
  await reader.reading();
  expect(reader.current("watched")).toEqual({ kind: "none" });

  for (const turn of ["first", "second", "third"]) {
    entries.push(said(`The ${turn} turn.`));
    reader.grew();
    void reader.reading();
    expect(reader.current("watched")).toEqual({ kind: "none" });
  }
  entries.push(imported);
  reader.grew();
  expect(reader.current("watched")).toEqual({ kind: "incomplete", sessions: ["claude-session"] });
  expect(copies).toBe(0);
});

test("a read that began before the host wrote the plan does not undo what the plan says", async () => {
  jest.useFakeTimers();
  let session = manager({ id: "planner" });
  const reader = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  reader.began(session);
  reader.current("planner");
  const entries: object[] = [...CONTROLS];
  session = manager({ id: "executor" }, { entries, file: saved({ id: "executor" }) });
  reader.began(session);
  const reading = reader.reading();
  entries.push(APPROVED, said("Plan approved."));
  reader.grew();
  if (reading === undefined) throw new Error("the executor's first read did not start");
  await settledInRealTime("the read that began before the plan was written", reading);
  expect(reader.current("executor")).toEqual({ kind: "sessions", sessions: ["planner"] });
});

test("a session that is on disk is read, also where the plugin sees it begin", async () => {
  const file = saved({ id: "loaded" }, "project", said("before"), imported);
  const session = manager({ id: "loaded" }, { file });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  sources.began(session);
  await sources.reading();
  expect(sources.current("loaded")).toEqual({ kind: "incomplete", sessions: ["claude-session"] });
});

test("another file under the same id is read for itself", async () => {
  let file = saved({ id: "twice" });
  const session: Manager = { ...manager({ id: "twice" }), getSessionFile: () => file };
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  expect(sources.current("twice")).toEqual({ kind: "none" });

  file = saved({ id: "twice" }, "another-project", said("Its question"), imported);
  expect(sources.current("twice")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

function branchInMemory(from: "began" | "unseen" | undefined): TranscriptSources {
  let session = manager({ id: "unsaved" });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  if (from === "began") sources.began(session);
  if (from !== undefined) sources.current("unsaved");
  session = manager({ id: "branch" }, { entries: [said("before")] });
  sources.branched(session);
  return sources.current("branch");
}

test("a branch of a session that the host keeps in memory is whole only where that one was proven", () => {
  expect(branchInMemory("began")).toEqual({ kind: "sessions", sessions: ["unsaved"] });
  expect(branchInMemory("unseen")).toEqual({ kind: "incomplete", sessions: ["unsaved"] });
  expect(branchInMemory(undefined)).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
});

test("a session that the host keeps in memory cannot tell until the host says how it began: a branch names the session it left", async () => {
  const saw = saved({ id: "root" });
  let session = manager({ id: "root" }, { file: saw });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  session = manager({ id: "unsaved", parentSession: "root" });
  expect(sources.current("unsaved")).toEqual({ kind: "sessions", sessions: ["root"] });

  session = manager({ id: "branch" });
  expect(sources.current("branch")).toEqual({
    kind: "incomplete",
    sessions: ["unsaved", "root"],
  });
  sources.branched(session);
  expect(sources.current("branch")).toEqual({ kind: "sessions", sessions: ["unsaved", "root"] });

  session = manager({ id: "fresh" });
  expect(sources.current("fresh").kind).toBe("incomplete");
  sources.began(session);
  expect(sources.current("fresh")).toEqual({ kind: "none" });
});

test("a parent that moved after the fork is found by the id in the path that names it", async () => {
  saved({ id: "root" });
  saved({ id: "traveller", parentSession: "root" }, "new-place");
  const parentSession = fileOf("traveller", "old-place");
  const file = saved({ id: "fork", parentSession });
  expect((await sourcesOf({ id: "fork", parentSession }, { file })).read).toEqual({
    kind: "sessions",
    sessions: ["traveller", "root"],
  });
});

test("a registration waits no longer than a second for a store that does not answer, and once only", async () => {
  jest.useFakeTimers();
  const answers: (() => void)[] = [];
  const asked = Promise.withResolvers<void>();
  const changes: TranscriptSources[] = [];
  const slow = saved({ id: "slow" });
  const header = { id: "fork", parentSession: "slow" };
  const fork = manager(header, { file: saved(header) });
  let session = fork;
  const sources = createTranscriptSources({
    changed: () => changes.push(sources.current("fork")),
    files: () => ({
      findSessionFiles: () => {
        const { promise, resolve } = Promise.withResolvers<readonly string[]>();
        answers.push(() => resolve([slow]));
        asked.resolve();
        return promise;
      },
    }),
    session: () => session,
  });
  let waited = false;
  const waiting = sources.reading()?.then(() => {
    waited = true;
  });
  await asked.promise;
  jest.advanceTimersByTime(TRANSCRIPT_SOURCES_WAIT_MS - 1);
  await Promise.resolve();
  expect(waited).toBe(false);
  jest.advanceTimersByTime(1);
  await waiting;
  expect(sources.reading()).toBeUndefined();
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["slow"] });

  session = manager({ id: "other" });
  expect(sources.reading()).toBeUndefined();
  session = fork;
  expect(sources.reading()).toBeUndefined();
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["slow"] });
  jest.useRealTimers();

  await until("the read of the visit after the return", () => answers.length === 2);
  for (const answer of answers) answer();
  await until("the change of the sources", () => changes.length > 0);
  expect(changes).toEqual([{ kind: "sessions", sessions: ["slow"] }]);
});

test("a parent that could not be read is asked for again at the next registration", async () => {
  const session = manager(
    { id: "fork", parentSession: "late" },
    { file: saved({ id: "fork", parentSession: "late" }) }
  );
  const changes: TranscriptSources[] = [];
  const sources = createTranscriptSources({
    changed: () => changes.push(sources.current("fork")),
    files: () => files,
    session: () => session,
  });
  await sources.reading();
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["late"] });

  saved({ id: "late" });
  expect(sources.reading()).toBeUndefined();
  await until("the change of the sources", () => changes.length > 0);
  expect(changes).toEqual([{ kind: "sessions", sessions: ["late"] }]);
});

test("an unreadable chain is searched at three registrations, and no more, even when each retry finds another parent", async () => {
  jest.useFakeTimers();
  const header = { id: "fork", parentSession: "gone" };
  const session = manager(header, { entries: WORDS, file: saved(header), skipped: 0 });
  const changes: TranscriptSources[] = [];
  let looks = 0;
  const sources = createTranscriptSources({
    changed: (id) => changes.push(sources.current(id)),
    files: () => ({
      ...files,
      findSessionFiles: (id, root) => {
        if (id === "gone" && root !== undefined) looks += 1;
        return files.findSessionFiles(id, root);
      },
    }),
    session: () => session,
  });
  const reading = sources.reading();
  if (reading === undefined) throw new Error("the unreadable chain's first read did not start");
  await settledInRealTime("the first search of the unreadable chain", reading);
  jest.useRealTimers();
  expect(looks).toBe(1);
  expect(sources.current("fork")).toEqual({ kind: "incomplete", sessions: ["gone"] });
  for (const [registration, id, parentSession, sessions] of [
    [2, "gone", "deeper", ["gone", "deeper"]],
    [3, "deeper", "deepest", ["gone", "deeper", "deepest"]],
  ] as const) {
    saved({ id, parentSession });
    const before = changes.length;
    expect(sources.reading()).toBeUndefined();
    expect(looks).toBe(registration);
    await until(
      `registration ${registration} to finish reading the longer chain`,
      () => changes.length > before
    );
    expect(changes.at(-1)).toEqual({ kind: "incomplete", sessions: [...sessions] });
  }
  for (const _later of [4, 5, 6]) {
    expect(sources.reading()).toBeUndefined();
    expect(looks).toBe(3);
  }
  expect(sources.current("fork")).toEqual({
    kind: "incomplete",
    sessions: ["gone", "deeper", "deepest"],
  });
});

test("a fork of a session whose sources are known names them at once, without a read", async () => {
  saved({ id: "root" });
  const parent = saved({ id: "parent", parentSession: "root" });
  let session = manager({ id: "parent", parentSession: "root" }, { file: parent });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => files,
    session: () => session,
  });
  await sources.reading();

  const kept = { entries: WORDS, file: fileOf("fork"), skipped: 0 };
  session = manager({ id: "fork", parentSession: parent }, kept);
  expect(sources.reading()).toBeUndefined();
  expect(sources.current("fork")).toEqual({ kind: "sessions", sessions: ["parent", "root"] });
});

test.each<[string, Kept, boolean]>([
  ["whose older entries the host has not read yet", { skipped: 0 }, true],
  ["of which the host lost a record", { skipped: 1 }, false],
  ["in a host that does not count the records it lost", {}, false],
])(
  "a switch to a fork of the session that was left, %s, is judged by the fork's file",
  async (_state, kept, unread) => {
    const parentSession = saved({ id: "parent" });
    for (const [first, sources] of [
      [said("of parent"), { kind: "sessions", sessions: ["parent"] }],
      [{ type: "session_init" }, { kind: "incomplete", sessions: ["parent"] }],
    ] as const) {
      const header = { id: "fork", parentSession };
      const entries = [first, said("more")];
      const file = saved(header, "project", ...entries);
      let session = manager({ id: "parent" }, { entries: WORDS, file: parentSession, skipped: 0 });
      const reader = createTranscriptSources({
        changed: () => undefined,
        files: () => files,
        session: () => session,
      });
      expect(reader.current("parent")).toEqual({ kind: "none" });

      const fork = manager(header, { entries, file, ...kept });
      const getEntries = () => {
        throw new Error("the entries before the newest compaction are not loaded");
      };
      session = unread ? { ...fork, getEntries } : fork;
      expect(reader.current("fork")).toEqual({ kind: "incomplete", sessions: ["parent"] });
      await reader.reading();
      expect(reader.current("fork")).toEqual(sources);
    }
  }
);

test("a session in memory alone takes over what is known of the session it names only where it shows no sign", () => {
  for (const [first, kind] of [
    [said("of parent"), "sessions"],
    [{ type: "session_init" }, "incomplete"],
  ] as const) {
    let session = manager({ id: "parent" });
    const reader = createTranscriptSources({
      changed: () => undefined,
      files: () => files,
      session: () => session,
    });
    reader.began(session);
    session = manager({ id: "next", parentSession: "parent" }, { entries: [first] });
    expect(reader.current("next")).toEqual({ kind, sessions: ["parent"] });
  }
});

test("a session that an import made is read once, since no later look can prove it whole", async () => {
  jest.useFakeTimers();
  const header = { id: "fork", parentSession: "imported" };
  const file = saved(header);
  saved({ id: "imported" }, "project", said("Its question"), imported);
  let searches = 0;
  const session = manager(header, { entries: WORDS, file, skipped: 0 });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => ({
      findSessionFiles: (id, sessionsRoot) => {
        searches += 1;
        return files.findSessionFiles(id, sessionsRoot);
      },
    }),
    session: () => session,
  });
  const reading = sources.reading();
  if (reading === undefined) throw new Error("the imported parent's first read did not start");
  await settledInRealTime("the read of the imported parent to finish", reading);
  expect(searches).toBe(1);
  for (const _registration of [2, 3]) {
    expect(sources.reading()).toBeUndefined();
    expect(searches).toBe(1);
  }
  expect(sources.current("fork")).toEqual({
    kind: "incomplete",
    sessions: ["imported", "claude-session"],
  });
  expect(searches).toBe(1);
});

interface Place {
  readonly place: string;
  readonly hosts: { readonly "18.18.6"?: string; readonly "19.8.2"?: string };
  readonly along: string;
  readonly sign: string;
  readonly told: "start" | "new" | "branch" | "switch" | "subagent";
  readonly header: Header;
  readonly entries: readonly object[];
  readonly file?: string;
  readonly seen: TranscriptSources;
  readonly resumed: TranscriptSources;
}

const NONE: TranscriptSources = { kind: "none" };
const LEFT: TranscriptSources = { kind: "sessions", sessions: ["left"] };
const LEFT_AND_MORE: TranscriptSources = { kind: "incomplete", sessions: ["left"] };
const LEFT_PATH = "/sessions/project/2026-12-28T00-00-00-000Z_left";
const NEXT = { id: "next" };
const FORK = { header: { id: "next", parentSession: "left" }, entries: [said("of left")] };
const BRANCH = {
  header: { id: "next", parentSession: `${LEFT_PATH}.jsonl` },
  entries: [said("of left")],
};
const NEW = { along: "nothing", sign: "none is needed", told: "new", header: NEXT } as const;

const PLACES: readonly Place[] = [
  {
    place: "a start that names no session",
    hosts: {
      "18.18.6": "sdk.ts createAgentSession, main.ts createSessionManager, createAcpSessionFactory",
      "19.8.2": "sdk.ts createAgentSession, main.ts createSessionManager, createAcpSessionFactory",
    },
    along: "nothing",
    sign: "none is needed",
    told: "start",
    header: NEXT,
    entries: [said("mine")],
    seen: NONE,
    resumed: NONE,
  },
  {
    place: "a resume, a switch, a move or an exchange with a stored session",
    hosts: {
      "18.18.6":
        "main.ts openResumeTarget, session/session-manager.ts continueRecent, openRelocated, session/agent-session.ts switchSession",
      "19.8.2":
        "main.ts openResumeTarget, session/session-manager.ts continueRecent, openRelocated, session/agent-session.ts switchSession",
    },
    along: "the session's own transcript",
    sign: "its own header and entries",
    told: "switch",
    header: NEXT,
    entries: [said("mine")],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...NEW,
    place: "/new",
    hosts: {
      "18.18.6": "modes/interactive-mode.ts handleNewCommand",
      "19.8.2": "modes/interactive-mode.ts handleNewCommand",
    },
    entries: [said("mine")],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...NEW,
    place: "a loop that resets the session before each turn",
    hosts: {
      "18.18.6": "modes/interactive-mode.ts #loopIteration",
      "19.8.2": "modes/interactive-mode.ts #loopIteration",
    },
    along: "the person's own order, sent to each session; no words of the session before it",
    entries: [said("the loop's prompt")],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...NEW,
    place: "a plan that is saved instead of executed",
    hosts: { "18.18.6": "modes/interactive-mode.ts #savePlanAndQuit" },
    entries: [said("mine")],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...NEW,
    place: "the deletion of the open session",
    hosts: {
      "18.18.6":
        "modes/controllers/command-controller.ts handleDeleteCommand, modes/controllers/selector-controller.ts #detachActiveSessionBeforeDeletion",
      "19.8.2":
        "modes/controllers/command-controller.ts handleDeleteCommand, modes/controllers/selector-controller.ts #detachActiveSessionBeforeDeletion, slash-commands/builtin-session.ts",
    },
    entries: [said("mine")],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...NEW,
    place: "a guest who leaves a shared session and had none of their own",
    hosts: {
      "18.18.6": "collab/guest.ts #resumeLocalSession",
      "19.8.2": "collab/guest.ts #resumeLocalSession",
    },
    entries: [said("mine")],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...NEW,
    place: "a session that an extension or a client opens",
    hosts: {
      "18.18.6":
        "modes/runtime-init.ts initializeExtensions, modes/controllers/extension-ui-controller.ts initHooksAndCustomTools, initializeHookRunner, modes/acp/acp-agent.ts #configureExtensions, session/agent-session.ts #createCommandContext, modes/rpc/rpc-mode.ts handleRpcSessionChange, openRpcSession",
      "19.8.2":
        "modes/runtime-init.ts initializeExtensions, modes/controllers/extension-ui-controller.ts initHooksAndCustomTools, modes/acp/acp-agent.ts #configureExtensions, session/agent-session.ts #createCommandContext, modes/rpc/rpc-mode.ts handleRpcSessionChange, openRpcSession",
    },
    along: "what the extension or the client writes anew, which is a message and no source",
    entries: [said("of whoever opened it")],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...NEW,
    place: "a session that an extension or a client opens under a parent",
    hosts: {
      "18.18.6": "session/session-manager.ts newSession",
      "19.8.2": "session/session-manager.ts newSession",
    },
    along: "what the extension or the client writes anew",
    sign: "parentSession, as the caller gives it",
    header: FORK.header,
    entries: [said("of whoever opened it")],
    seen: LEFT,
    resumed: LEFT,
  },
  {
    ...NEW,
    place: "a plan that is approved and executed in a new session",
    hosts: {
      "18.18.6": "modes/interactive-mode.ts #approvePlan",
      "19.8.2": "modes/interactive-mode.ts #approvePlan",
    },
    along: "the whole plan, as the first prompt",
    sign: "a mode_change to none with approvedPlanFilePath, and no plan mode before it",
    entries: [APPROVED, said("Plan approved.")],
    seen: LEFT,
    resumed: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place:
      "a plan that an ACP client approves, which stays in its session without a mark of plan mode",
    hosts: { "18.18.6": "modes/acp/acp-agent.ts #handleAcpPlanProposal" },
    along: "nothing",
    sign: "none that tells it from a plan of another session, so it says too little",
    told: "start",
    header: NEXT,
    entries: [said("Plan it."), APPROVED],
    seen: UNKNOWN_TRANSCRIPT_SOURCES,
    resumed: UNKNOWN_TRANSCRIPT_SOURCES,
  },
  {
    place: "a plan that an ACP client approves",
    hosts: { "19.8.2": "modes/acp/acp-agent.ts #applyModeChange" },
    along: "nothing",
    sign: "a mode_change to plan before the approval",
    told: "start",
    header: NEXT,
    entries: [PLANNING, said("Plan it."), APPROVED],
    seen: NONE,
    resumed: NONE,
  },
  {
    ...FORK,
    place: "a fork of the whole session",
    hosts: {
      "18.18.6":
        "session/session-manager.ts fork, from modes/controllers/command-controller.ts handleForkCommand, modes/rpc/rpc-mode.ts handleRpcSessionChange, modes/acp/acp-agent.ts #forkManagedSession",
      "19.8.2":
        "session/session-manager.ts fork, from modes/controllers/command-controller.ts handleForkCommand, modes/rpc/rpc-mode.ts handleRpcSessionChange, modes/acp/acp-agent.ts #forkManagedSession",
    },
    along: "the whole transcript",
    sign: "parentSession with the id",
    told: "switch",
    seen: LEFT,
    resumed: LEFT,
  },
  {
    ...FORK,
    place:
      "a start with --fork, also from /fork into a pane, and the resume of a session that moved away",
    hosts: {
      "18.18.6":
        "session/session-manager.ts forkFrom, from main.ts createSessionManager, session/session-transfer.ts forkIfMovedAway",
      "19.8.2":
        "session/session-manager.ts forkFrom, from main.ts createSessionManager, session/session-transfer.ts forkIfMovedAway",
    },
    along: "the whole transcript",
    sign: "parentSession with the id",
    told: "start",
    seen: LEFT,
    resumed: LEFT,
  },
  {
    ...BRANCH,
    place: "a branch, a rewind, a fork from one message, and a /btw answer that is taken over",
    hosts: {
      "18.18.6":
        "session/session-manager.ts createBranchedSession, from session/agent-session.ts #branchIntoNewSession, branchFromBtw",
      "19.8.2":
        "session/session-manager.ts createBranchedSession, from session/agent-session.ts #branchIntoNewSession, branchFromBtw",
    },
    along: "the transcript up to one entry",
    sign: "parentSession with the path",
    told: "branch",
    seen: LEFT,
    resumed: LEFT,
  },
  {
    ...BRANCH,
    place: "a branch at the first message",
    hosts: {
      "18.18.6": "session/agent-session.ts #branchIntoNewSession",
      "19.8.2": "session/agent-session.ts #branchIntoNewSession",
    },
    along: "nothing, so it names one session too many",
    sign: "parentSession with the path",
    told: "branch",
    entries: [said("mine")],
    seen: LEFT,
    resumed: LEFT,
  },
  {
    ...FORK,
    place: "the move to a new file, since another process owns or replaced the old one",
    hosts: {
      "18.18.6": "session/session-manager.ts #moveOffSessionFile",
      "19.8.2": "session/session-manager.ts #moveOffSessionFile",
    },
    along: "the whole transcript",
    sign: "parentSession with the id; continuationOf besides it in 19.8.2 alone",
    told: "switch",
    seen: LEFT,
    resumed: LEFT,
  },
  {
    place: "an import from another agent",
    hosts: {
      "18.18.6":
        "session/foreign-session-import.ts persistForeignSession, from Claude Code and Codex",
      "19.8.2":
        "session/foreign-session-import.ts persistForeignSession, from Claude Code, Codex and Antigravity; session/claude-session-store.ts importTranscript",
    },
    along: "the whole transcript of the other agent",
    sign: "the entry foreign_session_import, and ids that begin with claude-, codex- or agy-",
    told: "start",
    header: NEXT,
    entries: [...withoutRecord, imported],
    seen: { kind: "incomplete", sessions: ["claude-session"] },
    resumed: { kind: "incomplete", sessions: ["claude-session"] },
  },
  {
    place: "the copy that a guest of a shared session holds",
    hosts: {
      "18.18.6": "collab/guest.ts #finalizeSnapshot",
      "19.8.2": "collab/guest.ts #finalizeSnapshot",
    },
    along: "the whole transcript of the session that is shared",
    sign: "parentSession with that session's id, whose file is mostly on another machine",
    told: "switch",
    header: { id: "next", parentSession: "shared" },
    entries: [said("of shared")],
    file: "/config/collab/room-next.jsonl",
    seen: { kind: "incomplete", sessions: ["shared"] },
    resumed: { kind: "incomplete", sessions: ["shared"] },
  },
  {
    ...FORK,
    place: "an unpacked archive of a session that went on here too",
    hosts: {
      "18.18.6": "session/session-transfer.ts unpackSession",
      "19.8.2": "session/session-transfer.ts unpackSession",
    },
    along: "the whole transcript",
    sign: "parentSession with the id that the archive holds",
    told: "start",
    seen: LEFT,
    resumed: LEFT,
  },
  {
    place: "an unpacked archive of a session that is not here",
    hosts: {
      "18.18.6": "session/session-transfer.ts unpackSession",
      "19.8.2": "session/session-transfer.ts unpackSession",
    },
    along: "the session's own transcript",
    sign: "its old header, whose parent can be on the other machine",
    told: "start",
    header: { id: "next", parentSession: "elsewhere" },
    entries: [said("of elsewhere")],
    seen: { kind: "incomplete", sessions: ["elsewhere"] },
    resumed: { kind: "incomplete", sessions: ["elsewhere"] },
  },
  {
    ...FORK,
    place: "/tan and a consulted session, which run as subagents",
    hosts: {
      "18.18.6":
        "modes/controllers/tan-command-controller.ts start, task/executor.ts runSubprocessOnThisThread",
      "19.8.2": "modes/controllers/tan-command-controller.ts start",
    },
    along: "the whole transcript",
    sign: "parentSession with the id, and a file that is not named for its session",
    told: "subagent",
    file: `${LEFT_PATH}/Tan-1.jsonl`,
    seen: LEFT_AND_MORE,
    resumed: LEFT_AND_MORE,
  },
  {
    ...BRANCH,
    place: "a task's subagent, and an agent that an extension runs",
    hosts: {
      "18.18.6": "task/executor.ts runSubprocessOnThisThread",
      "19.8.2":
        "task/executor.ts runSubprocessOnThisThread, extensibility/extensions/agent-run.ts startExtensionAgent",
    },
    along: "the task, which the agent that started it writes anew",
    sign: "parentSession with the path, and a file that is not named for its session",
    told: "subagent",
    file: `${LEFT_PATH}/Worker.jsonl`,
    seen: LEFT_AND_MORE,
    resumed: LEFT_AND_MORE,
  },
  {
    ...FORK,
    place:
      "a subagent's transcript that gets a file of its own, since another process owns its parent",
    hosts: { "18.18.6": "session/session-manager.ts #runParentMoveFollow" },
    along: "the whole transcript that the subagent had under another id",
    sign: "the entry session_init, since parentSession names the parent and not the former id",
    told: "subagent",
    entries: [{ type: "session_init", task: "Look at it." }, said("of the subagent")],
    seen: LEFT_AND_MORE,
    resumed: LEFT_AND_MORE,
  },
  {
    place: "the transcript of an advisor, which watches a session",
    hosts: {
      "18.18.6": "advisor/transcript-recorder.ts record",
      "19.8.2": "advisor/transcript-recorder.ts record",
    },
    along: "what the watched session says, turn by turn",
    sign: "only a file that is not named for its session",
    told: "subagent",
    header: NEXT,
    entries: [said("of left")],
    file: `${LEFT_PATH}/__advisor.jsonl`,
    seen: UNKNOWN_TRANSCRIPT_SOURCES,
    resumed: UNKNOWN_TRANSCRIPT_SOURCES,
  },
];

test.each(PLACES)(
  "$place: a session says what the host shows of $along",
  async ({ entries, file: named, header, resumed, seen, told }) => {
    saved({ id: "left" });
    const file = named ?? fileOf("next");
    const written: object[] = told === "new" ? [...CONTROLS] : [...CONTROLS, ...entries];
    let session = manager({ id: "left" }, { entries: WORDS, file: fileOf("left"), skipped: 0 });
    const next = manager(header, { entries: written, file, skipped: 0 });
    const everywhere: HostSessionFiles = {
      findSessionFiles: (id) => files.findSessionFiles(id, root),
    };
    const reader = () =>
      createTranscriptSources({
        changed: () => undefined,
        files: () => everywhere,
        session: () => session,
      });
    const there = reader();
    if (told === "start") {
      session = next;
      there.began(session);
    } else {
      there.began(session);
      there.current("left");
      session = next;
      if (told === "new") there.began(session);
      if (told === "branch") there.branched(session);
    }
    there.current("next");
    if (told === "new") written.push(...entries);
    there.grew();
    await there.reading();
    expect(there.current("next")).toEqual(seen);
    session = next;
    const later = reader();
    later.began(session);
    await later.reading();
    expect(later.current("next")).toEqual(resumed);
  }
);

const spoken = (id: string, words: string, timestamp: number): object => ({
  type: "message",
  id,
  parentId: null,
  message: { role: "user", content: [{ type: "text", text: words }], timestamp },
});
const SPAWNED = { type: "session_init", id: "spawned", parentId: null, task: "Look at it." };
const CONSULTED_SPAWNED = {
  type: "custom",
  customType: "source_session_init",
  id: "was-spawned",
  parentId: null,
  data: SPAWNED,
};
const OWN = [SPAWNED, spoken("own", "of the subagent", 1)];
const COPIED = [CONSULTED_SPAWNED, spoken("copied", "of the consulted session", 1), ...OWN];

interface Served {
  readonly header?: Header;
  readonly file?: string;
  readonly hostFiles?: HostSessionFiles;
}

async function serving({
  header = { id: "served" },
  file = fileOf("served"),
  hostFiles = files,
}: Served = {}) {
  let session = manager(header, { entries: WORDS, file, skipped: 0 });
  const sources = createTranscriptSources({
    changed: () => undefined,
    files: () => hostFiles,
    session: () => session,
  });
  const stored = new Map<string, string>();
  const record = path.join(file.replace(/\.jsonl$/, ""), "Worker.jsonl");
  const transcripts = new SubagentTranscripts({
    sessionFile: () => session.getSessionFile(),
    sources: (signs) => sources.subagent(signs),
    storage: () => ({ readText: async (key) => stored.get(key) ?? "" }),
  });
  const children = new AgentStreamChildren();
  const cursor = children.cursor(record, transcripts.source(record));
  await sources.reading();
  const page = async (before: string | undefined = cursor): Promise<AgentStreamHistoryPage> => {
    const answer = await children.history("served", before);
    if (answer === undefined) throw new Error("the record gave no page");
    return answer;
  };
  return {
    move: (next: Manager) => {
      session = next;
    },
    page,
    says: async () => (await page()).transcriptSources,
    sources,
    write: (...rows: readonly (object | string)[]) =>
      stored.set(
        record,
        rows.map((row) => (typeof row === "string" ? `${row}\n` : lines(row))).join("")
      ),
  };
}

const wordsOf = ({ frames }: AgentStreamHistoryPage): string[] =>
  frames.flatMap((frame) =>
    frame.kind === "message"
      ? frame.message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []))
      : []
  );

const ALONE: Header = { id: "served" };
const FORKED: Header = { id: "served", parentSession: "left" };
const consults = (id: string): Header => ({
  id: "worker",
  parentSession: id,
  seanceSource: fileOf(id),
});
const only = (kind: "sessions" | "incomplete", ...sessions: string[]): TranscriptSources => ({
  kind,
  sessions,
});

test.each<[string, Header, () => readonly (object | string)[], TranscriptSources]>([
  [
    "a subagent of the session",
    ALONE,
    () => [headerLine({ id: "worker", parentSession: fileOf("served") }), ...OWN],
    NONE,
  ],
  [
    "a subagent of a session that is a fork",
    FORKED,
    () => [headerLine({ id: "worker", parentSession: fileOf("served") }), ...OWN],
    LEFT,
  ],
  [
    "a subagent of the session that this one was forked from",
    FORKED,
    () => [headerLine({ id: "worker", parentSession: fileOf("left") }), ...OWN],
    LEFT,
  ],
  [
    "a subagent of a session that has moved to another folder",
    ALONE,
    () => [headerLine({ id: "worker", parentSession: fileOf("served", "before") }), ...OWN],
    NONE,
  ],
  [
    "a consulted session",
    ALONE,
    () => {
      saved({ id: "third" });
      return [headerLine(consults("third")), ...COPIED];
    },
    only("sessions", "third"),
  ],
  [
    "a consulted session that is a fork",
    ALONE,
    () => {
      saved({ id: "first" });
      saved({ id: "third", parentSession: "first" });
      return [headerLine(consults("third")), ...COPIED];
    },
    only("sessions", "third", "first"),
  ],
  [
    "a consulted session, in a session that is a fork",
    FORKED,
    () => {
      saved({ id: "third" });
      return [headerLine(consults("third")), ...COPIED];
    },
    only("sessions", "third", "left"),
  ],
  [
    "a consulted session that is a fork of the session itself",
    ALONE,
    () => {
      saved({ id: "third", parentSession: fileOf("served") });
      return [headerLine(consults("third")), ...COPIED];
    },
    only("sessions", "third"),
  ],
  ["the session itself, consulted", ALONE, () => [headerLine(consults("served")), ...COPIED], NONE],
  [
    "a consulted session that cannot be read",
    ALONE,
    () => [headerLine(consults("third")), ...COPIED],
    only("incomplete", "third"),
  ],
  [
    "a consulted session that was imported",
    ALONE,
    () => {
      saved({ id: "third" }, "project", imported);
      return [headerLine(consults("third")), ...COPIED];
    },
    only("incomplete", "third", "claude-session"),
  ],
  [
    "a consulted session, whose copy holds an import's record",
    ALONE,
    () => {
      saved({ id: "third" });
      return [headerLine(consults("third")), imported, ...COPIED];
    },
    only("incomplete", "claude-session", "third"),
  ],
  [
    "a consulted session, whose copy holds an import's record that is damaged",
    ALONE,
    () => {
      saved({ id: "third" });
      return [headerLine(consults("third")), JSON.stringify(imported).slice(0, -2), ...COPIED];
    },
    only("incomplete", "third"),
  ],
  [
    "a consulted session, in a record that moved to a file of its own and names the session as its parent",
    ALONE,
    () => {
      saved({ id: "third" });
      return [headerLine({ ...consults("third"), parentSession: "served" }), ...COPIED];
    },
    only("incomplete", "third"),
  ],
  [
    "a consulted session whose file has a name of its own",
    ALONE,
    () => [headerLine({ ...consults("third"), seanceSource: "/x/own-name.jsonl" }), ...COPIED],
    only("incomplete", "third"),
  ],
  [
    "a consulted session that had no header to read",
    ALONE,
    () => {
      saved({ id: "third" });
      return [headerLine({ id: "worker", seanceSource: fileOf("third") }), ...COPIED];
    },
    only("incomplete", "third"),
  ],
  [
    "a subagent of a subagent",
    ALONE,
    () => [
      headerLine({
        id: "worker",
        parentSession: path.join(fileOf("served").replace(/\.jsonl$/, ""), "Scout.jsonl"),
      }),
      ...OWN,
    ],
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  [
    "a subagent whose header names no parent",
    ALONE,
    () => [headerLine({ id: "worker" }), ...OWN],
    UNKNOWN_TRANSCRIPT_SOURCES,
  ],
  [
    "a subagent whose header is damaged",
    FORKED,
    () => [
      JSON.stringify(headerLine({ id: "worker", parentSession: fileOf("served") })).slice(0, -2),
      ...OWN,
    ],
    LEFT_AND_MORE,
  ],
  ["a subagent whose header is lost", ALONE, () => OWN, UNKNOWN_TRANSCRIPT_SOURCES],
])(
  "a page of the record of %s says what the record brings beside what the session says of itself",
  async (_record, header, rows, sources) => {
    saved({ id: "left" });
    const { says, write } = await serving({ header });
    const title = { type: "title", v: 1, title: "", pad: " " };
    write(title, ...rows());
    expect(await says()).toEqual(sources);
  }
);

test("a subagent from before a fork brings nothing, also where the session that was forked is in a database alone", async () => {
  const { move, says, sources, write } = await serving();
  const left = manager({ id: "left" }, { file: fileOf("left") });
  move(left);
  sources.began(left);
  const fork = { id: "served", parentSession: fileOf("left") };
  move(manager(fork, { entries: WORDS, file: fileOf("served"), skipped: 0 }));
  write(headerLine({ id: "worker", parentSession: fileOf("left") }), ...OWN);
  expect(await says()).toEqual(LEFT);
});

test("a session whose file has a name of its own is known by it in its subagent's record", async () => {
  const file = path.join(bucket("project"), "own-name.jsonl");
  const { move, says, sources, write } = await serving({ file });
  write(headerLine({ id: "worker", parentSession: file }), ...OWN);
  expect(await says()).toEqual(UNKNOWN_TRANSCRIPT_SOURCES);
  move(manager({ id: "other" }));
  sources.current("other");
  const begins = manager({ id: "served" }, { file });
  move(begins);
  sources.began(begins);
  expect(await says()).toEqual(NONE);
});

test("a record that is replaced while its page is made keeps its rows and its statement together, and so does each page after it", async () => {
  saved({ id: "third" });
  const asked = Promise.withResolvers<void>();
  const found = Promise.withResolvers<void>();
  const { page, write } = await serving({
    hostFiles: {
      findSessionFiles: async (id, sessionsRoot) => {
        asked.resolve();
        await found.promise;
        return files.findSessionFiles(id, sessionsRoot);
      },
    },
  });
  const many = (words: string) =>
    Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) => ({
      ...spoken(`${words}-${index}`, words, index + 1),
      parentId: index === 0 ? null : `${words}-${index - 1}`,
    }));
  write(headerLine(consults("third")), ...many("of the consulted session"));
  const before = page();
  await asked.promise;
  write(headerLine({ id: "worker", parentSession: fileOf("served") }), ...many("of the subagent"));
  const after = await page();
  expect(new Set(wordsOf(after))).toEqual(new Set(["of the subagent"]));
  expect(after.transcriptSources).toEqual(NONE);

  found.resolve();
  const old = await before;
  expect(new Set(wordsOf(old))).toEqual(new Set(["of the consulted session"]));
  expect(old.transcriptSources).toEqual(only("sessions", "third"));
  const earlier = await page(old.earlier);
  expect(new Set(wordsOf(earlier))).toEqual(new Set(["of the subagent"]));
  expect(earlier.transcriptSources).toEqual(NONE);
});

test("a page says what the record and the session show by then, and the consulted session is looked for once", async () => {
  saved({ id: "third" });
  let searches = 0;
  const { move, page, says, sources, write } = await serving({
    hostFiles: {
      findSessionFiles: async (id, sessionsRoot) => {
        searches += 1;
        return files.findSessionFiles(id, sessionsRoot);
      },
    },
  });
  const rows = [headerLine(consults("third")), ...COPIED];
  write(...rows);
  expect(await says()).toEqual(only("sessions", "third"));
  expect(await says()).toEqual(only("sessions", "third"));
  expect(searches).toBe(1);

  write(...rows, imported);
  expect((await page()).transcriptSources).toEqual(only("incomplete", "claude-session", "third"));
  expect(searches).toBe(1);

  write(...rows);
  move(manager({ id: "served", parentSession: "gone" }, { file: fileOf("served", "elsewhere") }));
  await sources.reading();
  expect(await says()).toEqual(only("incomplete", "third", "gone"));
});
