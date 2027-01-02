import { expect, test } from "bun:test";
import { NODE_ADDRESSES_MAX } from "@legion/contracts/dispatch-api-constants";
import { http } from "msw";
import { displayTree } from "../__tests__/display-trees";
import { listedNode, pageOfNodes } from "../__tests__/listed-nodes";
import { answerRequests } from "../__tests__/network";
import { api } from "./client";
import { issueDecisionsOf, type ListedNode, type NodePage, referenceTargetOf } from "./node-list";

const SPEC = "dispatch://CORE-1/spec";
const SESSION = { id: "s-1", kind: "session", session_proven: true } as const;
const ALICE = { id: "alice", kind: "user" } as const;

const given = (value: object) =>
  Object.fromEntries(Object.entries(value).filter(([, member]) => member !== undefined));

const cited: readonly (readonly [string, Partial<ListedNode>, object])[] = [
  [
    "an issue",
    { issue: { status: "todo" }, kind: "issue", title: "Ship it", title_tree: displayTree("Ship") },
    { gone: false, kind: "issue", name: "Ship it", name_tree: displayTree("Ship"), status: "todo" },
  ],
  [
    "an edited comment of a session",
    { edited_at: "2026-11-20T01:00:00Z", made_by: SESSION, title: "Agreed." },
    {
      author: SESSION,
      edited_at: "2026-11-20T01:00:00Z",
      gone: false,
      kind: "comment",
      name: "Agreed.",
    },
  ],
  [
    "a deleted comment",
    { deleted_at: "2026-11-20T01:00:00Z", deleted_by: ALICE, made_by: ALICE },
    {
      author: ALICE,
      deleted_at: "2026-11-20T01:00:00Z",
      deleted_by: ALICE,
      gone: false,
      kind: "comment",
      name: "",
    },
  ],
  [
    "a block, by its whole text",
    {
      block: { text: "First line.\nSecond line.", text_tree: displayTree("First line.") },
      document: { address: SPEC, artifact_id: "spec-id", block_id: "a", name: "spec.md" },
      kind: "block",
      title: "First line.",
      title_tree: displayTree("First line."),
    },
    {
      document_name: "spec.md",
      gone: false,
      kind: "block",
      name: "First line.\nSecond line.",
      text_tree: displayTree("First line."),
    },
  ],
  [
    "a block that left its document",
    { block: { text: "" }, kind: "block", state: "gone" },
    { gone: true, kind: "block", name: "" },
  ],
  [
    "a block at the version that its address names",
    { block: { pin: { text: "As it read." }, text: "As it reads." }, kind: "block" },
    { gone: false, kind: "block", name: "As it reads.", pin: { text: "As it read." } },
  ],
  [
    "a block at a version that alone names it",
    { block: { pin: { text: "As it read." }, text: "" }, kind: "block" },
    { gone: false, kind: "block", name: "As it read.", pin: { text: "As it read." } },
  ],
  [
    "a block at a version, removed since",
    { block: { pin: { text: "As it read." }, text: "" }, kind: "block", state: "gone" },
    { gone: true, kind: "block", name: "", pin: { text: "As it read." } },
  ],
  [
    "a block whose index is behind its document",
    { block: { index_owed: true, text: "" }, kind: "block" },
    { gone: false, index_owed: true, kind: "block", name: "" },
  ],
  [
    "the question of an ask",
    { ask: { part: "question" }, block: { text: "Ship it?" }, kind: "ask", title: "Ship it?" },
    { ask_part: "question", gone: false, kind: "block", name: "Ship it?" },
  ],
  [
    "a finding",
    {
      finding: {
        lens: "dispatch://CORE-1/lens/lens-1",
        rank: 1,
        text: "It is slow.",
        text_tree: displayTree("It is slow."),
      },
      kind: "finding",
    },
    { gone: false, kind: "block", name: "It is slow.", text_tree: displayTree("It is slow.") },
  ],
  [
    "a short id that two nodes carry",
    { ambiguous: true, state: "gone" },
    { ambiguous: true, gone: true, kind: "comment", name: "" },
  ],
];

test.each([
  ["dispatch://CORE-1/artifact/old-plan", "issue", "artifact"],
  [SPEC, "issue", "artifact"],
  ["dispatch://CORE-1", "issue", "issue"],
  [`${SPEC}#b-store`, "ask", "ask"],
  ["dispatch://CORE-1/comment/c-1", "comment", "comment"],
])("%s, answered by a node of the kind %s, is a target of the kind %s", (ref, kind, named) => {
  const node = listedNode({ address: "dispatch://CORE-1", kind, ref, title: "Ship it" });
  expect(given(referenceTargetOf(node))).toEqual({
    gone: false,
    kind: named,
    name: "Ship it",
    ref,
  });
});

test.each(cited)("a cited node reads as the page's target: %s", (_name, fields, target) => {
  const ref = "dispatch://CORE-1/written-short";
  const node = listedNode({ address: "dispatch://CORE-1/whole", ref, ...fields });
  expect(given(referenceTargetOf(node))).toEqual({ ...target, ref });
});

test("a block is named by its first 480 characters, and never by half of a reference", () => {
  const reference = "dispatch://CORE-1/spec#b-store";
  const nameOf = (text: string) =>
    referenceTargetOf(listedNode({ address: SPEC, block: { text }, kind: "block" })).name;
  const whole = "😀".repeat(480);
  expect(nameOf(whole)).toBe(whole);
  expect(nameOf(`${whole}😀`)).toBe(whole);
  const fits = `${"x".repeat(479 - reference.length)} ${reference}`;
  expect(nameOf(`${fits} and more`)).toBe(fits);
  const words = "x".repeat(470);
  expect(nameOf(`${words} ${reference} and more`)).toBe(words);
  expect(nameOf(`${words} [the store of the notices](${reference})`)).toBe(words);
  expect(nameOf(`${"x".repeat(473)} CORE-12345 and more`)).toBe("x".repeat(473));
  expect(nameOf(`${words} \`${reference}\` and more`)).toBe(words);
});

type Decided = Partial<NonNullable<ListedNode["decision"]>>;

function decided(id: string, fields: Partial<ListedNode>, decision: Decided): ListedNode {
  return listedNode({
    address: `dispatch://CORE-1/${id}`,
    decision: { answer_state: null, answered_at: null, changed_at: null, ...decision } as never,
    id,
    kind: "block",
    ...fields,
  });
}

const at = (minute: number) => `2026-11-20T00:${String(minute).padStart(2, "0")}:00Z`;

test("the decisions of every page stand with the open questions first, and each group oldest first", () => {
  const open = { answer_state: "open" } as const;
  const resolution = { at: at(4) } as Decided["resolution"];
  const pages = [
    pageOfNodes([
      decided("open-late", { created_at: at(50), kind: "ask" }, open),
      decided("changed", { created_at: at(59) }, { changed_at: at(6) }),
      decided("answered", { created_at: at(1), kind: "ask" }, { answered_at: at(9) }),
      decided("same-b", {}, { changed_at: at(7) }),
      decided("same-ask", { kind: "ask" }, { answered_at: at(7) }),
    ]),
    pageOfNodes([
      decided("same-a", {}, { changed_at: "2026-11-20T00:07:00.000Z" }),
      decided("open-early", { created_at: at(40), kind: "ask" }, open),
      decided("resolved", { created_at: at(2), kind: "ask" }, { resolution }),
      decided("asked", { created_at: at(5), kind: "ask" }, {}),
      decided("no-time", { created_at: at(58) }, {}),
    ]),
  ];
  expect(issueDecisionsOf(pages).entries.map(({ node }) => node.id)).toEqual([
    "open-early",
    "open-late",
    "no-time",
    "resolved",
    "asked",
    "changed",
    "same-ask",
    "same-a",
    "same-b",
    "answered",
  ]);
});

test("a decision names its document only where a block of it is the decision", () => {
  const document = { address: SPEC, artifact_id: "spec-id", name: "spec.md" };
  const [block, ask] = issueDecisionsOf([
    pageOfNodes([
      decided("a", { document: { ...document, block_id: "d1" } }, { changed_at: at(1) }),
      decided("b", { document, kind: "ask", state: "overtaken" }, { answered_at: at(2) }),
      listedNode({ address: SPEC, kind: "artifact" }),
    ]),
  ]).entries;
  expect(block).toMatchObject({
    document: { artifact_id: "spec-id", block_id: "d1" },
    node: { id: "a", kind: "block" },
    ref: "dispatch://CORE-1/a",
    state: "live",
  });
  expect(ask).toMatchObject({ document: null, node: { id: "b", kind: "ask" }, state: "overtaken" });
});

function answerPages(pages: readonly NodePage[]): string[] {
  const asked: string[] = [];
  answerRequests(
    http.get("/api/v2/nodes", ({ request }) => {
      const { pathname, search, searchParams } = new URL(request.url);
      asked.push(`${pathname}${search}`);
      return Response.json(pages[Number(searchParams.get("page_token") ?? 0)]);
    })
  );
  return asked;
}

test("an issue's decisions are read to their last page, each page at the address that the one before names", async () => {
  const first = "/api/v2/nodes?issue=CORE-1&kind=decision&limit=200";
  const index_owed = { documents: ["spec-id"] } as unknown as NodePage["index_owed"];
  const total = 3;
  const page = (id: string, next: string | null): NodePage => ({
    index_owed,
    items: [decided(id, {}, { changed_at: at(1) })],
    next,
    total,
  });
  const asked = answerPages([
    page("c", `${first}&page_token=1`),
    page("b", `${first}&page_token=2`),
    page("a", null),
  ]);
  const read = await api.getIssueDecisions("CORE-1");
  expect(read.entries.map(({ node }) => node.id)).toEqual(["a", "b", "c"]);
  expect(read.index_owed).toEqual(index_owed);
  expect(asked).toEqual([first, `${first}&page_token=1`, `${first}&page_token=2`]);
});

test("the spec's marks ask for the decisions by their own view", async () => {
  const asked = answerPages([pageOfNodes([])]);
  expect(await api.getIssueDecisions("CORE-1", "spec-marks")).toEqual({ entries: [] });
  expect(asked).toEqual(["/api/v2/nodes?issue=CORE-1&kind=decision&limit=200&view=spec-marks"]);
});

test("the cited nodes are asked for by their addresses, with their authors whole and no second page", async () => {
  const refs = ["dispatch://CORE-1", "dispatch://CORE-1/spec#b-a"];
  const answered = [...refs].reverse();
  const asked = answerPages([
    pageOfNodes(answered.map((ref) => listedNode({ address: ref, ref }))),
  ]);
  const { targets } = await api.getReferenceTargets(refs);
  expect(targets.map(({ ref }) => ref)).toEqual(answered);
  const query = new URLSearchParams([
    ["include", "made_by"],
    ["limit", String(NODE_ADDRESSES_MAX)],
    ...refs.map((ref) => ["ref", ref]),
  ]);
  expect(asked).toEqual([`/api/v2/nodes?${query}`]);
});
