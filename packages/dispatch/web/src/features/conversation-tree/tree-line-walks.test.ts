import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { ApiError, api, type WriteRequest } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { type AssembledTree, assembleTree } from "./assemble";
import { keptLinesEntry, rowLineKey } from "./kept-lines";
import { IDS, KEY, nodeId, treeNode } from "./tree-fixtures";
import { type LinesPage, resetTreeLineStores, treeLineStore } from "./tree-line-store";
import {
  isAtRest,
  type Line,
  type LineKind,
  type LineWords,
  rowLine,
  type StoredNode,
  storedRowId,
  unsaved,
} from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const LINE = "line:walk";

const FIRST = nodeId(0);

type Start = "saved" | "new" | "opened";

const STORED = {
  check: "check",
  post: "comment",
  question: "ask",
  requirement: "requirement",
  criterion: "criterion",
} as const satisfies Record<LineKind, StoredNode["kind"]>;

const KINDS = (Object.keys(STORED) as LineKind[]).filter((kind) => kind !== "criterion");

const ANSWERS = ["answer", "cut", "forbid", "forget", "lose"] as const;
const PAGE_STEPS = [
  "hide",
  "leave",
  "others",
  "read",
  "readLate",
  "remount",
  "remountCached",
  "reopen",
  "wait",
] as const;
const TYPED = [
  "type:T0",
  "type:T1",
  "type:T2",
  "type:T1 ",
  "type:Other 2",
  "type:",
  "negative:N0",
  "negative:N1",
  "negative:N2",
  "negative:N1 ",
  "negative:Other 2",
  "negative:",
] as const;

type Step = (typeof ANSWERS)[number] | (typeof PAGE_STEPS)[number] | (typeof TYPED)[number];

const STEPS: readonly Step[] = [...ANSWERS, ...ANSWERS, ...PAGE_STEPS, ...PAGE_STEPS, ...TYPED];
const ROUNDS: readonly (readonly Step[])[] = [
  ...[...ANSWERS, ...ANSWERS, ...PAGE_STEPS].map((step) => [step]),
  ...[...TYPED, ...TYPED].map((typed): readonly Step[] => ["reopen", typed, "leave"]),
];

interface Op {
  readonly op: "create" | "set" | "text";
  readonly text?: string;
  readonly revision?: string;
  readonly fields?: { readonly negative_control?: string };
}

interface SentBody {
  readonly body?: string;
  readonly question?: string;
  readonly ops?: readonly Op[];
  readonly words_revision?: string;
}

type Field = "negative" | "text";

const FIELDS: readonly Field[] = ["negative", "text"];

interface Row {
  readonly id: string;
  text: string;
  negative: string;
  revision: number;
  listed: boolean;
  readonly unseen: Set<Field>;
  readonly told: Map<Field, string>;
  readonly typedBefore: Map<Field, string>;
}

interface Flight {
  readonly key: string;
  readonly request: WriteRequest;
  readonly words: string;
  readonly typedAt: number;
  readonly settle: (outcome: Outcome) => void;
}

type Outcome = { readonly answer: unknown } | { readonly error: Error };

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

function sentWords({ body, ops = [], question }: SentBody): Partial<Record<Field, string>> {
  return {
    negative: ops.find((op) => op.fields !== undefined)?.fields?.negative_control,
    text: body ?? question ?? ops.find((op) => op.text !== undefined)?.text,
  };
}

function asSent(words: LineWords): string {
  return JSON.stringify([words.text.trim(), (words.negative ?? "").trim()]);
}

function dice(seed: number): (sides: number) => number {
  let state = seed;
  return (sides) => {
    state = (Math.imul(state, 1_103_515_245) + 12_345) >>> 0;
    return (state >>> 8) % sides;
  };
}

async function play(kind: LineKind, start: Start, steps: readonly Step[]) {
  resetTreeLineStores();
  window.localStorage.clear();
  const isNode = kind === "check" || kind === "requirement";
  const key =
    start === "opened" ? rowLineKey(storedRowId({ id: FIRST, kind: STORED[kind] })) : LINE;
  const said: string[] = [];
  const sent: SentBody[] = [];
  const keys: string[] = [];
  const faults: string[] = [];
  const rows: Row[] = [];
  const landed = { negative: new Set<string>(), text: new Set<string>(), whole: new Set<string>() };
  const typed = { negative: new Set<string>(), text: new Set<string>() };
  const unanswered = { negative: new Set<string>(), text: new Set<string>() };
  const applied = new Map<string, unknown>();
  const sentAs = new Map<string, string>();
  const flights: Flight[] = [];
  const timers = new Map<number, () => void>();
  let timerId = 0;
  let readAt = 1;
  const wanted = new Map<Field, string>();
  let refused: string | undefined;
  let refusedOver: string | undefined;
  const secondTries = new Set<string>();
  let typings = 0;
  let retyped = false;
  let changedNoted = false;
  const clashed = new Map<Field, string>();
  const chosen = new Map<Field, string>();
  const due = new Set<Field>();
  let clashWhileOpen = false;
  let openedOn: string | undefined;
  let beforeChange: AssembledTree | undefined;
  const othersWords = new Set<string>();

  const addRow = (text: string, negative: string): Row => {
    const row = {
      id: nodeId(rows.length),
      listed: true,
      negative,
      revision: 1,
      text,
      told: new Map<Field, string>(),
      typedBefore: new Map<Field, string>(),
      unseen: new Set<Field>(),
    };
    rows.push(row);
    return row;
  };
  const tree = () => {
    const parent = treeNode({ id: IDS.r1, kind: "requirement", text: "The log keeps its order." });
    return assembleTree([
      parent,
      ...rows
        .filter((row) => row.listed)
        .map((row) =>
          treeNode(
            {
              attributes: kind === "check" ? { negative_control: row.negative } : {},
              id: row.id,
              kind: STORED[kind],
              text: row.text,
              ...(isNode
                ? { revision: String(row.revision) }
                : { words_revision: String(row.revision) }),
            },
            parent
          )
        ),
    ]);
  };

  if (start !== "new") addRow("T0", kind === "check" ? "N0" : "");
  const store = treeLineStore("alice", KEY);
  const page: { current: LinesPage } = {
    current: {
      client: new QueryClient(),
      datePicker: { current: null },
      live: key,
      readAgain: () => undefined,
      readAt,
      treeNow: { current: tree() },
    },
  };
  const lineNow = (): Line | undefined => store.snapshot().lines.find((line) => line.key === key);
  const drawnRow = (stored: StoredNode) =>
    page.current.treeNow.current.rows.get(storedRowId(stored));
  const rowOf = (stored: StoredNode | undefined) => rows.find((row) => row.id === stored?.id);

  const seenAs = (drawn: LineWords) => {
    openedOn = drawn.text;
    for (const row of rows) {
      row.told.clear();
      row.typedBefore.clear();
      row.unseen.clear();
      for (const field of FIELDS) {
        if (row[field] !== (drawn[field] ?? "")) row.unseen.add(field);
      }
    }
    clashed.clear();
    chosen.clear();
    due.clear();
    clashWhileOpen = false;
    wanted.clear();
    refused = undefined;
  };

  const openSaved = () => {
    const drawn = drawnRow({ id: FIRST, kind: STORED[kind] });
    if (drawn === undefined) return false;
    const { revision, attributes } = drawn.node;
    const negative = attributes.negative_control;
    store.open({
      after: null,
      key: LINE,
      kind,
      parent: `requirement/${IDS.r1}`,
      savedText: drawn.text,
      stored: { id: FIRST, kind: STORED[kind], ...(revision === undefined ? {} : { revision }) },
      text: drawn.text,
      ...(kind === "check" ? { negative, savedNegative: negative } : {}),
    });
    seenAs({ negative, text: drawn.text });
    return true;
  };

  const writeOver = (words: string) => {
    if (lineNow() === undefined) {
      const drawn = drawnRow({ id: FIRST, kind: STORED[kind] });
      const line = drawn === undefined ? undefined : rowLine(drawn);
      if (line === undefined) return;
      store.open(line);
      seenAs(line);
    }
    store.type(key, words);
  };

  const land = (key: string, row: Row, isEdit: boolean): Outcome => {
    landed.text.add(row.text);
    landed.negative.add(row.negative);
    landed.whole.add(asSent(row));
    const revision = String(row.revision);
    const answer = isNode
      ? { nodes: [{ address: `dispatch://${STORED[kind]}/${row.id}`, revision }] }
      : { id: row.id, ...(isEdit ? { words_revision: revision } : {}) };
    applied.set(key, answer);
    return { answer };
  };

  const apply = ({ key, request }: Flight): Outcome => {
    if (applied.has(key)) return { answer: applied.get(key) };
    const body = request.body as SentBody;
    const ops = body.ops ?? [];
    const { negative, text } = sentWords(body);
    if (request.method === "POST" && (!isNode || ops[0]?.op === "create")) {
      if (landed.whole.has(asSent({ negative, text: text ?? "" }))) {
        faults.push("the same words were written as a second row");
      }
      beforeChange = tree();
      return land(key, addRow(text ?? "", negative ?? ""), false);
    }
    const row = rowOf(lineNow()?.stored) ?? rows[0];
    if (row === undefined || !row.listed) {
      return { error: new ApiError(409, { code: "NODE_GONE", error: "It is gone." }) };
    }
    if (isNode && ops.some((op) => op.revision !== String(row.revision))) {
      const current_revision = String(row.revision);
      const changed = { code: "NODE_CHANGED", current_revision, error: "It changed." };
      return { error: new ApiError(409, changed) };
    }
    if (body.words_revision !== undefined && body.words_revision !== String(row.revision)) {
      const changed = {
        code: "NODE_CHANGED",
        current_words_revision: String(row.revision),
        error: "The words changed.",
        node: `dispatch://${STORED[kind]}/${row.id}`,
      };
      return { error: new ApiError(409, changed) };
    }
    beforeChange = tree();
    for (const [field, words] of [
      ["negative", negative],
      ["text", text],
    ] as const) {
      if (words === undefined) continue;
      if (secondTries.has(key) || (!isNode && row[field] === words)) {
        row.unseen.delete(field);
        row.told.delete(field);
        row.typedBefore.delete(field);
      }
      if (row.unseen.has(field) && !typed[field].has(row[field])) {
        faults.push("another person's words were replaced and no note said so");
      }
      if (row.told.get(field) === words.trim()) {
        faults.push(
          "words refused as changed meanwhile replaced another person's, and nobody had changed them"
        );
      }
      if (row.typedBefore.get(field) === words.trim() && !unanswered[field].has(row[field])) {
        faults.push("words typed before somebody else's change replaced it");
      }
      row.unseen.delete(field);
      row.told.delete(field);
      row.typedBefore.delete(field);
      clashed.delete(field);
      if (chosen.get(field) === words.trim()) {
        chosen.delete(field);
        due.delete(field);
      }
      wanted.delete(field);
      row[field] = words;
    }
    row.revision += 1;
    return land(key, row, true);
  };

  const settle = (outcomeOf: (flight: Flight) => Outcome) => {
    const flight = flights.shift();
    if (flight === undefined) return;
    const outcome = outcomeOf(flight);
    const isAnswered = !("error" in outcome) || outcome.error instanceof ApiError;
    for (const field of FIELDS) {
      const words = sentWords(flight.request.body as SentBody)[field];
      if (words === undefined) continue;
      if (isAnswered) unanswered[field].delete(words);
      else unanswered[field].add(words);
    }
    if (!("error" in outcome)) refused = undefined;
    else if (outcome.error instanceof ApiError && outcome.error.code !== "KEY_COMMITTED") {
      const line = lineNow();
      const held = outcome.error.code === "NODE_CHANGED" && line !== undefined;
      refused = held ? asSent(line) : flight.words;
      refusedOver = undefined;
      retyped = typings > flight.typedAt;
      chosen.clear();
      due.clear();
      if (held) {
        clashWhileOpen = page.current.live === key;
        const row = rowOf(line.stored);
        const saved = { negative: line.savedNegative ?? "", text: line.savedText ?? "" };
        wanted.clear();
        for (const field of FIELDS) {
          const words = (line[field] ?? "").trim();
          clashed.set(field, words);
          const isWanted = words !== saved[field].trim() && words !== row?.[field].trim();
          if (isWanted) wanted.set(field, words);
        }
        if (!secondTries.has(flight.key)) refusedOver = asSent(saved);
      }
    }
    flight.settle(outcome);
  };

  const readTree = (current = tree()) => {
    beforeChange = undefined;
    readAt += 1;
    page.current = { ...page.current, readAt, treeNow: { current } };
  };

  const openAgain = () => {
    detach();
    const line = lineNow();
    const waits =
      line !== undefined &&
      (line.stored === undefined ||
        (line.edit === undefined && line.failed === undefined && unsaved(line)));
    page.current = { ...page.current, live: waits ? key : null };
    detach = store.attach(page);
    store.treeRead(readAt);
  };

  const act: Record<Exclude<Step, (typeof TYPED)[number]>, () => void> = {
    answer: () => settle(apply),
    cut: () => settle(() => ({ error: new SendStoppedError() })),
    forbid: () =>
      settle((flight) =>
        applied.has(flight.key)
          ? { answer: applied.get(flight.key) }
          : { error: new ApiError(403, { code: "FORBIDDEN", error: "It takes no edit." }) }
      ),
    forget: () =>
      settle((flight) => {
        const outcome = apply(flight);
        return "error" in outcome
          ? outcome
          : { error: new ApiError(409, { code: "KEY_COMMITTED", error: "It is stored." }) };
      }),
    hide: () => {
      const row = rowOf(lineNow()?.stored);
      if (row !== undefined) row.listed = !row.listed;
    },
    leave: () => {
      if (page.current.live === null) return;
      page.current = { ...page.current, live: null };
      if (lineNow() === undefined) return;
      store.leave(key);
      const line = lineNow();
      if (clashWhileOpen && line?.failed === TREE_WORDS.notes.textChanged) {
        for (const field of FIELDS) {
          const words = (line[field] ?? "").trim();
          clashed.set(field, words);
          for (const row of rows) if (row.told.has(field)) row.told.set(field, words);
        }
        chosen.clear();
        refused = undefined;
      }
      clashWhileOpen = false;
      for (const field of chosen.keys()) due.add(field);
    },
    lose: () =>
      settle((flight) => {
        apply(flight);
        return { error: new SendStoppedError() };
      }),
    others: () => {
      const row = rowOf(lineNow()?.stored);
      if (row === undefined) return;
      beforeChange = tree();
      if (!isNode && row.text === `Other ${row.revision + 1}`) return;
      row.revision += 1;
      const field = kind === "check" && row.revision % 2 === 0 ? "negative" : "text";
      row[field] = `Other ${row.revision}`;
      othersWords.add(row[field]);
      if (wanted.get(field) === row[field]) wanted.delete(field);
      landed[field].add(row[field]);
      row.unseen.add(field);
      row.told.delete(field);
      row.typedBefore.set(field, (lineNow()?.[field] ?? "").trim());
      chosen.delete(field);
      due.delete(field);
    },
    read: () => {
      readTree();
      store.treeRead(readAt);
    },
    readLate: () => {
      if (beforeChange === undefined) return;
      readTree(beforeChange);
      store.treeRead(readAt);
    },
    remount: () => {
      readTree();
      openAgain();
    },
    remountCached: () => openAgain(),
    reopen: () => {
      if (page.current.live !== null) return;
      const opens =
        start === "opened"
          ? drawnRow({ id: FIRST, kind: STORED[kind] }) !== undefined
          : lineNow() !== undefined || openSaved();
      if (opens) page.current = { ...page.current, live: key };
    },
    wait: () => {
      const due = [...timers.values()];
      timers.clear();
      for (const run of due) run();
    },
  };

  const take = (step: Step) => {
    const isPersons = step === "leave" || step === "reopen" || step.includes(":");
    if (isPersons && lineNow()?.stored === undefined) refused = undefined;
    const at = step.indexOf(":");
    if (at === -1) {
      act[step as keyof typeof act]();
      return;
    }
    if (page.current.live === null) return;
    const words = step.slice(at + 1);
    const field = step.startsWith("type") ? "text" : "negative";
    if (start === "opened" ? field !== "text" : lineNow() === undefined) return;
    if (field === "text" || kind === "check") typings += 1;
    typed[field].add(words.trim());
    for (const row of rows) {
      if (row.typedBefore.get(field) !== words.trim()) row.typedBefore.delete(field);
    }
    if (wanted.get(field) !== words.trim()) wanted.delete(field);
    const refusedWords = clashed.get(field);
    const isChosen = refusedWords !== undefined && ![refusedWords, ""].includes(words.trim());
    if (isChosen && (field === "text" || kind === "check")) chosen.set(field, words.trim());
    else chosen.delete(field);
    due.delete(field);
    if (start === "opened") writeOver(words);
    else if (field === "text") store.type(key, words);
    else if (kind === "check") store.setNegative(key, words);
  };

  const lookForLoss = (before: Line | undefined) => {
    if (before === undefined || lineNow() !== undefined) return;
    const text = before.text.trim();
    const negative = (before.negative ?? "").trim();
    if (text === "" && negative === "") return;
    const isLost =
      (text !== "" && text !== before.savedText?.trim() && !landed.text.has(text)) ||
      (negative !== (before.savedNegative ?? "").trim() && !landed.negative.has(negative));
    if (isLost) faults.push("typed words are gone");
  };

  const settled = async (step: Step) => {
    for (let turn = 0; turn < 6; turn += 1) await Promise.resolve();
    const line = lineNow();
    const noted = line?.failed === TREE_WORDS.notes.textChanged;
    const standsRefused = (row: Row) =>
      FIELDS.some((field) => {
        const words = (line?.[field] ?? "").trim();
        if (row.told.get(field) === words) return true;
        return (
          row === rowOf(line?.stored) && clashed.get(field) === words && row[field].trim() !== words
        );
      });
    const drawn = line?.stored === undefined ? undefined : drawnRow(line.stored)?.text;
    const showsOthers =
      !isNode && drawn !== undefined && drawn !== openedOn && othersWords.has(drawn);
    const isDue = showsOthers || rows.some((row) => row.unseen.size > 0 || standsRefused(row));
    if (noted && !changedNoted && !isDue) {
      faults.push(
        "a note says that somebody changed the row, which holds no words the person has not seen"
      );
    }
    const isShared = window.localStorage.getItem(keptLinesEntry("alice", KEY)) !== null;
    if (isShared && line !== undefined && isAtRest(line)) {
      faults.push("a row with nothing unsaved stands in the store that every tab reads");
    }
    const isPutAway = line === undefined || !unsaved(line);
    if (changedNoted && isPutAway && step.startsWith("re") && wanted.size > 0) {
      faults.push("a read ended a note, and the refused words are stored nowhere");
    }
    if (line?.edit === undefined) {
      for (const field of FIELDS) {
        for (const row of rows) {
          if (unanswered[field].has(row[field])) row.typedBefore.delete(field);
        }
        unanswered[field].clear();
      }
    }
    changedNoted = noted;
    if (line !== undefined && noted) {
      for (const row of rows) {
        for (const field of row.unseen) row.told.set(field, (line[field] ?? "").trim());
        row.unseen.clear();
      }
    }
    const isShown =
      line?.stored !== undefined &&
      page.current.live !== key &&
      line.failed === undefined &&
      line.edit === undefined &&
      !unsaved(line) &&
      !store.snapshot().sending.has(key) &&
      drawnRow(line.stored) !== undefined;
    if (isShown) store.drop([key]);
  };

  const run = async (step: Step) => {
    if (faults.length > 0) return;
    said.push(step);
    const line = lineNow();
    const count = sent.length;
    const known = new Set(keys);
    take(step);
    await settled(step);
    if (step !== "leave") lookForLoss(line);
    if (sent.length - count > 2) faults.push("one step sent more than two writes");
    const fresh = keys.slice(count).some((each) => !known.has(each));
    const isWritten = kind !== "post" && start === "opened" && page.current.live === key;
    if (isWritten && step === "wait" && fresh) {
      faults.push(`an edit of a saved ${kind} went out at a pause in the typing`);
    }
  };

  const mocks = [
    spyOn(window, "setTimeout").mockImplementation(((due: () => void) => {
      timerId += 1;
      timers.set(timerId, due);
      return timerId;
    }) as never),
    spyOn(window, "clearTimeout").mockImplementation(((id: number) => {
      timers.delete(id);
    }) as never),
    spyOn(api, "send").mockImplementation(((request: WriteRequest, bounds: { key: string }) => {
      const body = request.body as SentBody;
      const line = lineNow();
      const words = sentAs.get(bounds.key) ?? asSent(line ?? { text: "" });
      sentAs.set(bounds.key, words);
      sent.push(body);
      keys.push(bounds.key);
      said.push(`  sends ${JSON.stringify(body)}`);
      if ((body.ops ?? []).some((op) => op.op !== "create" && op.revision === undefined)) {
        faults.push("an edit of a node went out without a revision");
      }
      if (words === refused && !retyped) {
        const row = rowOf(line?.stored);
        const onlyRose = row !== undefined && asSent(row) === refusedOver;
        if (onlyRose) secondTries.add(bounds.key);
        else faults.push("refused words went out again unchanged");
      }
      refused = undefined;
      refusedOver = undefined;
      retyped = false;
      return new Promise((resolve, reject) => {
        flights.push({
          key: bounds.key,
          request,
          settle: (outcome) =>
            "error" in outcome ? reject(outcome.error) : resolve(outcome.answer),
          typedAt: typings,
          words,
        });
      });
    }) as never),
  ];
  let detach = store.attach(page);
  try {
    if (start === "saved") openSaved();
    if (start === "new")
      store.open({ after: null, key, kind, parent: `requirement/${IDS.r1}`, text: "" });
    for (const step of steps) await run(step);
    const stands = { line: lineNow(), row: rows[0] === undefined ? undefined : { ...rows[0] } };
    const sentBySteps = [...sent];
    said.push("then the page is left and every write is answered");
    await run("leave");
    for (const row of rows) row.listed = true;
    for (let turn = 0; turn < 10; turn += 1) {
      for (const step of ["wait", "answer", "read"] as const) await run(step);
    }
    const line = lineNow();
    if (flights.length > 0) faults.push("the row never came to rest");
    if (due.size > 0)
      faults.push(
        "words left in a row after a refusal, other than the refused words, never went out"
      );
    const isMute = line?.failed === undefined && line?.tried !== true;
    if (line !== undefined && line.text.trim() !== "" && unsaved(line) && isMute) {
      faults.push("words stand unsaved and the row does not say so");
    }
    const row = isNode ? rowOf(line?.stored) : undefined;
    if (
      line?.failed === TREE_WORDS.notes.textChanged &&
      row !== undefined &&
      FIELDS.every((field) => row[field].trim() === (line[field] ?? "").trim())
    ) {
      faults.push("a note says that words are not saved, and the row holds them");
    }
    return { fault: faults[0], said: said.join("\n"), sent: sentBySteps, ...stands };
  } finally {
    detach();
    for (const mock of mocks) mock.mockRestore();
  }
}

const setText = (text: string, revision = "1") => ({
  ops: [{ node: `dispatch://check/${FIRST}`, op: "text", revision, text }],
});
const setNegative = (negative_control: string, revision = "1") => ({
  ops: [{ fields: { negative_control }, node: `dispatch://check/${FIRST}`, op: "set", revision }],
});
const postEdit = (body: string, words_revision: string) => ({ body, words_revision });
const questionEdit = (question: string, words_revision: string) => ({
  question,
  words_revision,
});

const CASES: readonly {
  readonly what: string;
  readonly kind: LineKind;
  readonly start?: Exclude<Start, "saved">;
  readonly steps: readonly Step[];
  readonly sent: readonly unknown[];
  readonly line?: Partial<Line>;
  readonly row?: Partial<Row>;
}[] = [
  {
    kind: "check",
    line: { failed: TREE_WORDS.notes.unsaved, negative: "N1", text: "T1" },
    sent: [setText("T1")],
    steps: ["type:T1", "leave", "reopen", "negative:N1", "leave", "forget", "hide", "read"],
    what: "later words of a row that the next read does not hold wait in it, and it says they are not saved",
  },
  {
    kind: "check",
    row: { negative: "N1", text: "T1" },
    sent: [setText("T1"), setNegative("N1", "2")],
    steps: [
      "type:T1",
      "leave",
      "reopen",
      "negative:N1",
      "leave",
      "forget",
      "hide",
      "read",
      "hide",
      "read",
      "answer",
    ],
    what: "they go out at the row's revision once a read holds it again",
  },
  {
    kind: "check",
    line: { failed: TREE_WORDS.notes.textChanged, negative: "N1", text: "T1" },
    sent: [{ ops: [...setText("T1").ops, ...setNegative("N1").ops] }],
    steps: [
      "type:T1",
      "negative:N1",
      "others",
      "leave",
      "answer",
      "reopen",
      "negative:N2",
      "negative:N1",
      "leave",
    ],
    what: "words refused as changed meanwhile stay unsent after Fails when is changed and changed back",
  },
  {
    kind: "check",
    line: { failed: TREE_WORDS.notes.textChanged, negative: "N1", text: "T2" },
    row: { negative: "Other 2", text: "T2" },
    sent: [{ ops: [...setText("T1").ops, ...setNegative("N1").ops] }, setText("T2", "2")],
    steps: [
      "type:T1",
      "negative:N1",
      "leave",
      "others",
      "answer",
      "reopen",
      "type:T2",
      "leave",
      "answer",
      "read",
    ],
    what: "after both fields of a check were refused as changed meanwhile, new row words go out alone and the refused Fails when stays unsent",
  },
  {
    kind: "check",
    line: { failed: TREE_WORDS.notes.textChanged, negative: "N2", text: "T1" },
    row: { negative: "N2", text: "Other 3" },
    sent: [{ ops: [...setText("T1").ops, ...setNegative("N1").ops] }, setNegative("N2", "3")],
    steps: [
      "type:T1",
      "negative:N1",
      "leave",
      "others",
      "others",
      "answer",
      "reopen",
      "negative:N2",
      "leave",
      "answer",
      "read",
    ],
    what: "after both fields of a check were refused as changed meanwhile, a new Fails when goes out alone and the refused row words stay unsent",
  },
  {
    kind: "check",
    row: { negative: "N2", text: "T2" },
    sent: [
      { ops: [...setText("T1").ops, ...setNegative("N1").ops] },
      setText("T2", "2"),
      setNegative("N2", "3"),
    ],
    steps: [
      "type:T1",
      "negative:N1",
      "leave",
      "others",
      "answer",
      "reopen",
      "type:T2",
      "leave",
      "answer",
      "reopen",
      "negative:N2",
      "leave",
      "answer",
    ],
    what: "each refused field of a check is saved once its person has changed it",
  },
  {
    kind: "check",
    line: { negative: "N1 " },
    sent: [setNegative("N1")],
    steps: ["negative:N1", "leave", "reopen", "negative:N1 ", "leave", "forbid"],
    what: "a space added while an edit is out is no other words once the edit is refused",
  },
  {
    kind: "post",
    row: { text: "T0" },
    sent: [postEdit("T1", "1"), postEdit("T0", "2"), postEdit("T0", "2")],
    steps: ["type:T1", "leave", "reopen", "answer", "type:T0", "leave", "cut", "wait", "answer"],
    what: "words put back as they were, whose send is lost before the tree is read again, are sent again and not taken for saved",
  },
  {
    kind: "post",
    row: { text: "T2" },
    sent: [postEdit("T1", "1"), postEdit("T2", "2"), postEdit("T2", "2")],
    steps: ["type:T1", "leave", "reopen", "answer", "type:T2", "leave", "cut", "wait", "answer"],
    what: "a send lost before the tree is read again does not say that somebody changed the row",
  },
  {
    kind: "requirement",
    row: { text: "T1" },
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T1" }] },
    ],
    steps: [
      "type:T2",
      "leave",
      "reopen",
      "type:T1",
      "leave",
      "lose",
      "remount",
      "lose",
      "wait",
      "answer",
    ],
    what: "words written over an edit whose answers were lost go out at the revision of the read that shows that edit stored, and no note says that somebody changed the row",
  },
  {
    kind: "requirement",
    row: { text: "T2" },
    sent: [
      {
        ops: [
          {
            after: `dispatch://requirement/${IDS.r1}`,
            kind: "requirement",
            op: "create",
            text: "T0",
            under: `dispatch://requirement/${IDS.r1}`,
          },
        ],
      },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T1" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T1" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T2" }] },
    ],
    start: "new",
    steps: [
      "type:T0",
      "leave",
      "answer",
      "reopen",
      "type:T1",
      "leave",
      "reopen",
      "type:T2",
      "leave",
      "lose",
      "remount",
      "lose",
      "wait",
      "answer",
    ],
    what: "words written over an edit of a new row whose answers were lost go out at the revision of the read that shows that edit stored, and no note says that somebody changed the row",
  },
  {
    kind: "post",
    row: { text: "T1" },
    sent: [postEdit("T2", "1"), postEdit("T1", "2"), postEdit("T1", "2")],
    steps: [
      "type:T2",
      "leave",
      "answer",
      "reopen",
      "type:T1",
      "leave",
      "read",
      "cut",
      "wait",
      "answer",
    ],
    what: "a saved post opened again from a read made before the person's own edit was stored takes the words written then over that edit, and no note says that somebody changed the row",
  },
  {
    kind: "question",
    row: { text: "T1" },
    sent: [questionEdit("T2", "1"), questionEdit("T1", "2"), questionEdit("T1", "2")],
    steps: [
      "type:T2",
      "leave",
      "answer",
      "reopen",
      "type:T1",
      "leave",
      "read",
      "cut",
      "wait",
      "answer",
    ],
    what: "a saved question opened again from a read made before the person's own edit was stored takes the words written then over that edit, and no note says that somebody changed the row",
  },
  {
    kind: "requirement",
    row: { text: "T1" },
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T1" }] },
    ],
    steps: ["type:T2", "leave", "answer", "reopen", "type:T1", "leave", "answer"],
    what: "a saved requirement opened again before a read shows the person's own stored edit takes the next words at the revision that edit gave, and no note says that somebody changed the row",
  },
  {
    kind: "check",
    row: { text: "T1" },
    sent: [
      { ops: [{ node: `dispatch://check/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
      { ops: [{ node: `dispatch://check/${FIRST}`, op: "text", revision: "2", text: "T1" }] },
    ],
    steps: ["type:T2", "leave", "answer", "reopen", "type:T1", "leave", "answer"],
    what: "a saved check opened again before a read shows the person's own stored edit takes the next words at the revision that edit gave, and no note says that somebody changed the row",
  },
  {
    kind: "check",
    steps: [
      "others",
      "type:T2",
      "leave",
      "answer",
      "reopen",
      "negative:N2",
      "leave",
      "read",
      "lose",
      "wait",
    ],
    sent: [setText("T2"), setNegative("N2", "2"), setNegative("N2", "2")],
    what: "words written after a note that somebody changed the row go out at the revision the note was made at, and a retry after a read that shows the row at that revision sends them again under their key instead of saying again that somebody changed the row",
  },
  {
    kind: "post",
    row: { text: "T1" },
    sent: [postEdit("T2", "1"), postEdit("T1", "2")],
    steps: ["type:T2", "wait", "type:", "leave", "reopen", "type:T1", "leave", "answer", "answer"],
    what: "words written after the person emptied a post whose edit was still out go out once that edit is answered, over the words it stored",
  },
  {
    kind: "requirement",
    line: undefined,
    row: { text: "T1" },
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T1" }] },
    ],
    steps: ["type:T1", "leave", "reopen", "type:", "remount", "leave", "forget", "read"],
    what: "a row emptied while its edit is out shows its saved words after the page was opened again",
  },
  {
    kind: "check",
    row: { negative: "N2", text: "T2" },
    sent: [
      {
        ops: [
          { node: `dispatch://check/${FIRST}`, op: "text", revision: "1", text: "T1" },
          {
            fields: { negative_control: "N1" },
            node: `dispatch://check/${FIRST}`,
            op: "set",
            revision: "1",
          },
        ],
      },
      setText("T2", "2"),
      setNegative("N2", "3"),
    ],
    steps: [
      "type:T1",
      "negative:N1",
      "leave",
      "others",
      "answer",
      "reopen",
      "type:T2",
      "leave",
      "lose",
      "remount",
      "read",
      "reopen",
      "negative:N2",
      "leave",
      "answer",
      "read",
    ],
    what: "a changed field whose answer was lost counts as saved while the other field still stands refused, and the note leaves once that one is saved too",
  },
  {
    kind: "check",
    row: { negative: "N2", text: "T0" },
    sent: [
      {
        ops: [
          { node: `dispatch://check/${FIRST}`, op: "text", revision: "1", text: "T1" },
          {
            fields: { negative_control: "N1" },
            node: `dispatch://check/${FIRST}`,
            op: "set",
            revision: "1",
          },
        ],
      },
      setText("T2", "2"),
      setNegative("N2", "3"),
      setText("T0", "4"),
    ],
    steps: [
      "type:T1",
      "negative:N1",
      "leave",
      "others",
      "answer",
      "reopen",
      "type:T2",
      "leave",
      "lose",
      "remount",
      "read",
      "reopen",
      "negative:N2",
      "leave",
      "answer",
      "read",
      "reopen",
      "type:T0",
      "leave",
      "answer",
      "read",
    ],
    what: "after that, a field put back to the words it had at first is saved too",
  },
  {
    kind: "check",
    line: { failed: TREE_WORDS.notes.textChanged, negative: "N2", text: "T2" },
    row: { negative: "Other 4", text: "T2" },
    sent: [
      {
        ops: [
          { node: `dispatch://check/${FIRST}`, op: "text", revision: "1", text: "T1" },
          {
            fields: { negative_control: "N1" },
            node: `dispatch://check/${FIRST}`,
            op: "set",
            revision: "1",
          },
        ],
      },
      setText("T2", "2"),
    ],
    steps: [
      "type:T1",
      "negative:N1",
      "leave",
      "others",
      "answer",
      "reopen",
      "type:T2",
      "leave",
      "lose",
      "remount",
      "read",
      "reopen",
      "negative:N2",
      "others",
      "read",
      "leave",
      "answer",
      "read",
    ],
    what: "a field typed before somebody else's change does not replace it, also when the row's revision is known only from a read",
  },
  {
    kind: "requirement",
    line: { failed: TREE_WORDS.notes.textChanged, text: "T1" },
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T1" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T0" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "3", text: "T1" }] },
    ],
    steps: [
      "type:T1",
      "leave",
      "answer",
      "read",
      "reopen",
      "type:T0",
      "leave",
      "reopen",
      "answer",
      "type:T1",
      "leave",
      "others",
      "answer",
      "remountCached",
      "read",
    ],
    what: "refused words stay when the tree opens again with a read from before the refusal that happens to hold them",
  },
  {
    kind: "post",
    row: { text: "T1" },
    sent: [postEdit("T2", "1"), postEdit("T1", "2")],
    steps: [
      "type:T2",
      "wait",
      "type:",
      "leave",
      "reopen",
      "type:",
      "leave",
      "reopen",
      "type:T1",
      "leave",
      "answer",
      "answer",
    ],
    what: "words written after the person emptied a post twice while its edit was out go out once that edit is answered",
  },
  {
    kind: "check",
    sent: [setText("T1"), setNegative("", "2")],
    steps: [
      "type:T1",
      "leave",
      "lose",
      "remount",
      "read",
      "reopen",
      "negative:",
      "leave",
      "forbid",
      "remount",
      "wait",
      "answer",
      "read",
    ],
    what: "an edit refused outright is not sent again when the tree opens, also when the row's revision is known only from a read",
  },
  {
    kind: "requirement",
    line: { failed: TREE_WORDS.notes.textChanged, text: "Other 2" },
    row: { text: "Other 3" },
    sent: [
      {
        ops: [
          { node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "Other 2" },
        ],
      },
    ],
    steps: ["type:Other 2", "others", "others", "leave", "answer", "readLate", "read"],
    what: "a read of the row from before the refusal that comes after it settles nothing, though that old row held the same words",
  },
  {
    kind: "post",
    line: { text: "T1" },
    sent: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        body: "T1",
        under: `dispatch://requirement/${IDS.r1}`,
      },
    ],
    start: "new",
    steps: ["type:T1", "leave", "reopen", "leave", "forbid"],
    what: "a new row left twice while its send is out is not sent again when that send is refused",
  },
  {
    kind: "post",
    line: { failed: TREE_WORDS.notes.savedElsewhere, text: "T1" },
    sent: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        body: "T1",
        under: `dispatch://requirement/${IDS.r1}`,
      },
    ],
    start: "new",
    steps: ["type:T1", "wait", "type:", "forget", "read", "type:T1", "leave"],
    what: "the words of a new row that are stored as another row are not stored a second time when they are typed again",
  },
  {
    kind: "post",
    line: { text: "T1" },
    sent: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        body: "T1",
        under: `dispatch://requirement/${IDS.r1}`,
      },
    ],
    start: "new",
    steps: ["type:T1", "wait", "type:T1 ", "type:T1", "forbid", "wait"],
    what: "a pause does not send the refused words of a new row again",
  },
  {
    kind: "post",
    row: { text: "T2" },
    sent: [postEdit("T1", "1"), postEdit("T2", "2")],
    start: "opened",
    steps: ["type:T1", "wait", "answer", "type:T2", "wait", "answer", "leave", "wait"],
    what: "an edit of a saved post opened in its row goes out at each pause in the typing, and leaving the row sends nothing more",
  },
  {
    kind: "check",
    line: { failed: TREE_WORDS.notes.textChanged, negative: "N1", text: "T1" },
    row: { negative: "N1", text: "T0" },
    sent: [setText("T1"), setNegative("N1", "2")],
    steps: [
      "others",
      "type:T1",
      "leave",
      "answer",
      "reopen",
      "negative:N1",
      "leave",
      "lose",
      "read",
      "wait",
      "forget",
    ],
    what: "a check refused because somebody changed only its Fails when keeps the note that somebody changed the row while its refused row words stand unsaved, also after its new Fails when turns out stored",
  },
  {
    kind: "requirement",
    row: { text: "T0" },
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T1" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T0" }] },
    ],
    steps: ["type:T1", "leave", "others", "answer", "reopen", "type:T0", "leave", "answer"],
    what: "words refused as changed meanwhile and then put back to the page's old copy of the row go out at the revision the refusal brought",
  },
  {
    kind: "check",
    row: { negative: "Other 2", text: "T0" },
    sent: [setText("T1"), setText("T0", "2")],
    steps: ["type:T1", "leave", "others", "answer", "read", "reopen", "type:T0", "leave", "answer"],
    what: "after such a refusal and a read of the changed row, a field the person never touched stays out of the next send",
  },
  {
    kind: "check",
    line: { negative: "Other 2", text: "T2" },
    sent: [setNegative("N1"), setText("T2", "2")],
    steps: [
      "reopen",
      "negative:N1 ",
      "leave",
      "reopen",
      "negative:Other 2",
      "leave",
      "reopen",
      "type:T1 ",
      "leave",
      "others",
      "answer",
      "reopen",
      "type:T2",
      "leave",
      "forbid",
      "reopen",
      "negative:Other 2",
      "leave",
    ],
    what: "words refused outright after a change that held back a Fails when as clashed are not sent again when the row is left once more with the same words",
  },
  {
    kind: "check",
    line: { text: "T1" },
    sent: [
      setText("Other 2"),
      {
        ops: [
          { node: `dispatch://check/${FIRST}`, op: "text", revision: "1", text: "T1" },
          {
            fields: { negative_control: "N1" },
            node: `dispatch://check/${FIRST}`,
            op: "set",
            revision: "1",
          },
        ],
      },
    ],
    steps: [
      "reopen",
      "type:Other 2",
      "leave",
      "reopen",
      "negative:N1 ",
      "leave",
      "reopen",
      "type:T1 ",
      "leave",
      "hide",
      "answer",
      "forget",
      "reopen",
      "type:",
      "leave",
      "reopen",
      "negative:N1 ",
      "leave",
      "reopen",
      "type:T1",
      "leave",
    ],
    what: "refused words of a check emptied and typed again while its Fails when still holds refused words are not sent again",
  },
  {
    kind: "requirement",
    row: { text: "T2" },
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
    ],
    steps: [
      "reopen",
      "type:T2",
      "leave",
      "reopen",
      "type:",
      "leave",
      "read",
      "reopen",
      "type:Other 2",
      "leave",
      "reopen",
      "type:T2",
      "leave",
      "lose",
      "reopen",
      "negative:",
      "leave",
      "reopen",
      "negative:N0",
      "leave",
      "cut",
    ],
    what: "an edit put back by emptying the field whose send was stopped is sent again under its own key, and no note says that somebody changed the row",
  },
  {
    kind: "requirement",
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T1" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T2" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T0" }] },
    ],
    steps: [
      "reopen",
      "negative:N1 ",
      "leave",
      "reopen",
      "negative:Other 2",
      "leave",
      "reopen",
      "type:T1 ",
      "leave",
      "others",
      "answer",
      "reopen",
      "type:T2",
      "leave",
      "forbid",
      "reopen",
      "negative:Other 2",
      "leave",
      "reopen",
      "type:T0",
      "leave",
    ],
    what: "words typed after an outright refusal that followed a clash go out, also when they are the page's old copy of the row",
  },
  {
    kind: "requirement",
    sent: [
      {
        ops: [
          { node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "Other 2" },
        ],
      },
      {
        ops: [
          { node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "Other 2" },
        ],
      },
    ],
    steps: [
      "type:Other 2",
      "leave",
      "reopen",
      "type:",
      "leave",
      "others",
      "lose",
      "lose",
      "remountCached",
    ],
    what: "an edit emptied back to the saved words whose sends were stopped while somebody else stored the same words is tried again under its own key, and the saved words do not go over theirs",
  },
  {
    kind: "check",
    sent: [
      setNegative("N2"),
      {
        ops: [
          { node: `dispatch://check/${FIRST}`, op: "text", revision: "3", text: "T1" },
          {
            fields: { negative_control: "Other 2" },
            node: `dispatch://check/${FIRST}`,
            op: "set",
            revision: "3",
          },
        ],
      },
    ],
    steps: [
      "negative:N2",
      "leave",
      "forget",
      "others",
      "reopen",
      "negative:Other 2",
      "leave",
      "read",
      "reopen",
      "type:T1 ",
      "leave",
      "cut",
    ],
    what: "a read that shows somebody changed only the row words holds back only those, so a Fails when nobody else changed goes out with the next words and no note says again that somebody changed the row",
  },
  {
    kind: "post",
    sent: [postEdit("T2", "1"), postEdit("T0", "2")],
    steps: [
      "type:T2",
      "leave",
      "reopen",
      "type:T0",
      "leave",
      "forget",
      "read",
      "forbid",
      "reopen",
      "type:",
      "leave",
      "reopen",
      "type:T0",
    ],
    what: "words refused outright, then emptied so that the row shows its saved words, and typed again are not sent again and the row says they are not saved",
  },
  {
    kind: "post",
    sent: [postEdit("T2", "1")],
    steps: [
      "type:T2",
      "leave",
      "lose",
      "remountCached",
      "reopen",
      "type:",
      "leave",
      "reopen",
      "type:T1 ",
    ],
    what: "an edit whose answer was lost stays held when the person empties the row back to its saved words, so a read that shows it stored is not taken for somebody else's change",
  },
  {
    kind: "post",
    sent: [postEdit("T2", "1")],
    steps: ["type:T2", "leave", "forget", "reopen", "type:T1", "leave", "readLate"],
    what: "a read from before the person's own edit, whose answer was lost, shows no change by somebody else: the later words wait for a newer read, with no note that somebody changed the row",
  },
  {
    kind: "post",
    row: { text: "T2" },
    sent: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        body: "T0",
        under: `dispatch://requirement/${IDS.r1}`,
      },
      postEdit("T1", "1"),
      postEdit("T2", "2"),
    ],
    start: "new",
    steps: [
      "type:T0",
      "leave",
      "reopen",
      "type:T1",
      "leave",
      "answer",
      "read",
      "reopen",
      "type:T2",
      "leave",
      "answer",
      "readLate",
      "read",
      "answer",
    ],
    what: "words typed on in a new post while its saves are answered all go out: a read from before the last save that comes after it is not taken for somebody else's change",
  },
  {
    kind: "post",
    sent: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        body: "T0",
        under: `dispatch://requirement/${IDS.r1}`,
      },
    ],
    start: "new",
    steps: ["type:T0", "leave", "reopen", "type:T1", "answer", "type:T2", "read", "type:Other 2"],
    what: "words typed on in a new post are not sent between two letters when its save is answered",
  },
  {
    kind: "post",
    sent: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        body: "T0",
        under: `dispatch://requirement/${IDS.r1}`,
      },
    ],
    start: "new",
    steps: ["type:T0", "leave", "reopen", "type:T1", "leave", "reopen", "type:T2", "answer"],
    what: "words typed on in a new post that was left and opened again while its save was out are not sent between two letters either",
  },
  {
    kind: "post",
    row: { text: "T1" },
    sent: [
      {
        after: `dispatch://requirement/${IDS.r1}`,
        body: "T0",
        under: `dispatch://requirement/${IDS.r1}`,
      },
      postEdit("T1", "1"),
    ],
    start: "new",
    steps: ["type:T0", "leave", "reopen", "type:T1", "answer", "wait", "read", "wait", "answer"],
    what: "words typed on in a new post while its save was out wait at the next pause for a read, since the answer to the save gives no revision, and then go out at the revision that read shows",
  },
  {
    kind: "requirement",
    row: { text: "T1" },
    sent: [
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "1", text: "T2" }] },
      { ops: [{ node: `dispatch://requirement/${FIRST}`, op: "text", revision: "2", text: "T1" }] },
    ],
    steps: [
      "type:T2",
      "leave",
      "reopen",
      "type:T1",
      "leave",
      "forget",
      "readLate",
      "read",
      "answer",
    ],
    what: "a second edit of a requirement whose first one had landed waits past a read from before it and goes out at the revision of the first",
  },
];

for (const { what, kind, start = "saved", steps, sent, line, row } of CASES) {
  test(what, async () => {
    const played = await play(kind, start, steps);
    expect(played.sent as unknown[]).toEqual([...sent]);
    if (line !== undefined) expect(played.line).toMatchObject(line);
    if (row !== undefined) {
      expect(played.row).toMatchObject(row);
      const isSaved = played.line?.failed !== TREE_WORDS.notes.textChanged;
      if (played.line !== undefined && isSaved)
        expect(played.line.text).toBe(played.row?.text ?? "");
    }
    expect(played.fault).toBeUndefined();
  });
}

const WALKS = Number(process.env.TREE_WALKS ?? 1_500);
const FIRST_SEED = Number(process.env.TREE_WALK_SEED ?? 1);
const LENGTH = 18;

for (const start of ["saved", "new", "opened"] as const) {
  for (const kind of KINDS) {
    test(`whatever the order of typing, leaving, answers and other people's changes, the words of ${start === "opened" ? "an" : "a"} ${start} ${kind} are not lost, repeated or put over another person's`, async () => {
      const shortest = new Map<string, string>();
      for (let seed = FIRST_SEED; seed < FIRST_SEED + WALKS; seed += 1) {
        const roll = dice(seed * 7_919);
        const steps =
          seed % 2 === 0
            ? Array.from({ length: LENGTH }, () => STEPS[roll(STEPS.length)] as Step)
            : Array.from({ length: LENGTH / 2 }, () => ROUNDS[roll(ROUNDS.length)] ?? []).flat();
        const { fault, said } = await play(kind, start, steps);
        if (fault === undefined) continue;
        const held = shortest.get(fault);
        if (held === undefined || said.length < held.length) shortest.set(fault, said);
      }
      expect([...shortest].map(([fault, said]) => `${fault}\n${said}`).join("\n\n")).toBe("");
    });
  }
}
