import { buildReferencePath, parseNodeReference } from "../web/src/features/refs/routes";
import { shortDay } from "../web/src/features/issue-page/node-time";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  answerAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  deleteComment,
  editArtifact,
  editComment,
  getArtifact,
  getAsk,
  getIssueDecisions,
  getIssueResults,
  listComments,
  recordCheckResult,
  retractCheckResult,
} from "./api";
import { recordClipboard } from "./clipboard";
import {
  type HeaderField,
  type HeaderPlace,
  type HeaderScenario,
  type HeaderSurface,
  type HeaderWrite,
  readHeaderSurface,
} from "./foundation-state-driver";
import { tabTo } from "./foundation-tooltip-driver";
import { seedPlanOrder, seedWholeIssue } from "./issue-layout-seed";
import { asPlanner, awaitBlockAsk, HEAD_SHA, PROJECT } from "./issue-layout-seed-support";
import { PLAN_ORDER_TASKS, requirementText, specBlockRef } from "./issue-layout-seed-text";
import { gotoIssue, issuePage } from "./issue-page";
import { longWords } from "./issue-page-g";
import { caretInRowBlock } from "./issue-page-i";
import { planBody, planChart, planView } from "./issue-page-k";
import { composer, composerField, composerTarget } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import {
  asRecorder,
  RUNBOOK,
  STATEMENT_B_WORDS,
  verificationBody,
  verificationCard,
  verificationCheck,
  verificationIssueRow,
} from "./issue-page-v";
import { expect, type Locator, type Page } from "./test";

const PLAN = "features/issue-page/plan-filter/PlanFilterBody.tsx";
const SPEC = "features/issue-page/spec-filter/SpecFilterBody.tsx";
const VERIFICATION = "features/issue-page/verification-filter/VerificationFilterBody.tsx";
const ANSWER_FIRST = "Keep every header field.";
const ANSWER_WHOLE = `${ANSWER_FIRST} Preserve the second sentence exactly.`;
const QUESTION = "Which original header fields must remain?";
const OBSERVED = "Read the result evidence.";
const RESULT_RUN = "bun run e2e -- e2e/issue-page-v.e2e.ts";
const NEGATIVE_CONTROL = "Remove the evidence link and the check fails.";
const REPLY = "Keep the original fields and their reading order.";

interface LinkedStateSeed {
  readonly key: string;
  readonly nodes: { readonly a: string; readonly b: string; readonly c: string; readonly check: string };
  readonly specSlug: string;
  readonly verificationSlug: string;
  readonly row: Locator;
  readonly result: Locator;
  readonly copied: () => Promise<string[]>;
  readonly resultDay: string;
}

function field(
  id: string,
  place: HeaderPlace,
  locator: Locator,
  expected: string | RegExp
): HeaderField {
  return { id, place, locator, expected };
}

function content(id: string, locator: Locator, expected: string | RegExp): HeaderField {
  return { id, place: "content", locator, expected };
}

async function open(page: Page, width: number, path: string): Promise<void> {
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ width, height: 900 });
  await gotoIssue(page, path);
}

async function reachRow(page: Page, row: Locator, label: string): Promise<void> {
  await expect(row, `${label}: one actual row`).toHaveCount(1);
  const tree = row.locator('xpath=ancestor::*[@role="tree"][1]');
  await expect(tree, `${label}: row belongs to the real outline`).toHaveCount(1);
  await tabTo(page, tree.locator('[data-node-row][tabindex="0"]'), `${label}: native tree entry`);
  await page.keyboard.press("Home");
  const rows = tree.locator("[data-node-row]");
  const ids = await rows.evaluateAll((elements) => elements.map((element) => element.getAttribute("data-node-id")));
  const id = await row.getAttribute("data-node-id");
  const at = ids.indexOf(id);
  expect(at, `${label}: target is in the outline's source order`).toBeGreaterThanOrEqual(0);
  for (let index = 0; index < at; index += 1) await page.keyboard.press("j");
  await expect(row, `${label}: real Home/j path reaches the row`).toBeFocused();
}

function replyWrite(
  page: Page,
  key: string,
  row: Locator,
  target: { readonly kind: "statement"; readonly artifact: string; readonly quote: string } | { readonly kind: "comment"; readonly id: string }
): HeaderWrite {
  const box = composer(page);
  const draft = composerField(page);
  return {
    completion: "mounted",
    pattern: `**/api/v1/issues/${key}/comments`,
    method: "POST",
    async start() {
      await reachRow(page, row, "Spec reply");
      await page.keyboard.press("r");
      await expect(draft, "r opens the original foot composer").toBeFocused();
      await expect(composerTarget(page)).toBeVisible();
      await draft.fill(REPLY);
      await page.keyboard.press("Enter");
    },
    async pending() {
      await expect(box.getByRole("button", { name: "Sending…", exact: true })).toBeVisible();
    },
    async failed() {
      await expect(box.getByRole("alert")).toContainText(/Dispatch refused this message|foundation header write refused/iu);
      await expect(draft).toHaveValue(REPLY);
      await expect(box.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
    },
    retry: () => box.getByRole("button", { name: "Retry", exact: true }).click(),
    async done() {
      await expect(box.getByRole("alert")).toHaveCount(0);
      await expect.poll(async () => {
        const comments = (await listComments(key)).filter((comment) => comment.body === REPLY);
        if (comments.length !== 1) return false;
        const comment = comments[0];
        return target.kind === "statement"
          ? comment?.anchor?.artifact_id === target.artifact && comment.anchor.quote === target.quote
          : comment?.reply_to === target.id;
      }, { message: "Dispatch stores exactly one retried reply on its real target" }).toBe(true);
      await expect(row).toBeVisible();
    },
  };
}

async function planSeed(page: Page, width: number) {
  const seeded = await seedPlanOrder();
  const { slug: planSlug } = await getArtifact(seeded.planArtifactId);
  await open(page, width, `/issues/${seeded.key}/plan`);
  await expect(planChart(page).locator("[data-plan-bar-row]")).toHaveCount(4);
  await expect(planChart(page).locator("[data-plan-cycle-row]")).toHaveCount(1);
  await expect.poll(async () => (await planChart(page).locator("[data-plan-bar]").first().boundingBox())?.width ?? 0).toBeGreaterThan(0);
  return { ...seeded, planSlug };
}

function cycleFields(root: Locator): HeaderField[] {
  return [
    field("cycle", "issue", root.getByText("Steps that need each other", { exact: true }), "Steps that need each other"),
    ...[PLAN_ORDER_TASKS.knotA, PLAN_ORDER_TASKS.knotB].map((id) =>
      field(`task-${id}`, "issue", root.getByRole("link", { name: `Task ${id} of the redesign is one step of the build.`, exact: true }), `Task ${id} of the redesign is one step of the build.`)
    ),
  ];
}

async function decisionSeed() {
  const seeded = await seedWholeIssue();
  await editArtifact(seeded.specArtifactId, {
    ops: [{ op: "insert", after: "end", markdown:
      `:::ask{#header-answer urgency="high" shaped="${specBlockRef(seeded.key, "r7")}"}\n${QUESTION}\n\n- Keep\n- Change\n:::\n\n` +
      `:::ask{#header-person urgency="high" shaped="${specBlockRef(seeded.key, "r8")}"}\nWho keeps the source fields?\n:::\n\n` +
      `:::decision{#header-unsure uncertainty="high" shaped="${specBlockRef(seeded.key, "r9")}"}\nKeep [the evidence](/people/alice) with every field.\n:::` }],
  }, asPlanner);
  const own = await awaitBlockAsk(seeded.key, "header-answer");
  const person = await awaitBlockAsk(seeded.key, "header-person");
  await answerAsk(own, { expected_edited_at: null, selected: ["Keep"], text: ANSWER_WHOLE });
  await answerAsk(person, { expected_edited_at: null, selected: [], text: "Keep the original source." }, { login: "bob" });
  const [{ slug: specSlug }, ownRead, personRead] = await Promise.all([
    getArtifact(seeded.specArtifactId), getAsk(own), getAsk(person),
  ]);
  const ownAt = ownRead.ask.answer?.at;
  const personAt = personRead.ask.answer?.at;
  if (ownAt === undefined || personAt === undefined) throw new Error("The real answered asks have no recorded answer time");
  const decisions = (await getIssueDecisions(seeded.key)).entries ?? [];
  const agent = decisions.find((entry) => entry.document?.block_id === "header-unsure");
  const original = decisions.find((entry) => entry.document?.block_id === "d1");
  if (agent?.changed_at == null || original?.changed_at == null) throw new Error("The real seeded decisions have no last-change time");
  const route = parseNodeReference(agent.ref);
  if (route === undefined || route.kind === "person") throw new Error("The real unsure decision has no page destination");
  const agentPath = buildReferencePath(route);
  return {
    ...seeded, specSlug, own, person, agentPath,
    ownDay: shortDay(ownAt), personDay: shortDay(personAt),
    agentDay: shortDay(agent.changed_at), originalDay: shortDay(original.changed_at),
  };
}

async function linkedSeed(page: Page, width: number): Promise<LinkedStateSeed> {
  const seeded = await seedWholeIssue();
  const [{ slug: specSlug }, { slug: verificationSlug }] = await Promise.all([
    getArtifact(seeded.specArtifactId), getArtifact(seeded.verificationArtifactId),
  ]);
  await editArtifact(seeded.specArtifactId, { ops: [
    { op: "replace", find: requirementText(1), with: longWords("stated", 200) },
    { op: "replace", find: requirementText(2), with: STATEMENT_B_WORDS },
  ] });
  await editArtifact(seeded.verificationArtifactId, { ops: [
    { op: "retype", block: "c1", type: "check", attributes: {
      serves: [specBlockRef(seeded.key, "r1"), specBlockRef(seeded.key, "r2")],
      surface: "browser", run: RESULT_RUN, when: "before_merge", negative_control: NEGATIVE_CONTROL,
    } },
    { op: "replace", find: "Check 1 of the redesign holds its own row and its own state.",
      with: `Read [the runbook](${RUNBOOK}) before the run, and then ${specBlockRef(seeded.key, "r2")}.` },
    { op: "insert", after: "end", markdown:
      ':::check{#header-loose surface="cli" run="printf evidence" when="before_merge"}\nA loose check keeps its own columns.\n:::' },
  ] });
  const recorded = await recordCheckResult(seeded.key, {
    check: "c1", commit: HEAD_SHA, verdict: "fail", failed: 2, skipped: 1, excluded: 1,
    surface: "browser", run: RESULT_RUN, role: "tester", negative_control: NEGATIVE_CONTROL,
    observed: "Read the [result evidence](/people/alice).",
  }, asRecorder);
  const checks = (await getIssueResults(seeded.key)).checks ?? [];
  const withdrawn = checks.find((check) => check.block_id === "c2")?.results?.[0];
  if (withdrawn === undefined) throw new Error("The whole-issue seed has no failed result to retract");
  await retractCheckResult(withdrawn.id, { reason: "The run was against the wrong branch." }, asRecorder);
  const child = await createIssue({ force: true, parent: seeded.key, project: PROJECT, title: "A child's check serves the last statement" });
  await createIssueArtifact(child.key, { name: "verification.md", content:
    `:::check{#header-below serves="${specBlockRef(seeded.key, "r12")}" surface="browser" run="bun run e2e" when="before_merge"}\nThe child checks its parent's statement.\n:::` });
  const copied = await recordClipboard(page);
  await open(page, width, `/issues/${seeded.key}/verification`);
  const nodes = {
    a: blockNodeId(specSlug, "r1"), b: blockNodeId(specSlug, "r2"),
    c: blockNodeId(specSlug, "r12"), check: blockNodeId(verificationSlug, "c1"),
  };
  const row = verificationCard(page, nodes.a).locator(`[data-verification-check][data-node-id="${nodes.check}"]`);
  await expect(row).toHaveCount(1);
  await expect(row.locator('span[data-node-state="failed"]')).toHaveText("Failed");
  const result = row.locator(`[data-verification-result][data-node-id="${recorded.result.id}"]`);
  await expect(result.locator("[data-node-words]")).toHaveText(OBSERVED);
  return { key: seeded.key, nodes, specSlug, verificationSlug, row, result, copied, resultDay: shortDay(recorded.result.created_at) };
}

function checkFields(row: Locator, resultDay: string): HeaderField[] {
  const result = row.locator("[data-verification-result]").first();
  return [
    content("words", row.locator("[data-verification-check-words] [data-node-words]"), /^Read the runbook before the run, and then /u),
    content("runbook", row.getByRole("link", { name: "the runbook", exact: true }), "the runbook"),
    content("statement-reference", row.locator("[data-verification-check-words] [data-row-reference]"), "The check that serves the first…"),
    content("surface", row.locator("[data-check-surface]"), "browser"),
    content("also-under", row.locator("[data-node-trail]"), "Also under The check that serves the first…"),
    content("state", row.locator('span[data-node-state="failed"]'), "Failed"),
    content("result-standing", result.getByText("Counts for this check", { exact: true }), "Counts for this check"),
    content("result-author", result.locator("[data-node-author]"), "Recorder"),
    content("result-at", result.locator("[data-node-time]"), resultDay),
    content("result-observed", result.locator("[data-node-words]"), OBSERVED),
    content("earlier-results", row.locator("[data-verification-earlier]"), "1 earlier result"),
  ];
}

function factFields(root: Locator, values: readonly (readonly [string, string])[], prefix = ""): HeaderField[] {
  return values.map(([name, expected]) => content(`${prefix}${name}`, root.locator("dt").filter({ hasText: new RegExp(`^${name}$`, "u") }).locator("+ dd"), expected));
}

async function exerciseCheck(page: Page, seeded: LinkedStateSeed): Promise<void> {
  const { row, result, copied } = seeded;
  const words = row.locator("[data-verification-check-words]");
  await tabTo(page, words, "Verification check words");
  await expect(row).toHaveAttribute("aria-expanded", "true");
  const checkFacts = row.locator(":scope > div").first().locator("[data-node-body]");
  const resultFacts = result.locator("[data-node-body]");
  const facts = [
    ...factFields(checkFacts, [["when", "before the merge"], ["surface", "browser"], ["run", `${RESULT_RUN} Copy`], ["negative control", NEGATIVE_CONTROL]], "check-"),
    ...factFields(resultFacts, [["verdict", "Fail"], ["how it stands", "Up to date"], ["role", "no role of this issue"], ["surface", "browser"], ["run", `${RESULT_RUN} Copy`], ["negative control", NEGATIVE_CONTROL], ["failed", "2"], ["skipped", "1"], ["excluded", "1"]], "result-"),
  ];
  await readHeaderSurface({ root: row, headerless: true, title: words, firstControl: words, fields: facts }, "Verification opened check/result facts");
  const copy = checkFacts.getByRole("button", { name: "Copy the command", exact: true });
  await tabTo(page, copy, "Check command copy");
  await page.keyboard.press("Enter");
  await expect.poll(copied).toContain(RESULT_RUN);
  const earlier = row.locator("[data-verification-earlier]");
  await tabTo(page, earlier, "Earlier results disclosure");
  await page.keyboard.press("Enter");
  await expect(earlier).toHaveAttribute("aria-expanded", "true");
  await expect(row.locator("[data-verification-result]")).toHaveCount(2);
  await expect(row.locator("[data-verification-result] [data-node-words]")).toHaveText([OBSERVED, "1 passed"]);
  await expect(row.locator("[data-verification-result]").nth(1)).not.toHaveAttribute("data-result-stands");
  await expect(result).toHaveAttribute("data-result-stands", "");
  await page.keyboard.press("Enter");
  await expect(row.locator("[data-verification-result]")).toHaveCount(1);
  await reachRow(page, row, "Verification check row");
  await page.keyboard.press("Enter");
  await expect(row).toHaveAttribute("aria-expanded", "false");
  await expect(row.locator("[data-node-body]")).toHaveCount(0);
  await page.keyboard.press("Enter");
  await expect(row).toHaveAttribute("aria-expanded", "true");
  await page.keyboard.press("j");
  await expect(row).toHaveAttribute("aria-expanded", "true");
  await expect(row.getByRole("link", { name: "the runbook", exact: true })).toHaveAttribute("href", RUNBOOK);
  await expect(result.getByRole("link", { name: "result evidence", exact: true })).toHaveAttribute("href", "/people/alice");
  for (const [block, state, word, expected] of [
    ["c2", "retracted", "Retracted", "Check 2 of the redesign holds its own row and its own state."],
    ["c3", "no-result", "No result", "Check 3 of the redesign holds its own row and its own state."],
    ["c4", "older", "Out of date", "Check 4 of the redesign holds its own row, its own state and its own shape."],
    ["c5", "unmarked", "Cannot tell", "Check 5 of the redesign holds its own row and its own state."],
    ["c6", "passed", "Passed", "Check 6 of the redesign holds its own row and its own state."],
  ] as const) {
    const variant = verificationCheck(page, blockNodeId(seeded.verificationSlug, block));
    await readHeaderSurface({
      root: variant, headerless: true, title: variant.locator("[data-verification-check-words]"), firstControl: variant,
      fields: [
        content("words", variant.locator("[data-verification-check-words] [data-node-words]"), expected),
        content("state", variant.locator(`span[data-node-state="${state}"]`), word),
      ],
    }, `Verification check ${state} content`);
  }
  const loose = verificationCheck(page, blockNodeId(seeded.verificationSlug, "header-loose"));
  await expect(loose).toHaveAttribute("data-verification-loose", "");
  await readHeaderSurface({
    root: loose, headerless: true, title: loose.locator("[data-verification-check-words]"), firstControl: loose,
    fields: [
      content("words", loose.locator("[data-verification-check-words] [data-node-words]"), "A loose check keeps its own columns."),
      content("surface", loose.locator("[data-check-surface]"), "cli"),
      content("state", loose.locator('span[data-node-state="no-result"]'), "No result"),
      content("gap", loose.locator('[data-gap-kind="serves_nothing"]'), /statement/u),
    ],
  }, "Verification loose-check columns");
  await expect(loose.locator("[data-verification-result]")).toHaveCount(0);
  await expect(loose.locator("[data-verification-earlier]")).toHaveCount(0);
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: `${PLAN}::CycleLine`, baseKeys: [],
    async mount(page, width) {
      const seeded = await planSeed(page, width);
      // The real chip order: Tab from Chart reaches Steps, and Enter presses it.
      await planView(page, "chart").focus();
      await page.keyboard.press("Tab");
      await expect(planView(page, "steps")).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
      const root = planBody(page).locator("[data-plan-cycle]");
      await expect(root).toHaveCount(1);
      const firstControl = root.getByRole("link").first();
      return {
        root, header: root.locator(":scope > .design-row"), title: root.getByText("Steps that need each other", { exact: true }), firstControl,
        fields: cycleFields(root),
        async exercise() {
          await tabTo(page, firstControl, "Plan steps cycle's first task link");
          await expect(firstControl).toHaveAttribute("href", `/issues/${seeded.key}/artifacts/${seeded.planSlug}#b-t4`);
          await page.keyboard.press("Tab");
          await expect(root.getByRole("link").nth(1)).toBeFocused();
          await page.keyboard.press("Enter");
          await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/artifacts/${seeded.planSlug}#b-t5$`, "u"));
        },
      };
    },
  },
  {
    key: `${PLAN}::CycleRow`, baseKeys: [],
    async mount(page, width) {
      const seeded = await planSeed(page, width);
      const root = planChart(page).locator("[data-plan-cycle-row]");
      return {
        root, header: root.locator("[data-plan-cycle] > .design-row"), title: root.getByText("Steps that need each other", { exact: true }), firstControl: root,
        fields: cycleFields(root),
        async exercise() {
          // PlanChart's j/k traversal skips cycle rows (traversable: bar only), and the row's centre
          // is a task link, so press its own words to focus the row.
          await root.getByText("Steps that need each other", { exact: true }).click();
          await expect(root, "Plan cycle: a press on its words focuses the cycle row").toBeFocused();
          await page.keyboard.press("f");
          await expect(root.getByRole("link").first()).toBeFocused();
          await page.keyboard.press("Escape");
          await expect(root).toBeFocused();
          await page.keyboard.press("Enter");
          await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/conversation#b-t4$`, "u"));
        },
      };
    },
  },
  {
    key: `${PLAN}::BarRow`, baseKeys: [],
    async mount(page, width) {
      const seeded = await planSeed(page, width);
      const root = planChart(page).locator(`[data-plan-bar-row][data-node-id="${blockNodeId(seeded.planSlug, "t2")}"]`);
      const title = root.locator("[data-node-words]");
      const serve = root.locator("[data-plan-serve] a");
      return {
        root, header: root.locator(".design-row"), title, firstControl: root,
        fields: [
          field("words", "issue", title, "Task t2 of the redesign is one step of the build."),
          field("size", "status", root.locator("[data-plan-no-size]"), "No size"),
          content("needs-label", root.getByText("· needs", { exact: true }), "· needs"),
          content("needs-t3", root.locator("[data-plan-need]"), "Task t3 of the redesign is one…"),
          content("serves-r2", serve, "Requirement 2 of the redesign…"),
        ],
        async exercise() {
          await reachRow(page, root, "Plan step");
          await page.keyboard.press("f");
          await expect(serve).toBeFocused();
          await expect(serve).toHaveAttribute("href", `/issues/${seeded.key}/spec#b-r2`);
          await page.keyboard.press("Escape");
          await expect(root).toBeFocused();
          const third = planChart(page).locator(`[data-plan-bar-row][data-node-id="${blockNodeId(seeded.planSlug, "t3")}"]`);
          await reachRow(page, third, "Plan step serving two statements");
          await expect(third.locator("[data-plan-serve]")).toHaveText(["Requirement 3 of the redesign…", "Every property of the issue…"]);
          await expect(third.locator("[data-plan-need]")).toHaveCount(0);
          await expect(root.locator("[data-plan-bar]")).toHaveCount(1);
          await expect(root).toHaveAttribute("data-plan-start", "1");
          await expect(root.locator("[data-plan-bar]")).toHaveAttribute("aria-hidden", "true");
        },
      };
    },
  },
  {
    key: `${SPEC}::DecisionCell`, baseKeys: [],
    async mount(page, width) {
      const seeded = await decisionSeed();
      await open(page, width, `/issues/${seeded.key}/spec`);
      const body = issuePage(page).locator("[data-spec-body]");
      const root = body.locator(`[data-spec-cell][data-decision-id="${blockNodeId(seeded.specSlug, "header-answer")}"]`);
      const statement = body.locator(`[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, "r7")}"]`);
      await expect(root).toHaveAttribute("data-said", "you");
      const source = root.locator("[data-spec-source]");
      const surface: HeaderSurface = {
        root, headerless: true, title: root.locator("[data-spec-quote]"), firstControl: root.locator("[data-spec-whole]"),
        fields: [
          content("said", root.locator("[data-spec-said]"), "Because you said"),
          content("quote", root.locator("[data-spec-quote]"), `“${ANSWER_FIRST}”`),
          content("question", root.locator("[data-spec-question]"), QUESTION),
          content("author", root.locator("[data-spec-author]"), "alice"),
          content("day", source.locator(".whitespace-nowrap"), seeded.ownDay),
          content("choice", source.getByText("Keep", { exact: true }), "Keep"),
          content("whole-link", root.locator("[data-spec-whole]"), /^whole answer/u),
        ],
      };
      return {
        ...surface,
        async exercise() {
          await expect(root.locator("[data-spec-whole-answer]")).toHaveCount(0);
          await reachRow(page, statement, "Statement beside the reader's answer");
          await page.keyboard.press("w");
          await expect(root).toBeFocused();
          await expect(root.locator("[data-spec-whole-answer]")).toHaveText(ANSWER_WHOLE);
          await readHeaderSurface({ ...surface, fields: [...surface.fields, content("whole-answer", root.locator("[data-spec-whole-answer]"), ANSWER_WHOLE)] }, "Spec focused answer content");
          await expect(root.locator("[data-spec-whole]")).toHaveAttribute("href", `/issues/${seeded.key}/asks/${seeded.own}`);
          await page.keyboard.press("j");
          await expect(root.locator("[data-spec-whole-answer]")).toHaveCount(0);
          await reachRow(page, statement, "Return to statement beside reader's answer");
          await page.keyboard.press("w");
          await expect(root).toBeFocused();
          const other = body.locator(`[data-spec-cell][data-spec-statements~="${blockNodeId(seeded.specSlug, "r8")}"]`);
          await expect(other).toHaveAttribute("data-said", "person");
          await expect(other.locator("[data-spec-said]")).toHaveText("Because a person said");
          await expect(other.locator("[data-spec-author]")).toHaveText("bob");
          await expect(other.locator("[data-spec-quote]")).toHaveText("“Keep the original source.”");
          await readHeaderSurface({
            root: other, headerless: true, title: other.locator("[data-spec-quote]"), firstControl: other.locator("[data-spec-whole]"),
            fields: [
              content("said", other.locator("[data-spec-said]"), "Because a person said"),
              content("quote", other.locator("[data-spec-quote]"), "“Keep the original source.”"),
              content("question", other.locator("[data-spec-question]"), "Who keeps the source fields?"),
              content("author", other.locator("[data-spec-author]"), "bob"),
              content("day", other.locator("[data-spec-source] .whitespace-nowrap"), seeded.personDay),
              content("whole-link", other.locator("[data-spec-whole]"), /^whole answer/u),
            ],
          }, "Spec other-person decision content");
          const agent = body.locator(`[data-spec-cell][data-spec-statements~="${blockNodeId(seeded.specSlug, "r9")}"]`);
          await expect(agent.locator("[data-spec-said]")).toHaveText("Because an agent decided");
          await expect(agent.locator("[data-spec-quote]")).toHaveText("Keep the evidence with every field.");
          await expect(agent.getByRole("link", { name: "the evidence", exact: true })).toHaveAttribute("href", "/people/alice");
          await expect(agent.locator("[data-node-unsure]")).toHaveText("Unsure");
          await expect(agent.locator('[data-node-state="waiting_review"]')).toHaveText("Waiting for review");
          await expect(agent.locator("[data-spec-whole]")).toHaveAttribute("href", seeded.agentPath);
          await readHeaderSurface({
            root: agent, headerless: true, title: agent.locator("[data-spec-quote]"), firstControl: agent.locator("[data-spec-whole]"),
            fields: [
              content("said", agent.locator("[data-spec-said]"), "Because an agent decided"),
              content("quote", agent.locator("[data-spec-quote]"), "Keep the evidence with every field."),
              content("author", agent.locator("[data-spec-author]"), "Planner"),
              content("day", agent.locator("[data-spec-source] .whitespace-nowrap"), seeded.agentDay),
              content("state", agent.locator('[data-node-state="waiting_review"]'), "Waiting for review"),
              content("unsure", agent.locator("[data-node-unsure]"), "Unsure"),
              content("whole-link", agent.locator("[data-spec-whole]"), /^whole decision/u),
            ],
          }, "Spec agent decision content");
          const none = body.locator(`[data-spec-cell][data-spec-statements~="${blockNodeId(seeded.specSlug, "r10")}"]`);
          await expect(none.locator("[data-spec-nothing]")).toBeVisible();
          await expect(none.locator("[data-spec-whole]")).toHaveCount(0);
        },
      };
    },
  },
  {
    key: `${SPEC}::Statement`, baseKeys: [],
    completion: { mode: "mounted", anchor: `${SPEC}::Statement` },
    async mount(page, width) {
      const seeded = await decisionSeed();
      await open(page, width, `/issues/${seeded.key}/spec`);
      const root = issuePage(page).locator(`[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, "r1")}"]`);
      const title = root.locator("[data-node-words]");
      const checks = root.locator("[data-spec-checks]");
      return {
        root, header: root.locator(":scope > .design-row"), title, firstControl: root,
        fields: [
          field("words", "issue", title, requirementText(1)),
          field("mark", "status", root.locator('[data-row-part="status"] svg'), ""),
          field("checks", "actions", checks, "1 check"),
          content("because-quote", root.locator("[data-spec-because-link]"), "“Draw the tree from one read”"),
          content("because-day", root.locator("[data-spec-because] .whitespace-nowrap"), seeded.originalDay),
          content("because-author", root.locator("[data-spec-because] [data-spec-author]"), "Planner"),
        ],
        write: replyWrite(page, seeded.key, root, { kind: "statement", artifact: seeded.specArtifactId, quote: requirementText(1) }),
        async exercise() {
          await reachRow(page, root, "Editable Spec statement");
          await page.keyboard.press("Enter");
          await expect.poll(() => caretInRowBlock(page, "r1")).toBe(true);
          await page.keyboard.press("Escape");
          await expect(root).toBeFocused();
          await expect(title).toHaveText(requirementText(1));
          await page.keyboard.press("f");
          await expect(root.locator("[data-spec-because-link]")).toBeFocused();
          await page.keyboard.press("f");
          await expect(checks).toBeFocused();
          await expect(checks).toHaveAttribute("href", `/issues/${seeded.key}/verification#b-r1`);
          await page.keyboard.press("Escape");
          // The whole-issue seed records no result for r1's one check, so its mark says unknown.
          await expect(root).toHaveAttribute("data-spec-mark", "unknown");
          const unproved = issuePage(page).locator(`[data-spec-statement][data-node-id="${blockNodeId(seeded.specSlug, "r10")}"]`);
          await expect(unproved).toHaveAttribute("data-spec-mark", "no_check");
          await expect(unproved.locator("[data-spec-checks]")).toHaveCount(0);
          await page.keyboard.press("w");
          await expect(issuePage(page).locator('[data-spec-cell][data-said="agent"]').first()).toBeFocused();
        },
      };
    },
  },
  {
    key: `${SPEC}::OtherRow`, baseKeys: [],
    completion: { mode: "mounted", anchor: `${SPEC}::OtherRow` },
    async mount(page, width) {
      const seeded = await seedWholeIssue();
      const comment = await createComment(seeded.key, { body: "Keep the [source record](/people/alice)." });
      await editArtifact(seeded.specArtifactId, { ops: [{ op: "insert", after: "end", markdown: ':::callout{#header-note title="Source note"}\nKeep the source note editable.\n:::' }] });
      await open(page, width, `/issues/${seeded.key}/spec?comment=${comment.id}`);
      const root = issuePage(page).locator(`[data-spec-other][data-node-id="${comment.id}"]`);
      return {
        root, header: root.locator(":scope > .design-row"), title: root.locator("[data-node-words]"), firstControl: root,
        fields: [field("kind", "kind", root.locator('[data-row-part="attribution"] p'), "comment"), field("words", "issue", root.locator("[data-node-words]"), "Keep the source record.")],
        write: replyWrite(page, seeded.key, root, { kind: "comment", id: comment.id }),
        async exercise() {
          await reachRow(page, root, "Addressed Spec comment");
          await page.keyboard.press("f");
          await expect(root.getByRole("link", { name: "source record", exact: true })).toBeFocused();
          await expect(root.getByRole("link", { name: "source record", exact: true })).toHaveAttribute("href", "/people/alice");
          await page.keyboard.press("Escape");
          await page.keyboard.press("Enter");
          await expect(root.locator("[data-row-report]")).toHaveText("This row has no text to put the caret in.");
          await gotoIssue(page, `/issues/${seeded.key}/spec#b-header-note`);
          const note = issuePage(page).locator(`[data-spec-other][data-node-id="${blockNodeId((await getArtifact(seeded.specArtifactId)).slug, "header-note")}"]`);
          await reachRow(page, note, "Addressed editable Spec note");
          await expect(note).toHaveAttribute("data-editable", "");
          await expect(note.locator("[data-node-words]")).toHaveText("Keep the source note editable.");
          await page.keyboard.press("Enter");
          await expect.poll(() => caretInRowBlock(page, "header-note")).toBe(true);
          await page.keyboard.press("Escape");
          await expect(note).toBeFocused();
        },
      };
    },
  },
  {
    key: `${VERIFICATION}::Statement`, baseKeys: [],
    async mount(page, width) {
      const seeded = await linkedSeed(page, width);
      const root = verificationCard(page, seeded.nodes.a);
      const words = root.locator(":scope > div").first().locator("[data-node-words]");
      const more = root.locator("[data-node-more]");
      await root.scrollIntoViewIfNeeded();
      await expect(more).toBeVisible();
      return {
        root, headerless: true, title: words, firstControl: root,
        fields: [content("state", root.locator('span[data-statement-state="not_met"]'), "Not met"), content("words", words, /^stated1 stated2 stated3 /u), content("more", more, /^more/u), ...checkFields(seeded.row, seeded.resultDay).map((item) => ({ ...item, id: `check-${item.id}` }))],
        async exercise() {
          await tabTo(page, more, "Statement whole-text disclosure");
          await page.keyboard.press("Enter");
          await expect(more).toHaveText("less");
          await expect(words).toContainText("stated200");
          expect(await words.evaluate((element) => element.scrollHeight - element.clientHeight), "Opened statement draws all of its words").toBeLessThanOrEqual(1);
          await page.keyboard.press("Enter");
          await expect(more).toHaveText(/^more/u);
          await reachRow(page, root, "Verification statement");
          await page.keyboard.press("ArrowRight");
          await expect(seeded.row).toBeFocused();
          await page.keyboard.press("ArrowLeft");
          await expect(root).toBeFocused();
          await page.keyboard.press("ArrowRight");
          await expect(seeded.row).toBeFocused();
          await page.keyboard.press("Enter");
          await expect(seeded.row).toHaveAttribute("aria-expanded", "false");
          await page.keyboard.press("Enter");
          await expect(seeded.row).toHaveAttribute("aria-expanded", "true");
          const elsewhere = verificationCard(page, seeded.nodes.c).locator("[data-verification-elsewhere]");
          await expect(elsewhere).toHaveText("1 more check elsewhere");
          await expect(verificationCard(page, seeded.nodes.b).locator("[data-verification-check]")).toHaveCount(2);
          for (const [block, state, word] of [["r3", "unknown", "Unknown"], ["r6", "met", "Met"], ["r7", "unknown", "Unknown"]] as const) {
            const variant = verificationCard(page, blockNodeId(seeded.specSlug, block));
            const variantWords = variant.locator(":scope > div").first().locator("[data-node-words]");
            await readHeaderSurface({
              root: variant, headerless: true, title: variantWords, firstControl: variant,
              fields: [
                content("state", variant.locator(`span[data-statement-state="${state}"]`), word),
                content("words", variantWords, `Requirement ${block.slice(1)} of the redesign stands on a row of its own.`),
              ],
            }, `Verification statement ${state} content`);
          }
          await expect(verificationCard(page, blockNodeId(seeded.specSlug, "r7")).locator('[data-gap-kind="no_check"]')).toHaveText("No check serves this statement.");
        },
      };
    },
  },
  {
    key: `${VERIFICATION}::Check`, baseKeys: [],
    async mount(page, width) {
      const seeded = await linkedSeed(page, width);
      return {
        root: seeded.row, headerless: true, title: seeded.row.locator("[data-verification-check-words]"), firstControl: seeded.row,
        fields: checkFields(seeded.row, seeded.resultDay),
        exercise: () => exerciseCheck(page, seeded),
      };
    },
  },
  {
    key: `${VERIFICATION}::LatestResult`, baseKeys: [],
    async mount(page, width) {
      const seeded = await linkedSeed(page, width);
      const root = seeded.result;
      return {
        root, header: root.locator(":scope > .design-row"), title: root.locator("[data-node-words]"), firstControl: root.getByRole("link", { name: "result evidence", exact: true }),
        fields: [
          field("standing", "status", root.getByText("Counts for this check", { exact: true }), "Counts for this check"),
          field("author", "who", root.locator("[data-node-author]"), "Recorder"),
          field("at", "time", root.locator("[data-node-time]"), seeded.resultDay),
          field("observed", "issue", root.locator("[data-node-words]"), OBSERVED),
        ],
        exercise: () => exerciseCheck(page, seeded),
      };
    },
  },
  {
    key: `${VERIFICATION}::OtherRow`, baseKeys: [],
    async mount(page, width) {
      const seeded = await seedWholeIssue();
      const original = await createComment(seeded.key, { body: "Keep this record." });
      await editComment(original.id, { body: "Keep the [edited source](/people/alice)." });
      await open(page, width, `/issues/${seeded.key}/verification?comment=${original.id}`);
      const root = verificationBody(page).locator(`[data-verification-other][data-node-id="${original.id}"]`);
      return {
        root, header: root.locator(":scope > .design-row"), title: root.locator("[data-node-words]"), firstControl: root,
        fields: [
          field("kind", "kind", root.locator('[data-row-part="attribution"] [data-page-chrome]').first(), "comment"),
          field("edited", "time", root.locator('[data-row-part="attribution"] [data-node-edited]'), "· edited"),
          field("words", "issue", root.locator("[data-node-words]"), "Keep the edited source."),
        ],
        async exercise() {
          await reachRow(page, root, "Addressed Verification comment");
          const link = root.getByRole("link", { name: "edited source", exact: true });
          await tabTo(page, link, "Original Verification comment link");
          await expect(link).toHaveAttribute("href", "/people/alice");
          const reply = await createComment(seeded.key, { reply_to: original.id, body: "A reply keeps its parent line." });
          await gotoIssue(page, `/issues/${seeded.key}/verification?comment=${reply.id}`);
          const replyRow = verificationBody(page).locator(`[data-verification-other][data-node-id="${reply.id}"]`);
          await expect(replyRow.locator(`[data-node-parent-line][data-parent-id="${original.id}"]`)).toBeVisible();
          await expect(replyRow.locator("[data-node-words]")).toHaveText("A reply keeps its parent line.");
          await deleteComment(original.id);
          await gotoIssue(page, `/issues/${seeded.key}/verification?comment=${original.id}`);
          await expect(root.locator("[data-node-words]")).toContainText(/deleted/iu);
          await expect(root.getByRole("link", { name: "edited source", exact: true })).toHaveCount(0);
          await expect(root.locator("[data-node-edited]")).toHaveCount(0);
          await reachRow(page, root, "Deleted Verification comment");
          await page.keyboard.press("Home");
          await expect(verificationIssueRow(page)).toBeFocused();
        },
      };
    },
  },
];
