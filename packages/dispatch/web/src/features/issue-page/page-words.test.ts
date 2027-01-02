import { expect, test } from "bun:test";
import type { Actor, AskResolution } from "@legion/contracts";
import { compiledBlockSchema } from "../doc/schema";
import { ASK_RESOLUTION_WORDS, askResolutionBadge } from "../refs/actor";
import { freeze } from "./page-structure";
import {
  AUTHOR_KIND_WORDS,
  BLOCK_ATTRIBUTE_LABELS,
  blockAttributeLabel,
  CHECK_WHEN_WORDS,
  GAP_LINES,
  GAP_WORDS,
  GLYPH_NAMES,
  GLYPH_TOKENS,
  isReader,
  NODE_FACT_LABELS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  NODE_TYPES,
  type NodeState,
  nodeFactLabel,
  nodeStateWord,
  nodeStateWords,
  nodeTypeName,
  PLAN_WORDS,
  RESULT_VERDICT_WORDS,
  VERIFICATION_WORDS,
} from "./page-words";
import {
  joinTables,
  type PartWords,
  type TableName,
  WORD_CLASHES,
  type WordClash,
  type WordFile,
} from "./page-words-parts";
import { PLAN_WORDS as PLAN_WORDS_DRAWN } from "./plan-filter/plan-words";
import { PROPERTY_LABELS } from "./property-labels";

const schema = compiledBlockSchema;

function blockType(name: string) {
  const type = schema.types.find((candidate) => candidate.name === name);
  if (type === undefined) {
    throw new Error(`blocks.json declares no ${name} block`);
  }
  return type;
}

function choicesOf(type: string, attribute: string): readonly string[] {
  const choices = blockType(type).attributes[attribute]?.choices;
  if (choices === undefined) {
    throw new Error(`the ${type} block's ${attribute} declares no choices`);
  }
  return choices;
}

test("every node type has a plain name, and no name is an internal token", () => {
  expect(NODE_TYPES.length).toBeGreaterThan(0);
  for (const type of NODE_TYPES) {
    const name = NODE_TYPE_NAMES[type];
    expect(name).toMatch(/^[a-z]+(?: [a-z]+)*$/);
  }
});

test("every block type the schema declares has a name, and one it does not still reads", () => {
  for (const type of schema.types) {
    expect(Object.keys(NODE_TYPE_NAMES)).toContain(type.name);
    expect(nodeTypeName(type.name)).toBe(
      NODE_TYPE_NAMES[type.name as keyof typeof NODE_TYPE_NAMES]
    );
  }
  expect(Object.keys(NODE_TYPE_NAMES)).not.toContain("gantt_chart");
  expect(nodeTypeName("gantt_chart")).toBe("gantt chart");
});

test("a type the model gives no state has no state words, and the ask, the check and the decision have theirs", () => {
  for (const type of NODE_TYPES) {
    if (type === "ask" || type === "check" || type === "decision") {
      continue;
    }
    expect(nodeStateWords(type)).toBeUndefined();
  }
  expect(Object.keys(NODE_STATE_WORDS.ask).sort()).toEqual(
    [...new Set([...choicesOf("ask", "state"), ...Object.keys(ASK_RESOLUTION_WORDS)])].sort()
  );
  expect(Object.keys(NODE_STATE_WORDS.decision).sort()).toEqual([
    "change_requested",
    "kept",
    "replaced",
    "waiting_review",
  ]);
  expect(nodeStateWord("no-result")).toBe("No result");
  expect(nodeStateWord("answered")).toBe("Answered");
  expect(nodeStateWord("waiting_review")).toBe("Waiting for review");
  expect(nodeStateWord("kept")).toBe("Kept by");
  expect(nodeStateWord("replaced")).toBe("Replaced");
});

test("every state of every type is drawn by the one word the page declares for it", () => {
  const byType: Readonly<Record<string, Readonly<Record<string, string>>>> = NODE_STATE_WORDS;
  for (const [type, words] of Object.entries(byType)) {
    for (const [state, word] of Object.entries(words)) {
      expect(nodeStateWord(state as NodeState), `${type}'s ${state}`).toBe(word);
    }
  }
});

test("every glyph token has an accessible name", () => {
  const tokens = [
    ...NODE_TYPES.map((type) => GLYPH_TOKENS.types[type]),
    ...Object.values(GLYPH_TOKENS.states.ask),
    ...Object.values(GLYPH_TOKENS.states.check),
    ...Object.values(GLYPH_TOKENS.states.decision),
    ...Object.values(GLYPH_TOKENS.statements),
    GLYPH_TOKENS.no_check,
    ...Object.values(GLYPH_TOKENS.authors),
  ];
  for (const token of tokens) {
    expect(GLYPH_NAMES[token]).toMatch(/\S/);
  }
  expect(Object.keys(GLYPH_NAMES).sort()).toEqual([...tokens].sort());
  expect(GLYPH_NAMES["check-passed"]).toBe("Check: passed");
  expect(GLYPH_NAMES["check-no-result"]).toBe("Check: no result");
  expect(GLYPH_NAMES["check-older"]).toBe("Check: out of date");
  expect(GLYPH_NAMES["check-unmarked"]).toBe("Check: cannot tell");
  expect(GLYPH_NAMES["check-unreadable"]).toBe("Check: could not read");
  expect(GLYPH_NAMES["decision-waiting-review"]).toBe("Decision: waiting for review");
  expect(GLYPH_NAMES["decision-change-requested"]).toBe("Decision: change requested");
  expect(GLYPH_NAMES["ask-declined"]).toBe("Question: declined");
  expect(GLYPH_NAMES["decision-kept"]).toBe("Decision: kept");
  expect(GLYPH_NAMES[GLYPH_TOKENS.statements.met]).toBe(VERIFICATION_WORDS.states.met);
  expect(GLYPH_NAMES[GLYPH_TOKENS.no_check]).toBe(GAP_WORDS.no_check);
  expect(GLYPH_NAMES["plan-task"]).toBe("plan task");
  expect(GLYPH_NAMES[GLYPH_TOKENS.authors.person]).toBe("Written by a person");
  expect(GLYPH_NAMES[GLYPH_TOKENS.authors.agent]).toBe("Written by an agent");
});

function keyOffenders(path: string, table: object, named: readonly string[]): readonly string[] {
  const keys = new Set(Object.keys(table));
  const names = new Set(named);
  return [
    ...[...keys]
      .filter((key) => !names.has(key))
      .map((key) => `${path}.${key} is a key the shape does not name`),
    ...[...names].filter((name) => !keys.has(name)).map((name) => `${path}.${name} is missing`),
  ];
}

test("every glyph token key is one the page's own tables name, and no other", () => {
  const states: Readonly<Partial<Record<string, object>>> = GLYPH_TOKENS.states;
  const stateWords: Readonly<Record<string, object>> = NODE_STATE_WORDS;
  const offenders = [
    ...keyOffenders("GLYPH_TOKENS", GLYPH_TOKENS, [
      "authors",
      "no_check",
      "states",
      "statements",
      "types",
    ]),
    ...keyOffenders("GLYPH_TOKENS.types", GLYPH_TOKENS.types, NODE_TYPES),
    ...keyOffenders("GLYPH_TOKENS.authors", GLYPH_TOKENS.authors, Object.keys(AUTHOR_KIND_WORDS)),
    ...keyOffenders(
      "GLYPH_TOKENS.statements",
      GLYPH_TOKENS.statements,
      Object.keys(VERIFICATION_WORDS.states)
    ),
    ...keyOffenders("GLYPH_TOKENS.states", states, Object.keys(stateWords)),
    ...Object.entries(stateWords).flatMap(([type, words]) => {
      const tokens = states[type];
      return tokens === undefined
        ? []
        : keyOffenders(`GLYPH_TOKENS.states.${type}`, tokens, Object.keys(words));
    }),
  ];
  expect(offenders).toEqual([]);
});

test("every gap a row draws has a short word, one per gap the page names", () => {
  expect(Object.keys(GAP_WORDS).sort()).toEqual(Object.keys(GAP_LINES).sort());
  for (const [kind, word] of Object.entries(GAP_WORDS)) {
    expect(word, `the gap ${kind} is named with an internal token`).toMatch(/^[A-Z][^_.]*$/);
  }
});

test("every property has a plain name, and no name is an internal token", () => {
  for (const [field, label] of Object.entries(PROPERTY_LABELS)) {
    expect(label, `${field} is named with an internal token`).toMatch(/^[A-Z][^_]*$/);
  }
  expect(PROPERTY_LABELS.route).toBe("Messages go to");
  expect(PROPERTY_LABELS.blocked_by).toBe("Blocked by");
});

test("every `when` the block schema declares reads as words", () => {
  expect(Object.keys(CHECK_WHEN_WORDS).sort()).toEqual([...choicesOf("check", "when")].sort());
  expect(CHECK_WHEN_WORDS.before_merge).toBe("before the merge");
  for (const words of Object.values(CHECK_WHEN_WORDS)) {
    expect(words.includes("_")).toBe(false);
  }
});

test("every block attribute the schema declares has a label, and one it does not still reads", () => {
  for (const type of schema.types) {
    for (const attribute of Object.keys(type.attributes)) {
      expect(Object.keys(BLOCK_ATTRIBUTE_LABELS)).toContain(attribute);
      expect(blockAttributeLabel(attribute).includes("_")).toBe(false);
    }
  }
  expect(Object.keys(BLOCK_ATTRIBUTE_LABELS)).not.toContain("owner_of_record");
  expect(blockAttributeLabel("owner_of_record")).toBe("owner of record");
});

test("every fact a node's body draws has a plain label, and a block attribute keeps its own", () => {
  for (const [name, label] of Object.entries(NODE_FACT_LABELS)) {
    expect(label, `the fact ${name} is named with an internal token`).toMatch(/^[a-z][^_]*$/);
  }
  expect(nodeFactLabel("stands")).toBe("how it stands");
  expect(nodeFactLabel("negative_control")).toBe(BLOCK_ATTRIBUTE_LABELS.negative_control);
  expect(nodeFactLabel("owner_of_record")).toBe("owner of record");
});

test("a result's verdict reads as a word", () => {
  expect(Object.keys(RESULT_VERDICT_WORDS).sort()).toEqual(["fail", "pass"]);
  for (const word of Object.values(RESULT_VERDICT_WORDS)) {
    expect(word).toMatch(/^[A-Z][^_]*$/);
  }
});

test("each way a question is closed has one word on its card and in the list", () => {
  expect(Object.keys(ASK_RESOLUTION_WORDS).sort()).toEqual([
    "declined",
    "document_deleted",
    "resolved",
    "retracted",
    "withdrawn",
  ]);
  for (const [kind, word] of Object.entries(ASK_RESOLUTION_WORDS)) {
    const resolution: AskResolution = {
      actor: { id: "alice", kind: "user" },
      at: "2026-10-25T00:00:00Z",
      kind,
      reason: "",
    };
    expect(askResolutionBadge(resolution), kind).toBe(word);
    expect(nodeStateWord(kind as NodeState), kind).toBe(word);
  }
});

test("the reader's own words are theirs whatever the case of the login", () => {
  const alice: Actor = { id: "Alice", kind: "user" };
  expect(isReader(alice, "alice")).toBe(true);
  expect(isReader({ ...alice, act: { session: "planner" } }, "alice")).toBe(false);
});

function entriesOf(value: unknown): unknown {
  if (Array.isArray(value)) {
    return value.map(entriesOf);
  }
  if (typeof value === "object" && value !== null) {
    return Object.entries(value).map(([key, held]) => [key, entriesOf(held)]);
  }
  return value;
}

function unfrozenIn(value: unknown, path: string): readonly string[] {
  if (typeof value !== "object" || value === null) {
    return [];
  }
  return [
    ...(Object.isFrozen(value) ? [] : [path]),
    ...Object.entries(value).flatMap(([key, held]) => unfrozenIn(held, `${path}.${key}`)),
  ];
}

function partFile<const Add extends PartWords["add"]>(letter: string, add: Add) {
  return freeze({
    file: `page-words-${letter}.ts`,
    module: { default: { add, unasked: [], answers: [] } },
  } as const);
}

interface JoinRow {
  readonly title: string;
  readonly name: TableName;
  readonly main: object;
  readonly files: readonly WordFile[];
  readonly table: object;
  readonly clashes: readonly WordClash[];
}

test("the join adds each file's keys after the table's own, nested as the table is, and names each key two files give with both files", () => {
  const rows: readonly JoinRow[] = [
    {
      title:
        "a key that a part adds comes after the table's own keys, and a part that adds to another table adds nothing",
      name: "CONTROL_LABELS",
      main: freeze({ accept: "Accept", retry: "Retry" }),
      files: [
        partFile("j", { CONTROL_LABELS: { about: "About" } }),
        partFile("l", { GAP_WORDS: { no_owner: "No owner" } }),
      ],
      table: { accept: "Accept", retry: "Retry", about: "About" },
      clashes: [],
    },
    {
      title: "a nested key goes into the table's own sub-table",
      name: "NODE_REFERENCES_WORDS",
      main: freeze({ edges: { cites: "cites" }, heading: "Referenced by" }),
      files: [
        partFile("j", {
          NODE_REFERENCES_WORDS: { edges: { constrained_by: "constrained statement" } },
        }),
      ],
      table: {
        edges: { cites: "cites", constrained_by: "constrained statement" },
        heading: "Referenced by",
      },
      clashes: [],
    },
    {
      title: "two parts add different keys to one sub-table, and both keys stay with no clash",
      name: "NODE_REFERENCES_WORDS",
      main: freeze({ edges: { cites: "cites" } }),
      files: [
        partFile("j", {
          NODE_REFERENCES_WORDS: { edges: { constrained_by: "constrained statement" } },
        }),
        partFile("m", { NODE_REFERENCES_WORDS: { edges: { served_by: "served by" } } }),
      ],
      table: {
        edges: { cites: "cites", constrained_by: "constrained statement", served_by: "served by" },
      },
      clashes: [],
    },
    {
      title: "page-words.ts and part J both give `retry`, and the table's own word stays",
      name: "CONTROL_LABELS",
      main: freeze({ retry: "Retry" }),
      files: [partFile("j", { CONTROL_LABELS: { retry: "Try again" } })],
      table: { retry: "Retry" },
      clashes: [{ key: "CONTROL_LABELS.retry", files: ["page-words.ts", "page-words-j.ts"] }],
    },
    {
      title: "parts J and M both give one nested key, and part J's word stays",
      name: "NODE_REFERENCES_WORDS",
      main: freeze({ edges: { cites: "cites" } }),
      files: [
        partFile("j", { NODE_REFERENCES_WORDS: { edges: { served_by: "served by" } } }),
        partFile("m", { NODE_REFERENCES_WORDS: { edges: { served_by: "is served by" } } }),
      ],
      table: { edges: { cites: "cites", served_by: "served by" } },
      clashes: [
        {
          key: "NODE_REFERENCES_WORDS.edges.served_by",
          files: ["page-words-j.ts", "page-words-m.ts"],
        },
      ],
    },
    {
      title: "a key of the table whose value is undefined stays",
      name: "NODE_FACT_LABELS",
      main: freeze({ answer: "answer", unknown: undefined }),
      files: [partFile("s", { NODE_FACT_LABELS: { superseded: "Superseded" } })],
      table: { answer: "answer", unknown: undefined, superseded: "Superseded" },
      clashes: [],
    },
    {
      title:
        "a merge two levels down leaves each frozen input as it was, and the table is frozen at every level",
      name: "GLYPH_TOKENS",
      main: freeze({ states: { check: { failed: "check-failed" } }, types: { ask: "type-ask" } }),
      files: [
        partFile("m", { GLYPH_TOKENS: { states: { check: { stale: "check-stale" } } } }),
        partFile("z", { GLYPH_TOKENS: { states: { lens: { open: "lens-open" } } } }),
      ],
      table: {
        states: {
          check: { failed: "check-failed", stale: "check-stale" },
          lens: { open: "lens-open" },
        },
        types: { ask: "type-ask" },
      },
      clashes: [],
    },
  ];
  for (const row of rows) {
    const inputs = entriesOf([row.main, row.files]);
    const { table, clashes } = joinTables(row.name, row.main, row.files);
    expect(entriesOf(table), row.title).toEqual(entriesOf(row.table));
    expect(clashes, row.title).toEqual(row.clashes);
    expect(unfrozenIn(table, row.name), `${row.title}: these objects are not frozen`).toEqual([]);
    expect(entriesOf([row.main, row.files]), `${row.title}: the join changed its inputs`).toEqual(
      inputs
    );
  }

  const joined = joinTables(
    "CONTROL_LABELS",
    freeze({ accept: "Accept", sub: { first: "First" } } as const),
    [
      partFile("j", { CONTROL_LABELS: { b: "B" } }),
      partFile("m", { CONTROL_LABELS: { sub: { second: "Second" } } }),
    ] as const
  ).table;
  const added: "B" = joined.b;
  const nested: "Second" = joined.sub.second;
  expect([joined.accept, joined.sub.first, added, nested]).toEqual([
    "Accept",
    "First",
    "B",
    "Second",
  ]);
  // @ts-expect-error No file gives `missing`, so the joined table has no such key.
  expect(joined.missing).toBeUndefined();

  const lensFile = partFile("w", {
    GLYPH_TOKENS: { types: { lens: "type-lens" } },
    NODE_TYPE_NAMES: { lens: "lens" },
  });
  const typeNames = joinTables("NODE_TYPE_NAMES", freeze({ ask: "question" } as const), [
    lensFile,
  ] as const).table;
  const glyphTokens = joinTables("GLYPH_TOKENS", freeze({ types: { ask: "type-ask" } } as const), [
    lensFile,
  ] as const).table satisfies { types: Record<"ask" | "lens", string> };
  const lensName: "lens" = typeNames.lens;
  expect([lensName, glyphTokens.types.lens]).toEqual(["lens", "type-lens"]);

  const acceptsPartWords = (_words: PartWords): void => {};
  acceptsPartWords({
    // @ts-expect-error `LENS_WORDS` is not a table of `TABLE_NAMES`.
    add: { LENS_WORDS: { title: "Lens" } },
    unasked: [],
    answers: [],
  });

  acceptsPartWords({
    add: {
      // @ts-expect-error `PRESET_NAMES` takes keys only in page-words.ts.
      PRESET_NAMES: { bogus: "Bogus" },
    },
    unasked: [],
    answers: [],
  });
  acceptsPartWords({
    add: {
      // @ts-expect-error `CHECK_WHEN_WORDS` takes keys only in page-words.ts.
      CHECK_WHEN_WORDS: { bogus: "Bogus" },
    },
    unasked: [],
    answers: [],
  });
  acceptsPartWords({
    add: {
      // @ts-expect-error `RESULT_STANDS_WORDS` takes keys only in page-words.ts.
      RESULT_STANDS_WORDS: { bogus: "Bogus" },
    },
    unasked: [],
    answers: [],
  });
  acceptsPartWords({
    add: {
      // @ts-expect-error `DELIVERY_STATE_WORDS` takes keys only in page-words.ts.
      DELIVERY_STATE_WORDS: { bogus: "Bogus" },
    },
    unasked: [],
    answers: [],
  });
  acceptsPartWords({
    add: {
      // @ts-expect-error `AUTHOR_KIND_WORDS` takes keys only in page-words.ts.
      AUTHOR_KIND_WORDS: { bogus: "Bogus" },
    },
    unasked: [],
    answers: [],
  });

  const noSatisfies = {
    add: { CONTROL_LABELS: {}, PRESET_NAMES: { bogus: "Bogus" } },
    unasked: [],
    answers: [],
  } as const;
  const acceptsWordFile = (_file: WordFile): void => {};
  acceptsWordFile({
    file: "page-words-q.ts",
    // @ts-expect-error `PRESET_NAMES` takes keys only in page-words.ts.
    module: { default: noSatisfies },
  });
  const closedAdd = { CONTROL_LABELS: {}, PRESET_NAMES: { bogus: "Bogus" } } as const;
  acceptsPartWords({
    // @ts-expect-error `PRESET_NAMES` takes keys only in page-words.ts.
    add: closedAdd,
    unasked: [],
    answers: [],
  });
});

test("no key is given by two of the files the page's words are joined from", () => {
  const clashes = WORD_CLASHES.map(
    ({ key, files: [first, second] }) => `${key}: ${first} and ${second}`
  );
  expect(clashes).toEqual([]);
});

test("the plan chart draws the page's own plan words: the chart reads them from its own module, so a word added to the table elsewhere would be drawn nowhere", () => {
  expect({ ...PLAN_WORDS }).toEqual({ ...PLAN_WORDS_DRAWN });
});
