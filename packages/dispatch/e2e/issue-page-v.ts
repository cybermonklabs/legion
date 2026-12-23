import { expect, type Locator, type Page, type Route } from "@playwright/test";

import { CONTROL_LABELS, type StatementState } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  getIssueCoverage,
  recordCheckResult,
} from "./api";
import type { WholeIssueSeed } from "./issue-layout-seed";
import { HEAD_SHA, PROJECT, pause, recorderActor } from "./issue-layout-seed-support";
import { requirementBlockId, specBlockRef } from "./issue-layout-seed-text";
import { issuePage } from "./issue-page";
import { longWords } from "./issue-page-g";
import { openPreset } from "./issue-page-i";

const SELECTORS = {
  card: "[data-verification-card]",
  commit: "[data-verification-commit]",
  issuePage: "[data-issue-page]",
} as const;

const NO_CARD = "the Verification view draws no card";

export const asRecorder = { actor: recorderActor, as: "agent" as const };

async function readCards<T extends { readonly cards: number }>(
  page: Page,
  read: (selectors: typeof SELECTORS) => T
): Promise<T> {
  const answer = await page.evaluate(read, SELECTORS);
  expect(answer.cards, NO_CARD).toBeGreaterThan(0);
  return answer;
}

export function verificationCardBoxes(page: Page): Locator {
  return issuePage(page).locator(SELECTORS.card);
}

export function nodeCommands(page: Page): Locator {
  return issuePage(page).locator("[data-node-command]");
}

export function copyCommandControls(page: Page): Locator {
  return issuePage(page).getByRole("button", { exact: true, name: CONTROL_LABELS.copy_command });
}

export function verificationBody(page: Page): Locator {
  return issuePage(page).locator("[data-verification-body]");
}

export function verificationUnreadable(
  page: Page,
  read?: "blocks" | "coverage" | "results"
): Locator {
  return issuePage(page).locator(
    read === undefined
      ? "[data-verification-unreadable]"
      : `[data-verification-unreadable="${read}"]`
  );
}

export function verificationIssueRow(page: Page): Locator {
  return issuePage(page).locator("[data-verification-issue]");
}

export function verificationCard(page: Page, id: string): Locator {
  return issuePage(page).locator(`${SELECTORS.card}[data-node-id="${id}"]`);
}

export function verificationCheck(page: Page, id: string): Locator {
  return issuePage(page).locator(`[data-verification-check][data-node-id="${id}"]`);
}

export function verificationChip(page: Page, chip: "all" | StatementState): Locator {
  return issuePage(page).locator(`[data-verification-chip="${chip}"]`);
}

export interface DrawnCheck {
  readonly earlier: string | null;
  readonly id: string;
  readonly results: number;
  readonly shape: string | null;
  readonly state: string | null;
  readonly word: string | null;
}

export interface DrawnStatement {
  readonly checks: readonly DrawnCheck[];
  readonly gapKinds: readonly string[];
  readonly id: string;
  readonly state: string | null;
  readonly stateWord: string | null;
}

export async function verificationCards(page: Page): Promise<DrawnStatement[]> {
  const read = await readCards(page, ({ card, issuePage: issue }) => {
    const text = (element: Element | null): string =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    const cards = [...document.querySelectorAll(`${issue} ${card}`)];
    return {
      cards: cards.length,
      statements: cards.map((drawn) => ({
        checks: [...drawn.querySelectorAll("[data-verification-check]")].map((check) => ({
          earlier: text(check.querySelector("[data-verification-earlier]")) || null,
          id: check.getAttribute("data-node-id") ?? "",
          results: check.querySelectorAll("[data-verification-result]").length,
          shape:
            check
              .querySelector("span[data-node-state]")
              ?.parentElement?.querySelector("svg[data-glyph]")
              ?.getAttribute("data-glyph") ?? null,
          state: check.getAttribute("data-node-state"),
          word: text(check.querySelector("span[data-node-state]")) || null,
        })),
        gapKinds: [...drawn.querySelectorAll("[data-gap-kind]")].map(
          (gap) => gap.getAttribute("data-gap-kind") ?? ""
        ),
        id: drawn.getAttribute("data-node-id") ?? "",
        state: drawn.getAttribute("data-statement-state"),
        stateWord: text(drawn.querySelector("span[data-statement-state]")) || null,
      })),
    };
  });
  return read.statements;
}

export async function namedCommit(page: Page): Promise<string | null> {
  const read = await readCards(page, ({ card, commit, issuePage: issue }) => {
    const drawn = document.querySelectorAll(`${issue} ${commit}`);
    return {
      cards: document.querySelectorAll(`${issue} ${card}`).length,
      commit:
        drawn.length === 1 ? (drawn[0]?.querySelector("code")?.textContent ?? "").trim() : null,
    };
  });
  return read.commit;
}

export interface Overflowing {
  readonly card: string;
  readonly over: number;
  readonly what: string;
}

export async function boxesPastTheirCard(page: Page): Promise<Overflowing[]> {
  const read = await readCards(page, ({ card, issuePage: issue }) => {
    const describe = (element: Element): string => {
      // This runs in the page over a view the caller has already settled, and only names the
      // element.
      const id = element.closest(card)?.getAttribute("data-node-id") ?? "";
      const own = (element.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
      return `${element.tagName.toLowerCase()}${id === "" ? "" : ` in ${id}`} "${own}"`;
    };
    const cards = [...document.querySelectorAll(`${issue} ${card}`)];
    const found: { card: string; over: number; what: string }[] = [];
    for (const drawn of cards) {
      const bounds = drawn.getBoundingClientRect();
      if (bounds.width === 0) continue;
      for (const element of drawn.querySelectorAll("*")) {
        const rect = element.getBoundingClientRect();
        if (rect.width === 0 && rect.height === 0) continue;
        const over = Math.max(bounds.left - rect.left, rect.right - bounds.right);
        if (over > 1) found.push({ card: describe(drawn), over, what: describe(element) });
      }
    }
    return { cards: cards.length, found };
  });
  return read.found;
}

export interface Overlap {
  readonly first: string;
  readonly second: string;
}

export async function overlappingTexts(page: Page): Promise<Overlap[]> {
  const read = await readCards(page, ({ card, issuePage: issue }) => {
    const cards = [...document.querySelectorAll(`${issue} ${card}`)];
    const lines: { label: string; node: number; rect: DOMRect }[] = [];
    const range = document.createRange();
    let node = 0;
    for (const root of cards) {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
        const words = (text.textContent ?? "").replace(/\s+/g, " ").trim();
        const holder = text.parentElement;
        if (words === "" || holder === null || holder.closest(".sr-only, option") !== null) {
          continue;
        }
        node += 1;
        const label = `${holder.tagName.toLowerCase()} "${words.slice(0, 40)}"`;
        range.selectNodeContents(text);
        for (const rect of range.getClientRects()) {
          if (rect.width > 0 && rect.height > 0) lines.push({ label, node, rect });
        }
      }
    }
    const found: { first: string; second: string }[] = [];
    const said = new Set<string>();
    for (let i = 0; i < lines.length; i += 1) {
      for (let j = i + 1; j < lines.length; j += 1) {
        const a = lines[i];
        const b = lines[j];
        if (a === undefined || b === undefined || a.node === b.node) continue;
        const apart =
          a.rect.right <= b.rect.left + 0.5 ||
          b.rect.right <= a.rect.left + 0.5 ||
          a.rect.bottom <= b.rect.top + 0.5 ||
          b.rect.bottom <= a.rect.top + 0.5;
        const pair = `${a.node}:${b.node}`;
        if (apart || said.has(pair)) continue;
        said.add(pair);
        found.push({ first: a.label, second: b.label });
      }
    }
    return { cards: cards.length, found };
  });
  return read.found;
}

export interface VerificationFrame {
  readonly body: {
    readonly bottom: number;
    readonly parent: number;
    readonly top: number;
    readonly width: number;
  };
  readonly columns: { readonly heads: readonly number[]; readonly table: number };
  readonly firstCard: {
    readonly borderLeft: string;
    readonly gap: number | null;
    readonly radius: string;
  };
  readonly page: { readonly scroll: number; readonly viewport: number };
}

export async function verificationFrame(page: Page): Promise<VerificationFrame> {
  const read = await readCards(page, ({ card, issuePage: issue }) => {
    const width = (element: Element | null | undefined): number =>
      element == null ? 0 : element.getBoundingClientRect().width;
    const body = document.querySelector(`${issue} [data-verification-body]`);
    const margins = body === null ? null : getComputedStyle(body);
    const cards = [...document.querySelectorAll(`${issue} ${card}`)];
    const [first, second] = cards;
    const edge = first === undefined ? null : getComputedStyle(first);
    const heads = [
      ...(document.querySelector(`${issue} [data-verification-head]`)?.querySelectorAll("span") ??
        []),
    ].filter((cell) => cell.children.length === 0);
    return {
      cards: cards.length,
      frame: {
        body: {
          bottom: Number.parseFloat(margins?.marginBottom ?? ""),
          parent: width(body?.parentElement),
          top: Number.parseFloat(margins?.marginTop ?? ""),
          width: width(body),
        },
        columns: {
          heads: heads.map((cell) => width(cell)),
          table: width(document.querySelector(`${issue} [data-verification-table]`)),
        },
        firstCard: {
          borderLeft: edge?.borderLeftWidth ?? "",
          gap:
            first === undefined || second === undefined
              ? null
              : second.getBoundingClientRect().top - first.getBoundingClientRect().bottom,
          radius: edge?.borderTopLeftRadius ?? "",
        },
        page: { scroll: document.documentElement.scrollWidth, viewport: window.innerWidth },
      },
    };
  });
  return read.frame;
}

export async function checkLegendCounts(page: Page): Promise<Record<string, number>> {
  const read = await readCards(page, ({ card, issuePage: issue }) => ({
    cards: document.querySelectorAll(`${issue} ${card}`).length,
    counts: [...document.querySelectorAll(`${issue} [data-check-legend-state]`)].map(
      (item): [string, number] => {
        const count = item.querySelector(":scope > span")?.textContent;
        return [
          item.getAttribute("data-check-legend-state") ?? "",
          count == null ? Number.NaN : Number(count.replace(/\D/g, "")),
        ];
      }
    ),
  }));
  return Object.fromEntries(read.counts);
}

export async function glyphsWithNoBox(
  page: Page
): Promise<{ readonly drawn: number; readonly empty: readonly string[] }> {
  const read = await readCards(page, ({ card, issuePage: issue }) => {
    const glyphs = [
      ...document.querySelectorAll(`${issue} [data-verification-body] svg[data-glyph]`),
    ];
    return {
      cards: document.querySelectorAll(`${issue} ${card}`).length,
      drawn: glyphs.length,
      empty: glyphs
        .filter((glyph) => {
          const box = glyph.getBoundingClientRect();
          return box.width <= 0 || box.height <= 0;
        })
        .map((glyph) => glyph.getAttribute("data-glyph") ?? ""),
    };
  });
  return { drawn: read.drawn, empty: read.empty };
}

export interface MarkPaint {
  readonly forced: boolean;
  readonly read: number;
  readonly unseen: readonly string[];
}

export async function paintedMarks(page: Page): Promise<MarkPaint> {
  const read = await readCards(page, ({ card, issuePage: issue }) => {
    const cards = [...document.querySelectorAll(`${issue} ${card}`)];
    const marks = cards.flatMap((drawn) => [
      ...drawn.querySelectorAll(
        "span[data-node-state], span[data-statement-state], svg[data-glyph]"
      ),
    ]);
    const unseen: string[] = [];
    for (const mark of marks) {
      // This runs in the page over a view the caller has already settled, and only names each mark.
      const glyph = mark.getAttribute("data-glyph");
      const id = mark.closest(card)?.getAttribute("data-node-id") ?? "";
      const what =
        glyph === null
          ? `the word "${(mark.textContent ?? "").trim()}" in ${id}`
          : `the shape ${glyph} in ${id}`;
      const style = getComputedStyle(mark);
      const paint =
        glyph === null || /^currentcolor$/iu.test(style.stroke) ? style.color : style.stroke;
      let ground = "";
      for (let under = mark.parentElement; under !== null && ground === ""; ) {
        const fill = getComputedStyle(under).backgroundColor;
        if (fill !== "transparent" && !/^rgba\(.*,\s*0\)$/u.test(fill)) ground = fill;
        under = under.parentElement;
      }
      const box = mark.getBoundingClientRect();
      if (!mark.checkVisibility({ opacityProperty: true, visibilityProperty: true })) {
        unseen.push(`${what} is not rendered`);
      }
      if (box.width <= 0 || box.height <= 0) unseen.push(`${what} draws no box`);
      if (paint === ground) unseen.push(`${what} is painted ${paint}, the colour it stands on`);
    }
    return {
      cards: cards.length,
      forced: matchMedia("(forced-colors: active)").matches,
      read: marks.length,
      unseen,
    };
  });
  return { forced: read.forced, read: read.read, unseen: read.unseen };
}

export interface LinkLook {
  readonly color: string;
  readonly line: string;
  readonly underline: string;
  readonly words: string;
}

export function linkLook(link: Locator): Promise<LinkLook> {
  return link.evaluate((element) => {
    const words = element.closest("[data-verification-check-words]") ?? element.parentElement;
    const drawn = getComputedStyle(element);
    return {
      color: drawn.color,
      line: drawn.textDecorationLine,
      underline: drawn.textDecorationColor,
      words: words === null ? "" : getComputedStyle(words).color,
    };
  });
}

export interface ServedReading {
  readonly loose: readonly string[];
  readonly statements: Readonly<
    Record<string, { checks: string[]; elsewhere: number; gaps: number } | null>
  >;
}

export function readServed(page: Page, ids: readonly string[]): Promise<ServedReading> {
  return page.evaluate(
    ({ selectors, statementIds }) => {
      const issue = selectors.issuePage;
      const statements: Record<
        string,
        { checks: string[]; elsewhere: number; gaps: number } | null
      > = {};
      for (const id of statementIds) {
        const card = document.querySelector(`${issue} ${selectors.card}[data-node-id="${id}"]`);
        statements[id] =
          card === null
            ? null
            : {
                checks: [...card.querySelectorAll("[data-verification-check]")].map(
                  (check) => check.getAttribute("data-node-id") ?? ""
                ),
                elsewhere: card.querySelectorAll("[data-verification-elsewhere]").length,
                gaps: card.querySelectorAll("[data-gap-kind]").length,
              };
      }
      const loose = [
        ...document.querySelectorAll(`${issue} [data-verification-check][data-verification-loose]`),
      ].map((check) => check.getAttribute("data-node-id") ?? "");
      return { loose, statements };
    },
    { selectors: SELECTORS, statementIds: ids }
  );
}

export function contradictions(truth: ServedReading, held: ServedReading): string[] {
  const found = held.loose
    .filter((id) => !truth.loose.includes(id))
    .map((id) => `${id} is drawn as a check that serves no statement`);
  for (const [id, drawn] of Object.entries(held.statements)) {
    if (drawn === null) continue;
    const settled = truth.statements[id];
    if (JSON.stringify(drawn) !== JSON.stringify(settled)) {
      found.push(
        `${id} draws ${JSON.stringify(drawn)} where it settles on ${JSON.stringify(settled)}`
      );
    }
  }
  return found;
}

export interface SettledView {
  readonly ids: readonly string[];
  readonly served: readonly { readonly check: string; readonly statement: string }[];
  readonly truth: ServedReading;
}

export async function openSettledView(page: Page, seeded: WholeIssueSeed): Promise<SettledView> {
  const [{ slug: specSlug }, { slug: verificationSlug }] = await Promise.all([
    getArtifact(seeded.specArtifactId),
    getArtifact(seeded.verificationArtifactId),
  ]);
  const served = seeded.checks.all.map((check, at) => ({
    check: blockNodeId(verificationSlug, check),
    statement: blockNodeId(specSlug, requirementBlockId(at + 1)),
  }));
  const ids = served.map((one) => one.statement);
  await openPreset(page, seeded.key, "verification");
  await expect
    .poll(
      async () => {
        const now = await readServed(page, ids);
        return served.every((one) => now.statements[one.statement]?.checks.join() === one.check);
      },
      { message: "the settled view draws a statement without the check that serves it" }
    )
    .toBe(true);
  return { ids, served, truth: await readServed(page, ids) };
}

export interface RefusedBlocksRead {
  lift(): Promise<void>;
  refusals(): number;
  refused(count: number): Promise<void>;
}

interface RefusalWait {
  readonly promise: Promise<void>;
  readonly resolve: () => void;
}

export async function refuseBlocksRead(page: Page, artifactId: string): Promise<RefusedBlocksRead> {
  const blocksRoute = `**/api/v1/artifacts/${artifactId}/blocks`;
  let refusals = 0;
  const waiting = new Map<number, RefusalWait>();
  const refuse = async (route: Route) => {
    await route.fulfill({ json: { code: "INTERNAL", error: "boom" }, status: 500 });
    refusals += 1;
    waiting.get(refusals)?.resolve();
    waiting.delete(refusals);
  };
  await page.route(blocksRoute, refuse);
  return {
    lift: () => page.unroute(blocksRoute, refuse),
    refusals: () => refusals,
    refused: (count) => {
      if (refusals >= count) return Promise.resolve();
      const wait = waiting.get(count) ?? Promise.withResolvers<void>();
      waiting.set(count, wait);
      return wait.promise;
    },
  };
}

const LINKED_BLOCKS = { a: "r-a", b: "r-b", c: "r-c", check: "c-linked" } as const;

const STATEMENT_A_WORDS = longWords("stated", 200);

export const STATEMENT_B_WORDS =
  "The check that serves the first statement serves this one as well.";

const STATEMENT_C_WORDS = "Only a check of the issue under this one serves this statement.";

export const RUNBOOK = "https://example.com/runbook";

export interface LinkedChecksSeed {
  readonly key: string;
  readonly nodes: {
    readonly a: string;
    readonly b: string;
    readonly c: string;
    readonly check: string;
  };
  readonly referenceToB: string;
}

export async function seedLinkedChecks(): Promise<LinkedChecksSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: `${[
      [LINKED_BLOCKS.a, STATEMENT_A_WORDS],
      [LINKED_BLOCKS.b, STATEMENT_B_WORDS],
      [LINKED_BLOCKS.c, STATEMENT_C_WORDS],
    ]
      .map(([block, words]) => `:::requirement{#${block}}\n${words}\n:::`)
      .join("\n\n")}\n`,
    title: "A check's words draw their links in the Verification view",
  });
  const key = issue.key;
  const statement = (block: string) => specBlockRef(key, block);
  const verification = await createIssueArtifact(key, {
    content:
      "How the links are proved.\n\n" +
      `:::check{#${LINKED_BLOCKS.check} serves="${statement(LINKED_BLOCKS.a)} ${statement(LINKED_BLOCKS.b)}"` +
      ' surface="browser" run="bun run e2e -- e2e/issue-page-v.e2e.ts" when="before_merge"}\n' +
      `Read [the runbook](${RUNBOOK}) before the run, and then ${statement(LINKED_BLOCKS.b)}.\n:::\n`,
    name: "verification.md",
  });
  const child = await createIssue({
    force: true,
    parent: key,
    project: PROJECT,
    title: "Serve the last statement from the issue under it",
  });
  await createIssueArtifact(child.key, {
    content:
      "How the child is proved.\n\n" +
      `:::check{#c-below serves="${statement(LINKED_BLOCKS.c)}" surface="browser"` +
      ' run="bun run e2e" when="before_merge"}\n' +
      "The child's own check serves its parent's last statement.\n:::\n",
    name: "verification.md",
  });

  const deadline = Date.now() + 20_000;
  for (;;) {
    const counted = new Map(
      ((await getIssueCoverage(key)).requirements ?? []).map((one) => [one.block_id, one.checks])
    );
    if (
      [LINKED_BLOCKS.a, LINKED_BLOCKS.b, LINKED_BLOCKS.c].every((one) => counted.get(one) === 1)
    ) {
      break;
    }
    if (Date.now() > deadline) {
      throw new Error(
        `${key}'s coverage counts ${JSON.stringify([...counted])}, want one check for each statement`
      );
    }
    await pause(100);
  }
  await recordCheckResult(
    key,
    {
      check: LINKED_BLOCKS.check,
      commit: HEAD_SHA,
      negative_control: "Dropped the check's links and the run failed.",
      observed: "1 passed",
      role: "tester",
      run: "bun run e2e -- e2e/issue-page-v.e2e.ts",
      surface: "browser",
      verdict: "pass",
    },
    asRecorder
  );

  const specSlug = (await getArtifact(issue.primary_artifact_id ?? "")).slug;
  return {
    key,
    nodes: {
      a: blockNodeId(specSlug, LINKED_BLOCKS.a),
      b: blockNodeId(specSlug, LINKED_BLOCKS.b),
      c: blockNodeId(specSlug, LINKED_BLOCKS.c),
      check: blockNodeId(verification.artifact.slug, LINKED_BLOCKS.check),
    },
    referenceToB: statement(LINKED_BLOCKS.b),
  };
}
