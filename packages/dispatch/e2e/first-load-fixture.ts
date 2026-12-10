import { randomUUID } from "node:crypto";
import type { Browser, Page } from "@playwright/test";

import { pinnedItemMarker } from "../web/src/features/issue/pins";
import type { Preset } from "../web/src/features/issue-page/page-words";
import {
  answerAsk,
  createAsk,
  createComment,
  createMessage,
  editArtifact,
  getArtifactText,
  getIssue,
  getIssueEvents,
  getIssueResults,
  putIssueState,
  recordCheckResult,
} from "./api";
import { connectedDot, paste, placeCaret } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { seedWholeIssue, type WholeIssueSeed } from "./issue-layout-seed";
import {
  ARCHITECTURE_GITHUB,
  asPlanner,
  awaitBlockAsk,
  HEAD_SHA,
  recorderActor,
} from "./issue-layout-seed-support";
import { checkText, planTaskText, requirementText } from "./issue-layout-seed-text";
import { marginShell, presetChooser, presetMenuItem, presetToggle } from "./issue-page";
import { settledState } from "./settled";
import { expect } from "./test";
import { asUser } from "./users";

export const VIEWS = [
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
  "dashboard",
  "threads",
] as const;
export const FIRST_LOAD_WORDS = {
  history: "This history-only agent note has no Conversation row.",
  pinnedAsk: "Which pinned question keeps its own words in Details?",
  pinnedMessage: "The targeted history message keeps its root delivery.",
  earlier: "The earlier result body is not part of the first draw.",
  latest: "The newest result remains drawn before earlier results open.",
  refused: "The refused check keeps its words and its earlier results.",
} as const;

export interface FirstLoadSeed extends WholeIssueSeed {
  readonly specSlug: string;
  readonly specDecisionAskId: string;
  readonly verificationSlug: string;
  readonly planSlug: string;
  readonly pinnedAsk: string;
  readonly pinnedMessage: string;
  readonly earlierResult: string;
}

/** The result recorded by both the ordinary and live-editor refused-check fixtures. */
function recordFixtureResult(key: string, check: string, observed: string) {
  return recordCheckResult(
    key,
    {
      check,
      commit: HEAD_SHA,
      failed: 0,
      negative_control: "Removed the earlier result and the row failed.",
      observed,
      role: "tester",
      run: "bun run e2e -- issue-page-first-load",
      surface: "browser",
      verdict: "pass",
    },
    { as: "agent", actor: recorderActor }
  );
}

/** Additive to seedWholeIssue. The canonical inventory deliberately uses seedWholeIssue itself. */
export async function seedFirstLoad(): Promise<FirstLoadSeed> {
  const seed = await seedWholeIssue();
  await editArtifact(
    seed.specArtifactId,
    {
      ops: [
        {
          op: "insert",
          after: "end",
          markdown: `:::ask{#q-first-load urgency="high" shaped="dispatch://${seed.key}/spec#b-r9"}\nWhich addresses must the new page still answer?\n:::\n`,
        },
      ],
    },
    asPlanner
  );
  const specDecisionAskId = await awaitBlockAsk(seed.key, "q-first-load");
  await answerAsk(specDecisionAskId, {
    expected_edited_at: null,
    selected: [],
    text: "All of them.",
  });
  const issue = await getIssue(seed.key);
  const repository = issue.repo ?? "";
  if (repository === "")
    throw new Error("seedWholeIssue supplied no repository for its recorded results");
  await seedFakeGithub({
    ...ARCHITECTURE_GITHUB,
    [repository]: {
      commit_pulls: { [HEAD_SHA]: [11] },
      contents: "read",
      installation_id: 312,
      pull_requests: "read",
      pulls: { "11": { head_sha: HEAD_SHA, state: "open", title: `${seed.key} first-load acts` } },
    },
  });
  const earlier = await recordFixtureResult(seed.key, seed.checks.passed, FIRST_LOAD_WORDS.earlier);
  await recordFixtureResult(seed.key, seed.checks.passed, FIRST_LOAD_WORDS.latest);
  const ask = await createAsk(
    seed.key,
    { question: FIRST_LOAD_WORDS.pinnedAsk, options: [{ label: "Keep" }, { label: "Drop" }] },
    asPlanner
  );
  expect(ask.question).toContain(FIRST_LOAD_WORDS.pinnedAsk);
  await createComment(seed.key, { body: FIRST_LOAD_WORDS.history }, asPlanner);
  const message = await createMessage(
    seed.key,
    {
      body: FIRST_LOAD_WORDS.pinnedMessage,
      target: "session:issue-layout-reviewer",
      delivery: "aside",
    },
    { as: "agent", actor: { kind: "session", id: "legion-daemon:LAY" } }
  );
  await putIssueState(seed.key, {
    seq: 2,
    dismissed: [pinnedItemMarker(`ask:${ask.id}`), pinnedItemMarker(`message:${message.id}`)],
  });
  const artifactSlug = (id: string) => {
    const artifact = issue.artifacts?.find((artifact) => artifact.id === id);
    if (artifact === undefined) throw new Error(`The issue holds no artifact ${id}`);
    return artifact.slug;
  };
  // Fail in the fixture, rather than measuring a button over no earlier results.
  const check = (await getIssueResults(seed.key)).checks?.find(
    (check) => check.block_id === seed.checks.passed
  );
  if ((check?.results?.length ?? 0) !== 3)
    throw new Error("The earlier-results fixture must hold three real results");
  return {
    ...seed,
    specSlug: artifactSlug(seed.specArtifactId),
    specDecisionAskId,
    verificationSlug: artifactSlug(seed.verificationArtifactId),
    planSlug: artifactSlug(seed.planArtifactId),
    pinnedAsk: ask.id,
    pinnedMessage: message.id,
    earlierResult: earlier.result.id,
  };
}

/** Seed the live-editor refusal in a separate context, leaving the measured browser cold.
 * REST edits correctly refuse invalid attributes and cannot seed block.invalid. */
export async function seedRefusedCheck(browser: Browser, seed: FirstLoadSeed): Promise<string> {
  const id = randomUUID();
  await editArtifact(seed.verificationArtifactId, {
    ops: [
      {
        after: "end",
        op: "insert",
        markdown: `\n\n:::check{#${id} surface="browser" run="bun run e2e -- issue-page-first-load" negative_control="Remove the earlier result and the row fails."}\n${FIRST_LOAD_WORDS.refused}\n:::\n`,
      },
    ],
  });
  const earlier = await recordFixtureResult(seed.key, id, FIRST_LOAD_WORDS.earlier);
  await editArtifact(seed.verificationArtifactId, {
    ops: [{ block: id, op: "delete" }],
  });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${seed.key}/artifacts/${seed.verificationSlug}`);
    await expect(connectedDot(page)).toHaveText("connected");
    await placeCaret(page, "after", "How the issue page is proved.");
    await paste(page, {
      html: "",
      text: `\n\n:::check{#${id} ci_check="ci-ok" negative_control="Break it and the run fails."}\n${FIRST_LOAD_WORDS.refused}\n:::\n`,
    });
    await expect
      .poll(async () => (await getArtifactText(seed.verificationArtifactId)).markdown)
      .toContain(FIRST_LOAD_WORDS.refused);
    await expect
      .poll(async () =>
        (await getIssueEvents(seed.key, { limit: 200 })).some(
          (event) =>
            event.type === "block.invalid" &&
            event.payload.block_type === "check" &&
            event.payload.block_id === id
        )
      )
      .toBe(true);
  } finally {
    await context.close();
  }
  const check = (await getIssueResults(seed.key)).checks?.find((check) => check.block_id === id);
  expect(check?.text).toContain(FIRST_LOAD_WORDS.refused);
  expect(check?.results?.map((result) => result.id)).toEqual([earlier.result.id]);
  return id;
}

export function viewPath(key: string, view: Preset): string {
  return `/issues/${key}/${view}?issue_page=new`;
}

/** Independent URL construction for literal test expectations. Never imports a query factory. */
export function namesPath(refs: readonly string[]): string {
  const query = new URLSearchParams();
  for (const ref of [...refs].sort()) query.append("ref", ref);
  return `/api/v1/reference-targets?${query}`;
}

/** The issue page's tree's names read of `refs` (`useIssueTree`'s `treeNamesQuery`), for literal
 *  test expectations: `namesPath` under `cited=include`, which answers what the drawn blocks' words
 *  cite in the same request. The client writes its query as `routeUrl` writes `{ cited, ref }`,
 *  the option first and then the references in their sorted order. */
export function treeNamesPath(refs: readonly string[]): string {
  const query = new URLSearchParams({ cited: "include" });
  for (const ref of [...refs].sort()) query.append("ref", ref);
  return `/api/v1/reference-targets?${query}`;
}

/** Assert a real view and its seeded content before any request comparison. Plan is not the
 * Issue tree: its switch and its chart each have an independent assertion. */
export async function expectCanonicalView(
  page: Page,
  seed: WholeIssueSeed,
  view: Preset
): Promise<void> {
  await expect(marginShell(page)).toBeHidden();
  if (view === "plan") {
    const group = page.getByRole("group", { exact: true, name: "Plan" });
    await expect(group).toBeVisible();
    await expect(group.getByRole("button", { exact: true, name: "Chart" })).toBeVisible();
    await expect(group.getByRole("button", { exact: true, name: "Steps" })).toBeVisible();
    await expect(page.locator("[data-plan-chart]")).toContainText(planTaskText(1));
  } else if (view === "decisions") {
    await expect(page.getByRole("region", { exact: true, name: "Decisions" })).toBeVisible();
    await expect(page.locator("[data-decisions-body]")).toContainText(
      "Draw the tree from one read"
    );
  } else if (view === "dashboard") {
    await expect(page.locator("[data-dashboard]")).toBeVisible();
    await expect(page.getByRole("region", { exact: true, name: "Waiting on you" })).toContainText(
      "At which width does the identity block condense?"
    );
  } else if (view === "threads") {
    await expect(page.locator("[data-thread-list]")).toBeVisible();
    await expect(page.locator(`[data-thread-row="${seed.comments.threads[0]}"]`)).toContainText(
      "Thread 1 opens here."
    );
  } else {
    const tree = page.getByRole("tree", { exact: true, name: "Issue tree" });
    await expect(tree).toBeVisible();
    await expect(tree).toContainText(view === "verification" ? checkText(1) : requirementText(2));
  }
}

/** Prepare the menu before arming. Only the actual view choice is the timed input. */
export async function viewControl(page: Page, view: Preset): Promise<string> {
  const state = await settledState("view controls", [
    ["menu", presetChooser(page)],
    ["toggles", presetToggle(page, view)],
  ]);
  if (state === "menu") {
    await presetChooser(page).click();
    await expect(presetMenuItem(page, view)).toBeVisible();
    return `[role="dialog"] input[type="radio"][value="${view}"]`;
  }
  await expect(presetToggle(page, view)).toBeVisible();
  return `[data-testid="issue-presets"] button`;
}

export async function pressView(page: Page, view: Preset): Promise<void> {
  const state = await settledState("prepared view choice", [
    ["radio", presetMenuItem(page, view)],
    ["toggle", presetToggle(page, view)],
  ]);
  if (state === "radio") await presetMenuItem(page, view).click();
  else await presetToggle(page, view).click();
}
