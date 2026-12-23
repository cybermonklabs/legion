export const SUMMARY_SENTENCES = [
  "The issue page draws one ordered body in place of nine tabs.",
  "Every property with a value is visible at every width.",
  "Each requirement's reasoning — its decisions — is one press away.",
] as const;

export const SUMMARY_BLOCK_ID = "summary";

export const OPEN_QUESTION_BLOCK_ID = "q-open";

export const CHECK_STATE_ORDER = [
  "passed",
  "failed",
  "no-result",
  "older",
  "unmarked",
  "no-control",
] as const;

export type SeededCheckState = (typeof CHECK_STATE_ORDER)[number];

export function checkStateOf(index: number): SeededCheckState {
  return CHECK_STATE_ORDER[(index - 1) % CHECK_STATE_ORDER.length];
}

export function requirementBlockId(index: number): string {
  return `r${index}`;
}

export function checkBlockId(index: number): string {
  return `c${index}`;
}

export function planTaskBlockId(index: number): string {
  return `t${index}`;
}

export const CITATION_BLOCK_ID = "r-cites";

export function citationText(issueKey: string, slug: string): string {
  return `The measurements behind the first requirement are in dispatch://${issueKey}/artifact/${slug}.`;
}

export function citationRequirement(issueKey: string, slug: string): string {
  return `:::requirement{#${CITATION_BLOCK_ID}}\n${citationText(issueKey, slug)}\n:::`;
}

export function specBlockRef(issueKey: string, blockId: string): string {
  return `dispatch://${issueKey}/spec#b-${blockId}`;
}

function counted(count: number): number[] {
  return Array.from({ length: count }, (_, index) => index + 1);
}

export function requirementText(index: number): string {
  if (index === 1) {
    return (
      "Every property of the issue that carries a value is visible at every width the page draws, " +
      "with no control opened and no sideways scroll. The right-hand panel holds the rest."
    );
  }
  return `Requirement ${index} of the redesign stands on a row of its own.`;
}

export function checkText(index: number): string {
  return `Check ${index} of the redesign holds its own row and its own state.`;
}

export function rewordedCheckText(index: number): string {
  return `Check ${index} of the redesign holds its own row, its own state and its own shape.`;
}

export function planTaskText(index: number): string {
  return `Task ${index} of the redesign is one step of the build.`;
}

export function decisionBlockId(index: number): string {
  return `d${index}`;
}

interface SeededDecision {
  readonly body: string;
  readonly fromAsk?: boolean;
  readonly heading: string;
  readonly replaced?: boolean;
  readonly shaped: readonly string[];
  readonly unsure?: boolean;
}

function seededDecisions(options: { askRef: string; issueKey: string }): SeededDecision[] {
  const block = (index: number) => specBlockRef(options.issueKey, requirementBlockId(index));
  return [
    {
      body: `Chosen so the page makes no request per node. Shapes ${block(1)} and ${block(2)}.`,
      heading: "Draw the tree from one read",
      shaped: [block(1), block(2)],
    },
    {
      body: `Decided in ${options.askRef}. Shapes ${block(3)}, ${block(4)} and ${block(5)}.`,
      fromAsk: true,
      heading: "Keep every address the old page answered",
      shaped: [block(3), block(4), block(5)],
    },
    {
      body: "A reader who never finds the newest question would change this.",
      heading: "Fold to the frontier and not to a depth",
      shaped: [],
      unsure: true,
    },
    {
      body: "A word and a shape carry every state, so no reader depends on a colour.",
      heading: "Name every state with a word and a shape",
      shaped: [],
    },
    {
      body: `One panel holds the properties and the conversation. Shapes ${block(4)}.`,
      heading: "Put every remaining property in one panel",
      shaped: [block(4)],
    },
    {
      body: `A document is a node under the block that cites it. Shapes ${block(5)}.`,
      heading: "Draw a document under the block that cites it",
      shaped: [block(5)],
    },
    {
      body: `Replaced by the tree above: the rail hid 744 px at 1440 px. Shapes ${block(6)}.`,
      heading: "Keep the metadata rail behind a sideways scroll",
      replaced: true,
      shaped: [block(6)],
    },
  ];
}

export function decisionClosingWords(issueKey: string, index: number): string {
  return seededDecisions({ askRef: "", issueKey })[index - 1]?.body.split(". ").at(-1) ?? "";
}

export function decisionsPart(options: {
  askRef: string;
  count: number;
  issueKey: string;
}): string {
  const blocks = seededDecisions(options)
    .slice(0, options.count)
    .map((decision, at) => {
      const attributes = [
        `#${decisionBlockId(at + 1)}`,
        ...(decision.shaped.length > 0 ? [`shaped="${decision.shaped.join(" ")}"`] : []),
        ...(decision.fromAsk === true ? [`from_ask="${options.askRef}"`] : []),
        ...(decision.unsure === true ? ['uncertainty="high"'] : []),
        ...(decision.replaced === true ? ['replaced="true"'] : []),
      ];
      return `:::decision{${attributes.join(" ")}}\n### ${decision.heading}\n\n${decision.body}\n:::`;
    });
  return `## Decisions\n\n${blocks.join("\n\n")}\n`;
}

function summaryCallout(): string {
  const sentences = SUMMARY_SENTENCES.join(" ");
  return `:::callout{#${SUMMARY_BLOCK_ID} title="What this issue is"}\n${sentences}\n:::`;
}

function openQuestionBlock(): string {
  return `:::ask{#${OPEN_QUESTION_BLOCK_ID} urgency="med"}
At which width does the identity block condense?

- 1024 px: the phone layout begins there anyway.
- 1280 px: the preset row keeps its labels above that width.
:::`;
}

export function specDocument(options: {
  openQuestion: boolean;
  requirements: number;
  summary: boolean;
}): string {
  const blocks: string[] = [];
  if (options.summary) blocks.push(summaryCallout());
  for (const index of counted(options.requirements)) {
    blocks.push(`:::requirement{#${requirementBlockId(index)}}\n${requirementText(index)}\n:::`);
  }
  if (options.openQuestion) blocks.push(openQuestionBlock());
  return `${blocks.join("\n\n")}\n`;
}

export function verificationDocument(options: {
  checks: number;
  issueKey: string;
  requirements: number;
}): string {
  const blocks = counted(options.checks).map((index) => {
    const served = ((index - 1) % options.requirements) + 1;
    const serves = specBlockRef(options.issueKey, requirementBlockId(served));
    const state = checkStateOf(index);
    const control =
      state === "no-control"
        ? ""
        : ' negative_control="Draw a row with no state and the test fails."';
    const when = state === "no-control" || state === "unmarked" ? "after_merge" : "before_merge";
    return (
      `:::check{#${checkBlockId(index)} serves="${serves}" surface="browser"` +
      ` run="bun run e2e -- e2e/issue-layout.e2e.ts" when="${when}"${control}}\n` +
      `${checkText(index)}\n:::`
    );
  });
  return `How the issue page is proved.\n\n${blocks.join("\n\n")}\n`;
}

export function planDocument(options: {
  issueKey: string;
  planTasks: number;
  requirements: number;
}): string {
  const taskRef = (index: number) =>
    `dispatch://${options.issueKey}/artifact/plan-md#b-${planTaskBlockId(index)}`;
  const blocks = counted(options.planTasks).map((index) => {
    const attributes: string[] = [];
    if (index < options.planTasks) {
      const served = ((index - 1) % options.requirements) + 1;
      attributes.push(`serves="${specBlockRef(options.issueKey, requirementBlockId(served))}"`);
    }
    if (index >= 2 && index <= 7) attributes.push(`needs="${taskRef(index - 1)}"`);
    const head = attributes.length === 0 ? "" : ` ${attributes.join(" ")}`;
    return `:::plan_task{#${planTaskBlockId(index)}${head}}\n${planTaskText(index)}\n:::`;
  });
  return `How the issue page gets built.\n\n${blocks.join("\n\n")}\n`;
}

export const SPINE_REQUIREMENTS = {
  servedTwiceA: "r-served-a",
  servedTwiceB: "r-served-b",
  shapedElsewhere: "r-shaped-elsewhere",
  unexplained: "r-unexplained",
} as const;

export const SPINE_DECISION_BLOCK_ID = "d-spine";

export const SPINE_CHECK_BLOCK_ID = "c-two";

export const SPINE_ANSWERED_QUESTION = "Which node does a requirement with no parent sit under?";

export const SPINE_SPEC = `:::requirement{#${SPINE_REQUIREMENTS.unexplained}}
Nothing explains this requirement: it names no node it came from.
:::

:::requirement{#${SPINE_REQUIREMENTS.shapedElsewhere}}
A decision links this requirement while the answered question stands elsewhere.
:::

:::requirement{#${SPINE_REQUIREMENTS.servedTwiceA}}
The first requirement one check serves.
:::

:::requirement{#${SPINE_REQUIREMENTS.servedTwiceB}}
The second requirement that same check serves.
:::
`;

export function spineDecisionsPart(issueKey: string, askId: string): string {
  const shaped = specBlockRef(issueKey, SPINE_REQUIREMENTS.shapedElsewhere);
  const ask = `dispatch://${issueKey}/ask/${askId}`;
  return (
    `## Decisions\n\n:::decision{#${SPINE_DECISION_BLOCK_ID} shaped="${shaped}" from_ask="${ask}"}\n` +
    "### Link a requirement the question does not\n\n" +
    `Shapes ${shaped}, while ${ask} is the question that was answered.\n:::\n`
  );
}

export function spineVerificationDocument(issueKey: string): string {
  const serves = [SPINE_REQUIREMENTS.servedTwiceA, SPINE_REQUIREMENTS.servedTwiceB]
    .map((requirement) => specBlockRef(issueKey, requirement))
    .join(" ");
  return (
    `How the spine is proved.\n\n:::check{#${SPINE_CHECK_BLOCK_ID} serves="${serves}" ` +
    `surface="browser" run="bun run e2e -- e2e/issue-layout.e2e.ts" ` +
    `negative_control="Draw the check under one parent and the test fails."}\n` +
    "One check serves two requirements and is drawn under both.\n:::\n"
  );
}

export const PLAN_ORDER_TASKS = {
  first: "t1",
  gone: "t9",
  knotA: "t4",
  knotB: "t5",
  loose: "t6",
  second: "t2",
  third: "t3",
} as const;

/** The estimate `planOrderDocument` writes, in minutes, on each task the order places where it is
 *  asked to (`sized`): one `size` attribute, a whole number of minutes (`30`), for each. */
export const PLAN_ORDER_MINUTES = 30;

/** A plan whose tasks are written in an order their `needs` refuse: `t1` needs `t2` and `t2`
 *  needs `t3`, so the page draws `t3`, `t2`, `t1`; `t3` serves two statements, and is one task;
 *  `t4` and `t5` need each other; `t6` needs `t9`, which `seedPlanOrder` then removes, leaving
 *  a `needs` the plan does not hold - the one way such a pointer is made, since a write that
 *  introduces one is refused and a write that keeps one unchanged is not
 *  (`packages/envoy/internal/dispatch/pmdoc/pointers.go`). With `sized`, `t1`, `t2`, `t3` and `t6`
 *  each hold a size of `PLAN_ORDER_MINUTES` minutes, so each has a known end and the Plan view's
 *  chart draws its planned bar and the curves that join two of them; without it no task holds a
 *  size. */
export function planOrderDocument(
  issueKey: string,
  holdsGone: boolean,
  { sized = false }: { readonly sized?: boolean } = {}
): string {
  const task = (id: string) => `dispatch://${issueKey}/artifact/plan-md#b-${id}`;
  const T = PLAN_ORDER_TASKS;
  const sizedTasks: readonly string[] = sized ? [T.first, T.second, T.third, T.loose] : [];
  const block = (id: string, serves: string, needs?: string, alsoServes?: string) =>
    `:::plan_task{#${id} serves="${specBlockRef(issueKey, serves)}` +
    `${alsoServes === undefined ? "" : ` ${specBlockRef(issueKey, alsoServes)}`}"` +
    `${sizedTasks.includes(id) ? ` size="${PLAN_ORDER_MINUTES}"` : ""}` +
    `${needs === undefined ? "" : ` needs="${task(needs)}"`}}\n` +
    `Task ${id} of the redesign is one step of the build.\n:::`;
  const blocks = [
    block(T.first, requirementBlockId(1), T.second),
    block(T.second, requirementBlockId(2), T.third),
    block(T.third, requirementBlockId(3), undefined, requirementBlockId(1)),
    block(T.knotA, requirementBlockId(1), T.knotB),
    block(T.knotB, requirementBlockId(2), T.knotA),
    block(T.loose, requirementBlockId(3), T.gone),
    ...(holdsGone ? [block(T.gone, requirementBlockId(1))] : []),
  ];
  return `How the issue page gets built.\n\n${blocks.join("\n\n")}\n`;
}
