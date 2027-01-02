import { expect, test } from "bun:test";
import type { ConversationNode } from "../conversation-wire";
import { answered, IDS, KEY, nodeId, sampleNodes, treeNode } from "../tree-fixtures";
import { findingRead, lensAddress, lensRead, readingOf, riskRead } from "./analysis-fixtures";
import { analysisOf, withAnalyses } from "./analysis-nodes";

const POST_ADDRESS = `dispatch://${KEY}/comment/${IDS.post}`;
const ISSUE = `dispatch://${KEY}`;
const LENS = (made: number) => nodeId(100 + made);
const FINDING = (made: number, block: string) => `lens/${LENS(made)}#b-${block}`;
const RISK = (made: number) => nodeId(200 + made);

function post(partial: Partial<ConversationNode> = {}): ConversationNode {
  return treeNode({ id: IDS.post, kind: "comment", text: "Ship the canary first.", ...partial });
}

const added = (
  given: readonly ConversationNode[],
  issueLenses?: Parameters<typeof withAnalyses>[1]
) => withAnalyses(given, issueLenses).slice(given.length);

const placed = (nodes: readonly ConversationNode[]) =>
  nodes.map((node) => [node.kind, node.id, node.parent?.kind ?? null, node.parent?.id ?? null]);

test("an issue with no lens and no reading gets back the very list it gave", () => {
  const plain = sampleNodes();
  expect(withAnalyses(plain)).toBe(plain);
  const empty = plain.map((node) => ({ ...node, lenses: [], readings: [] }));
  expect(withAnalyses(empty, [])).toBe(empty);
  expect(withAnalyses(empty, null)).toBe(empty);
});

test("each lens, finding and risk is a node of its own kind, named by its graph node's id, under the node it stands on", () => {
  const nodes = [
    post({
      lenses: [
        lensRead(1, POST_ADDRESS, {
          findings: [findingRead(1, "f1", "The rollback was never tried.")],
          risks: [riskRead(1, "The canary hides a slow leak.")],
        }),
        lensRead(2, POST_ADDRESS),
        lensRead(3, lensAddress(1)),
        lensRead(4, findingRead(1, "f1", "").address),
        lensRead(5, riskRead(1, "").address),
      ],
    }),
  ];
  expect(placed(added(nodes))).toEqual([
    ["lens", LENS(1), "comment", IDS.post],
    ["finding", FINDING(1, "f1"), "lens", LENS(1)],
    ["lens", LENS(4), "finding", FINDING(1, "f1")],
    ["risk", RISK(1), "lens", LENS(1)],
    ["lens", LENS(5), "risk", RISK(1)],
    ["lens", LENS(3), "lens", LENS(1)],
    ["lens", LENS(2), "comment", IDS.post],
  ]);
});

test("a lens node carries its read, its verdict as its words, its author and its time", () => {
  const found = findingRead(1, "f1", "Found.");
  const lens = lensRead(1, POST_ADDRESS, { findings: [found] });
  const [made, finding] = added([post({ lenses: [lens] })]);
  expect(analysisOf(made ?? post())).toEqual({ kind: "lens", lens });
  expect(made?.text).toBe("Verdict 1.");
  expect(made?.made_at).toBe(lens.created_at);
  expect(made?.author).toEqual([{ id: lens.author?.id ?? "", kind: "session" }]);
  expect(analysisOf(finding ?? post())).toEqual({ finding: found, kind: "finding" });
  expect(finding?.text).toBe("Found.");
  expect(finding?.made_at).toBeNull();
  expect(analysisOf(post())).toBeUndefined();
});

test("a lens, a finding, a risk or a reading that is gone adds no node", () => {
  const ask = answered(
    treeNode({
      id: IDS.q1,
      kind: "ask",
      readings: [{ ...readingOf(1, "Gone."), state: "gone" }],
      text: "Ship on Monday?",
    })
  );
  const nodes = [
    post({
      lenses: [
        lensRead(1, POST_ADDRESS, {
          findings: [
            findingRead(1, "f1", "Kept."),
            findingRead(1, "f2", "Gone.", { state: "gone" }),
          ],
          risks: [riskRead(1, "Gone too.", { state: "gone" })],
        }),
        lensRead(2, POST_ADDRESS, { state: "gone" }),
      ],
    }),
    ask,
  ];
  expect(added(nodes).map((node) => node.id)).toEqual([LENS(1), FINDING(1, "f1")]);
});

test("readings stand under the answered ask in the order they were made; an open ask adds none", () => {
  const ask = answered(
    treeNode({
      id: IDS.q1,
      kind: "ask",
      readings: [readingOf(1, "Reads it as a yes."), readingOf(2, "Reads it as urgent.")],
      text: "Ship on Monday?",
    })
  );
  const open = treeNode({
    id: IDS.q2,
    kind: "ask",
    readings: [readingOf(3, "Never drawn.")],
    text: "Which day?",
  });
  const made = added([ask, open]);
  expect(placed(made)).toEqual([
    ["reading", nodeId(301), "ask", IDS.q1],
    ["reading", nodeId(302), "ask", IDS.q1],
  ]);
  expect(made[0]?.text).toBe("Reads it as a yes.");
  expect(analysisOf(made[0] ?? ask)).toEqual({
    kind: "reading",
    reading: readingOf(1, "Reads it as a yes."),
  });
});

test("the issue's lenses stand among the top nodes by the time each was made, a lens on one under it", () => {
  const early = treeNode({
    id: IDS.c1,
    kind: "comment",
    made_at: "2026-12-21T00:30:00Z",
    text: "A.",
  });
  const reply = treeNode(
    { id: IDS.reply1, kind: "comment", made_at: "2026-12-21T01:30:00Z", text: "Re." },
    early
  );
  const late = treeNode({
    id: IDS.c2,
    kind: "comment",
    made_at: "2026-12-21T02:30:00Z",
    text: "B.",
  });
  const lenses = [lensRead(1, ISSUE), lensRead(3, ISSUE), lensRead(4, lensAddress(1))];
  expect(placed(withAnalyses([early, reply, late], lenses))).toEqual([
    ["comment", IDS.c1, null, null],
    ["comment", IDS.reply1, "comment", IDS.c1],
    ["lens", LENS(1), null, null],
    ["comment", IDS.c2, null, null],
    ["lens", LENS(3), null, null],
    ["lens", LENS(4), "lens", LENS(1)],
  ]);
});

test("a node the list already holds adds no copy, and what stands on it points at the node held", () => {
  const held = treeNode({ id: FINDING(1, "f1"), kind: "lens_block", text: "Found." });
  const lens = treeNode({ id: LENS(1), kind: "lens", text: "Verdict 1." });
  const nodes = [
    post({
      lenses: [
        lensRead(1, POST_ADDRESS, { findings: [findingRead(1, "f1", "Found.")] }),
        lensRead(4, findingRead(1, "f1", "").address),
      ],
    }),
    lens,
    held,
  ];
  expect(placed(added(nodes))).toEqual([["lens", LENS(4), "lens_block", FINDING(1, "f1")]]);
});

test("a lens or a finding the list already holds keeps its place and takes the lens's read, so one row draws it whole", () => {
  const found = findingRead(1, "f1", "Found whole.");
  const lens = lensRead(1, POST_ADDRESS, { findings: [found], verdict: null });
  const bare = treeNode({ id: LENS(1), kind: "lens", text: "" });
  const block = treeNode({ id: FINDING(1, "f1"), kind: "lens_block", text: "Found." }, bare);
  const nodes = [post({ lenses: [lens] }), bare, block];
  const drawn = withAnalyses(nodes);
  expect(placed(drawn)).toEqual(placed(nodes));
  expect(analysisOf(drawn[1] ?? post())).toEqual({ kind: "lens", lens });
  expect(drawn[1]).toMatchObject({ author: [{ kind: "session" }], made_at: lens.created_at });
  expect(analysisOf(drawn[2] ?? post())).toEqual({ finding: found, kind: "finding" });
  expect(drawn[2]?.text).toBe("Found whole.");
  expect(withAnalyses([bare, block])).toEqual([bare, block]);
});

test("a lens read on the issue and on a node adds one node, the node's", () => {
  const nodes = [post({ lenses: [lensRead(1, POST_ADDRESS)] })];
  const made = withAnalyses(nodes, [lensRead(1, POST_ADDRESS), lensRead(2, ISSUE)]).slice(1);
  expect(placed(made)).toEqual([
    ["lens", LENS(2), null, null],
    ["lens", LENS(1), "comment", IDS.post],
  ]);
});
