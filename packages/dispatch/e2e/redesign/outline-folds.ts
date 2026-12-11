import { expect, type Locator, type Page } from "@playwright/test";
import { CONTROL_LABELS } from "../../web/src/features/issue-page/page-words";
import { createAsk, createComment } from "../api";
import { HELD_OUTCOMES } from "../fixtures/redesign/held-outcomes";
import { expandedState, settledValue } from "../settled";
import { coldFilterFrames } from "./outline-reads";
import {
  onScreen,
  openView,
  press,
  readOutline,
  recordInput,
  requireCapability,
  root,
  row,
  rows,
  viewPath,
  watchRequests,
  wholeText,
  words,
} from "./page";
import type {
  Scenario,
  ScenarioCase,
  ScenarioFixture,
  ScenarioSource,
  View,
} from "./scenario-types";

function branch(fixture: ScenarioFixture) {
  const parent = fixture.comments[0];
  const child = fixture.comments.find((node) => node.parent === parent?.id);
  if (parent === undefined || child === undefined)
    throw new Error("fold fixture has no parent and reply");
  return { parent, child };
}

async function chooseView(page: Page, source: ScenarioSource, view: View): Promise<void> {
  const name = view[0]?.toUpperCase() + view.slice(1);
  if (source.surface.width === 390) {
    await press(source, page.getByTestId("issue-presets").locator('[data-control="display-menu"]'));
    await press(source, page.getByRole("radio", { name: new RegExp(`^${name}(?: |$)`) }));
  } else {
    await press(source, root(page).getByRole("button", { name: new RegExp(`^${name}(?: |$)`) }));
  }
}

function childrenSection(page: Page): Locator {
  return root(page).getByRole("region", { name: /^Children$/i });
}

export const of01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  for (const view of ["conversation", "graph"] as const) {
    await openView(page, fixture, view);
    for (const node of [
      ...fixture.asks,
      ...fixture.comments,
      ...(view === "graph" ? fixture.statements : []),
    ]) {
      const packet = row(page, node.id);
      await expect(packet).toHaveCount(1);
      await expect(packet).not.toHaveAttribute("aria-expanded", "false");
      await wholeText(words(packet), node.words);
    }
  }
};

export const of02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const { parent, child } = branch(fixture);
  await openView(page, fixture, "conversation");
  await recordInput(page, source);
  const packet = row(page, parent.id);
  await press(source, packet.getByRole("button", { name: /fold|collapse/i }).first());
  await expect(row(page, child.id)).toHaveCount(0);
  await press(source, packet.getByRole("button", { name: /unfold|expand/i }).first());
  await expect(row(page, child.id)).toHaveCount(1);
  await packet.focus();
  for (const [close, open] of [
    ["ArrowLeft", "ArrowRight"],
    ["o", "o"],
  ] as const) {
    await page.keyboard.press(close);
    await expect(row(page, child.id)).toHaveCount(0);
    await page.keyboard.press(open);
    await expect(row(page, child.id)).toHaveCount(1);
  }
};

export const of03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("fold fixture has no long statement");
  const plain = statement.words.replace(/\s+/g, " ").trim();
  const firstSentence = plain.match(/^.*?[.!?](?:\s|$)/)?.[0]?.trim();
  const expected =
    firstSentence && firstSentence.length <= 100
      ? firstSentence
      : plain.slice(0, 101).replace(/\s+\S*$/, "");
  expect(expected.length).toBeLessThanOrEqual(100);
  await openView(page, fixture, "graph");
  await row(page, statement.id).focus();
  await page.keyboard.press("ArrowLeft");
  const summary = row(page, statement.id).locator("[data-node-content] > p").first();
  await expect(summary).toBeVisible();
  const shown = await summary.evaluate((element) => {
    const copy = element.cloneNode(true) as HTMLElement;
    for (const trail of copy.querySelectorAll("[data-node-trail], [data-node-count]"))
      trail.remove();
    return (copy.textContent ?? "").replace(/\s+/g, " ").trim().replace(/…$/, "");
  });
  expect(shown).toBe(expected);
  const held = fixture.checks
    .filter((check) => check.serves.includes(statement.id))
    .reduce((total, check) => total + 1 + check.results.length, 0);
  expect(held).toBeGreaterThan(0);
  await expect(row(page, statement.id).locator("[data-node-count]")).toContainText(String(held));
};

export const of04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const { parent, child } = branch(fixture);
  await openView(page, fixture, "conversation");
  await row(page, parent.id).focus();
  await page.keyboard.press("ArrowLeft");
  await expect(row(page, child.id)).toHaveCount(0);
  await page.keyboard.press("z");
  await expect(row(page, child.id)).toHaveCount(1);
  await page.keyboard.press("ArrowLeft");
  await page.reload();
  await expect(row(page, child.id)).toHaveCount(1);
  await expect(rows(page).and(page.locator('[aria-expanded="false"]'))).toHaveCount(0);
};

export const of05: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const other = fixture.asks.find((ask) => ask.answer === undefined);
  if (other === undefined) throw new Error("focus fixture has no open question");
  await source.request("PUT", `/api/v1/asks/${other.id}/asked-of`, { asked_of: "bob" });
  const first = await createAsk(fixture.key, {
    question: "Amber first question for the reader?",
    urgency: "med",
  });
  const next = await createAsk(fixture.key, {
    question: "Birch next question for the reader?",
    urgency: "med",
  });
  for (const ask of [first, next]) {
    await source.request("PUT", `/api/v1/asks/${ask.id}/asked-of`, { asked_of: "alice" });
  }
  const read = await source.request<{ id: string; asked_of: string | null }[]>(
    "GET",
    `/api/v1/issues/${fixture.key}/asks`
  );
  expect(read.find((ask) => ask.id === other.id)?.asked_of).toBe("bob");
  await openView(page, fixture, "conversation");
  await expect(row(page, first.id)).toBeFocused();
  await page.keyboard.press("q");
  await onScreen(page, row(page, next.id));
};

export const of06: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const { parent, child } = branch(fixture);
  await openView(page, fixture, "conversation");
  await row(page, parent.id).focus();
  await page.keyboard.press("ArrowDown");
  await expect(row(page, child.id)).toBeFocused();
  await page.getByTestId("issue-header").click({ position: { x: 4, y: 4 } });
  const before = await page.evaluate(() => document.activeElement?.getAttribute("data-node-id"));
  await page.keyboard.press("ArrowDown");
  expect(await page.evaluate(() => document.activeElement?.getAttribute("data-node-id"))).toBe(
    before
  );
  await openView(page, fixture, "decisions");
  await page.getByTestId("issue-header").click({ position: { x: 4, y: 4 } });
  for (const decision of fixture.decisions) {
    const target = row(page, decision.id);
    await expect(target.getByRole("button", { name: "Keep", exact: true })).toBeVisible();
    await expect(target.getByRole("button", { name: "Change", exact: true })).toBeVisible();
    await expect(target.locator("[data-node-author]")).not.toBeEmpty();
    await expect(target.locator("[data-node-state]")).not.toBeEmpty();
  }
};

export const of07: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "graph");
  const target = row(page, fixture.checks[0]?.id ?? "").first();
  const link = target.getByRole("link").first();
  await expect(link).toHaveAttribute("href", /.+/);
  await link.focus();
  const href = await link.getAttribute("href");
  await source.request("POST", `/api/v1/issues/${fixture.key}/comments`, {
    body: "Cedar triggers a real outline re-read.",
  });
  await expect(root(page)).toContainText("Cedar triggers a real outline re-read.");
  await expect(
    row(page, fixture.checks[0]?.id ?? "")
      .first()
      .getByRole("link")
      .first()
  ).toBeFocused();
  await expect(link).toHaveAttribute("href", href ?? "");
};

export const of08: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const reference = `dispatch://${fixture.key}/spec#b-r-one`;
  const comment = await createComment(fixture.key, { body: `Dune points to ${reference}.` });
  await openView(page, fixture, "graph");
  const link = row(page, comment.id)
    .getByRole("link")
    .filter({ hasText: /Amber|statement|dispatch:/i })
    .first();
  await expect(link).toHaveAttribute("href", /.+/);
  await press(source, link);
  await onScreen(page, row(page, fixture.statements[0]?.id ?? ""));
};

export const of09: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const long = "longword".repeat(70);
  const comment = await createComment(fixture.key, {
    body: `${long}\n\nhttps://example.com/${long}`,
  });
  await page.setViewportSize({ width: 390, height: 844 });
  await openView(page, fixture, "conversation");
  await wholeText(words(row(page, comment.id)), `${long} https://example.com/${long}`);
  const layout = await settledValue("long words stop at the row edge", () =>
    page.evaluate(() => ({
      page: document.documentElement.scrollWidth,
      viewport: innerWidth,
      overflowing: [...document.querySelectorAll("[data-node-words]")].filter(
        (element) => element.scrollWidth > element.clientWidth + 1
      ).length,
    }))
  );
  expect(layout.viewport).toBe(390);
  expect(layout.page).toBeLessThanOrEqual(390);
  expect(layout.overflowing).toBe(0);
};

export const of10: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "decisions");
  const target = row(page, fixture.decisions[0]?.id ?? "");
  const informs = target.locator("[data-decision-informs]");
  await expect(informs).toContainText(/informs/i);
  await expect(informs.getByRole("link")).not.toHaveCount(0);
  await press(source, informs.getByRole("link").first());
  await expect(row(page, fixture.statements[0]?.id ?? "")).toBeInViewport();
};

export const of11: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "conversation");
  const controls = root(page).locator("[data-filter-row] [data-view]");
  const expected = ["conversation", "spec", "verification", "decisions", "documents", "graph"];
  if (source.capabilities[1]?.readyCases.includes("OR-09")) expected.splice(3, 0, "plan");
  await expect(controls).toHaveCount(expected.length);
  // All expected controls have rendered; snapshot their identifiers to verify the built order.
  const built = await controls.evaluateAll((nodes) =>
    nodes.map((node) => node.getAttribute("data-view"))
  );
  expect(built).toEqual(expected);
  expect(new Set(built).size).toBe(built.length);
  await expect(controls.last().locator("[data-filter-count]")).toHaveCount(0);
  for (const view of built) {
    await expect(controls.and(page.locator(`[data-view=${JSON.stringify(view)}]`))).toHaveAttribute(
      "href",
      new RegExp(`/issues/${fixture.key}/${view}`)
    );
  }
};

export const of12: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "conversation");
  await chooseView(page, source, "spec");
  await expect(page).toHaveURL(/\/spec(?:[?#]|$)/);
  if (source.surface.width === 390) {
    await press(source, page.getByTestId("issue-presets").locator('[data-control="display-menu"]'));
    await expect(page.getByRole("radio", { checked: true })).toHaveCount(1);
    await expect(page.getByRole("radio", { checked: true })).toHaveText(/^Spec/);
    await page.keyboard.press("Escape");
  } else {
    const active = page.getByTestId("issue-presets").locator('[aria-pressed="true"]');
    await expect(active).toHaveCount(1);
    await expect(active).toContainText("Spec");
  }
  await chooseView(page, source, "spec");
  await expect(page).toHaveURL(/\/conversation(?:[?#]|$)/);
  await chooseView(page, source, "verification");
  await chooseView(page, source, "conversation");
  await expect(page).toHaveURL(/\/conversation(?:[?#]|$)/);
};

export const of13: Scenario = async (page, source) => {
  const fixture = await source.load("outline");
  for (const view of [
    "conversation",
    "spec",
    "verification",
    "decisions",
    "graph",
    "documents",
  ] as const) {
    await openView(page, fixture, view);
    if (view === "documents") {
      await expect(page.getByTestId("issue-contents")).toHaveCount(0);
      await expect(root(page).getByRole("button", { name: "Outline", exact: true })).toHaveCount(0);
      continue;
    }
    if (source.surface.width === 390) {
      await expect(root(page).getByRole("button", { name: "Outline", exact: true })).toBeVisible();
    } else await expect(page.getByTestId("issue-contents")).toBeVisible();
    const memo = page.locator("[data-memo-surface]");
    await expect(memo).toHaveCount(1);
    for (const sentence of [
      "Amber memo sentence.",
      "Birch memo sentence.",
      "Cedar memo sentence.",
    ]) {
      expect((await memo.innerText()).split(sentence)).toHaveLength(2);
    }
  }
};

export const of14: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("outline");
  await openView(page, fixture, "spec");
  const checkContents = async (cold: Page, view: View) => {
    const reads = watchRequests(
      cold,
      (request, url) =>
        request.method() === "GET" &&
        url.pathname.endsWith("/tree") &&
        url.searchParams.get("view") === "conversation"
    );
    await press(
      { ...source, surface: { width: 390, height: 844, hasTouch: true } },
      root(cold).getByRole("button", { name: "Outline", exact: true })
    );
    const sheet = cold.getByTestId("issue-outline-sheet");
    await expect(sheet).toBeVisible();
    await expect.poll(() => reads.length).toBe(1);
    const membership = await readOutline(source, fixture.key, "conversation");
    for (const node of membership.nodes.filter((node) => node.supertag === "ask")) {
      await expect(sheet.locator(`[data-to=${JSON.stringify(node.id)}]`)).toHaveCount(1);
    }
    await cold.keyboard.press("Escape");
    await press(
      { ...source, surface: { width: 390, height: 844, hasTouch: true } },
      root(cold).getByRole("button", { name: "Outline", exact: true })
    );
    expect(reads).toHaveLength(1);
    await source.record(`contents-membership-${view}`, membership);
  };
  await coldFilterFrames(page, source, fixture, checkContents);
  await source.request("POST", `/api/v1/issues/${fixture.key}/comments`, {
    body: "Elm changes the Contents membership.",
  });
  await coldFilterFrames(page, source, fixture, checkContents);
  for (const view of ["conversation", "graph"] as const) {
    await openView(page, fixture, view);
    const membership = await readOutline(source, fixture.key, view);
    const contents =
      source.surface.width === 390
        ? page.getByTestId("issue-outline-sheet")
        : page.getByTestId("issue-contents");
    if (source.surface.width === 390) {
      await press(source, root(page).getByRole("button", { name: "Outline", exact: true }));
    }
    await expect(contents).toBeVisible();
    for (const node of membership.nodes.filter(
      (node) => node.role !== "context" && ["ask", "requirement"].includes(node.supertag)
    )) {
      await expect(contents.locator(`[data-to=${JSON.stringify(node.id)}]`)).toHaveCount(1);
    }
  }
};

export const of15: Scenario = async (page, source) => {
  const fixture = await source.load("children");
  const children = fixture.children;
  if (children === undefined) throw new Error("children fixture has no independent child list");
  expect(children.direct).toHaveLength(82);
  for (const view of ["conversation", "spec", "verification", "decisions", "graph"] as const) {
    await openView(page, fixture, view);
    const section = childrenSection(page);
    await expect(section).toBeVisible();
    const toggle = section.getByRole("button", { name: /children/i }).first();
    if ((await expandedState("children section", toggle)) === "shut") {
      await press(source, toggle);
    }
    for (let shown = 20; ; shown = Math.min(shown + 20, 82)) {
      await expect(section.locator("[data-child-row]")).toHaveCount(shown);
      for (const child of children.direct.slice(0, shown)) {
        const packet = section.locator(`[data-child-row=${JSON.stringify(child.key)}]`);
        await expect(packet).toContainText(child.title);
        await expect(packet.locator("[data-child-status]")).not.toBeEmpty();
        await expect(packet.locator("[data-child-holder]")).toHaveText(/.+/);
        await expect(packet.locator("[data-child-blockers]")).toHaveCount(1);
      }
      if (shown === 82) break;
      await press(
        source,
        section.getByRole("button", {
          name: new RegExp(
            `(?:${Math.min(20, 82 - shown)} more|next 20).*${82 - shown}.*(?:remain|left)`,
            "i"
          ),
        })
      );
    }
  }
};

export const of16: Scenario = async (page, source) => {
  const fixture = await source.load("children");
  const progress = fixture.children?.progress;
  if (progress === undefined) throw new Error("child progress fixture is absent");
  await source.record("D8", HELD_OUTCOMES.D8);
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
    await page.goto(viewPath(fixture.key, "conversation"));
    await page.evaluate(() => localStorage.clear());
    await page.reload();
    const section = childrenSection(page);
    const toggle = section.getByRole("button", { name: /children/i }).first();
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(section.locator("[data-child-row]")).toHaveCount(0);
    // Folded, the head keeps the header's own child-progress component (R17.24-25): the
    // children's count with its bar, and the whole tree's count, each drawn with its label and
    // named, for a reader who hears it, by its whole sentence.
    const direct = section.getByTestId("issue-progress-children");
    const subtree = section.getByTestId("issue-progress-subtree");
    await expect(direct).toBeVisible();
    await expect(direct).toHaveText(
      `${CONTROL_LABELS.children} ${progress.directDone} ${CONTROL_LABELS.count_of} ${progress.directTotal}`
    );
    await expect(direct).toHaveAccessibleName(
      `${progress.directDone} ${CONTROL_LABELS.count_of} ${progress.directTotal} ${CONTROL_LABELS.children.toLowerCase()} ${CONTROL_LABELS.count_done}`
    );
    await expect(subtree).toBeVisible();
    await expect(subtree).toHaveText(
      `${CONTROL_LABELS.whole_tree} ${progress.subtreeDone} ${CONTROL_LABELS.count_of} ${progress.subtreeTotal}`
    );
    await expect(subtree).toHaveAccessibleName(
      `${progress.subtreeDone} ${CONTROL_LABELS.count_of} ${progress.subtreeTotal} ${CONTROL_LABELS.count_of} ${CONTROL_LABELS.whole_tree.toLowerCase()} ${CONTROL_LABELS.count_done}`
    );
    // 82 children are more than the bar draws one segment each for, so it is one track
    // filled to the share done.
    const bar = direct.locator('[aria-hidden="true"]').locator("span");
    await expect(bar).toHaveCount(2);
    const { track, fill } = await settledValue("folded children progress bar", async () => ({
      track: await bar.first().boundingBox(),
      fill: await bar.last().boundingBox(),
    }));
    if (track === null || fill === null) throw new Error("folded children section draws no bar");
    expect(track.width).toBeGreaterThan(0);
    expect(
      Math.abs(fill.width - (track.width * progress.directDone) / progress.directTotal)
    ).toBeLessThanOrEqual(1);
    await press(source, toggle);
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await page.reload();
    await expect(toggle).toHaveAttribute("aria-expanded", "true");
    await press(source, toggle);
    await page.reload();
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
  }
};

export const of17: Scenario = async (page, source) => {
  const fixture = await source.load("children");
  const other = fixture.children?.otherKey;
  if (other === undefined) throw new Error("child preference fixture has no second issue");
  await openView(page, fixture, "conversation");
  const section = childrenSection(page);
  const toggle = section.getByRole("button", { name: /children/i }).first();
  await expect(toggle).toHaveAttribute("aria-expanded", "false");
  await press(source, toggle);
  await page.goto(viewPath(other, "conversation"));
  await expect(
    childrenSection(page)
      .getByRole("button", { name: /children/i })
      .first()
  ).toHaveAttribute("aria-expanded", "true");
  await openView(page, fixture, "conversation");
  await page.keyboard.press("t");
  await page.keyboard.press("h");
  await onScreen(page, toggle);
  await page.goto(`/issues/${fixture.key}/children?issue_page=new`);
  await onScreen(page, toggle);
};

export const of18: Scenario = async (page, source) => {
  const fixture = await source.load("children");
  const children = fixture.children;
  if (children === undefined) throw new Error("child row fixture is absent");
  await openView(page, fixture, "graph");
  const first = children.direct[0];
  if (first === undefined) throw new Error("child row fixture is empty");
  const target = row(page, first.key);
  await expect(target).toHaveCount(1);
  await expect(target).toContainText(first.key);
  await wholeText(words(target), first.title);
  await expect(target).toContainText(/done/i);
  await expect(target.locator("[data-node-row]")).toHaveCount(0);
};

export const of19: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "graph");
  await source.record("D9", HELD_OUTCOMES.D9);
  for (const forcedColors of ["none", "active"] as const) {
    await page.emulateMedia({ forcedColors });
    const colors: string[] = [];
    for (const node of [fixture.statements[0], fixture.decisions[0], fixture.comments[0]]) {
      if (node === undefined) throw new Error("kind-mark fixture is incomplete");
      const mark = row(page, node.id).locator("[data-node-kind]");
      await expect(mark).toContainText(new RegExp(node.kind.replace("_", " "), "i"));
      await expect(mark.locator("svg, [data-kind-shape]")).toHaveCount(1);
      colors.push(await mark.evaluate((element) => getComputedStyle(element).color));
    }
    expect(new Set(colors).size, "kind never chooses a different colour").toBe(1);
  }
};

export const of20: Scenario = async (page, source) => {
  await requireCapability(page, source, 10);
  const fixture = await source.load("ordinary");
  await source.record("D10", HELD_OUTCOMES.D10);
  const fontRequests = watchRequests(page, (request) => request.resourceType() === "font");
  for (const path of [
    "/",
    "/issues",
    "/answers",
    "/agents",
    "/settings",
    viewPath(fixture.key, "conversation"),
    viewPath(fixture.key, "documents"),
  ]) {
    await page.goto(path);
    await expect(page.getByRole("main")).toBeVisible();
    // Main is visible; this evaluation awaits font readiness before sampling its font families.
    const fonts = await page.evaluate(async () => {
      await document.fonts.ready;
      return {
        body: getComputedStyle(document.body).fontFamily,
        main: getComputedStyle(document.querySelector("main") ?? document.body).fontFamily,
        loaded: document.fonts.check("16px Inter"),
      };
    });
    expect(fonts.loaded).toBe(true);
    expect(fonts.body.split(",")[0]?.replaceAll('"', "")).toBe("Inter");
    expect(fonts.main.split(",")[0]?.replaceAll('"', "")).toBe("Inter");
    await source.record(`app-font-${path}`, fonts);
  }
  expect(fontRequests.length, "actual app migration requests the font").toBeGreaterThan(0);
};

export const of21: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await page.setViewportSize({ width: 899, height: 900 });
  await openView(page, fixture, "graph");
  await source.record("D11", HELD_OUTCOMES.D11);
  const frame = await page.getByTestId("issue-column").boundingBox();
  expect(frame?.width).toBeLessThan(900);
  const packets = rows(page);
  await expect(packets.first()).toBeVisible();
  const measurements = await settledValue("reserved row attribution and status lines", () =>
    packets.evaluateAll((nodes) =>
      nodes.map((node, index) => {
        const text = node.querySelector("[data-node-words]")?.getBoundingClientRect();
        const attribution = node.querySelector("[data-node-attribution]")?.getBoundingClientRect();
        const status = node.querySelector("[data-node-state]")?.getBoundingClientRect();
        const next = nodes[index + 1]?.querySelector("[data-node-words]")?.getBoundingClientRect();
        const context = [...node.querySelectorAll("[data-node-context-line]")].map(
          (element) => element.getBoundingClientRect().bottom
        );
        return {
          id: node.getAttribute("data-node-id"),
          complete: text !== undefined && attribution !== undefined && status !== undefined,
          edge: text && attribution ? Math.abs(text.left - attribution.left) : Infinity,
          bylineGap: text && attribution ? attribution.top - text.bottom : Infinity,
          nextGap: attribution && next ? next.top - attribution.bottom : Infinity,
          statusAfter:
            status && attribution
              ? status.top >= Math.max(attribution.bottom, ...context) - 1
              : false,
          separation: status && next ? next.top - status.bottom : null,
        };
      })
    )
  );
  expect(measurements.length).toBeGreaterThan(2);
  for (const item of measurements) {
    expect(item.complete, `${item.id} reserves attribution and status lines`).toBe(true);
    expect(item.edge).toBeLessThanOrEqual(1);
    expect(item.bylineGap).toBeGreaterThanOrEqual(-1);
    expect(item.bylineGap).toBeLessThan(item.nextGap);
    expect(item.statusAfter).toBe(true);
    if (item.separation !== null) expect(item.separation).toBeGreaterThanOrEqual(16);
  }
  for (const statement of fixture.statements)
    await wholeText(words(row(page, statement.id)), statement.words);
  await source.record("reserved-line-rectangles", measurements);
};

export const of22: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("outline");
  await page.setViewportSize({ width: 390, height: 844 });
  await openView(page, fixture, "conversation");
  await source.record("D12", HELD_OUTCOMES.D12);
  const memo = page.locator("[data-memo-surface]");
  const expected = "Amber memo sentence. Birch memo sentence. Cedar memo sentence.";
  await wholeText(words(memo), expected);
  await expect(memo).toBeVisible();
  const question = fixture.asks.find((ask) => ask.answer === undefined);
  if (question === undefined) throw new Error("memo position fixture has no question");
  await expect(
    childrenSection(page)
      .getByRole("button", { name: /children/i })
      .first()
  ).toHaveAttribute("aria-expanded", "false");
  const memoWeight = await words(memo).evaluate((element) =>
    Number(getComputedStyle(element).fontWeight)
  );
  const questionWeight = await words(row(page, question.id)).evaluate((element) =>
    Number(getComputedStyle(element).fontWeight)
  );
  expect(memoWeight, "the memo uses the lighter body treatment").toBeLessThanOrEqual(
    questionWeight
  );
  const position = await words(row(page, question.id)).boundingBox();
  expect(position).not.toBeNull();
  await source.record("phone-visible-memo-first-question", {
    position,
    viewport: page.viewportSize(),
  });
  await press(source, root(page).getByRole("button", { name: "Outline", exact: true }));
  await expect(page.getByTestId("issue-outline-sheet").locator("[data-memo-surface]")).toHaveCount(
    0
  );
  await page.keyboard.press("Escape");
  await wholeText(words(memo), expected);
  await coldFilterFrames(page, source, fixture, async (cold, view, answer) => {
    const marked = answer.nodes.filter((node) => node.memo);
    expect(marked).toHaveLength(1);
    const surface = cold.locator("[data-memo-surface]");
    await expect(surface).toHaveCount(1);
    await expect(surface).toHaveAttribute("data-memo-node-id", marked[0]?.id ?? "");
    await wholeText(words(surface), expected);
    await expect(surface).toBeVisible();
    await source.record(`phone-memo-${view}`, {
      id: marked[0]?.id,
      text: await surface.innerText(),
    });
  });
};

export const outlineFoldCases: readonly ScenarioCase[] = [
  { id: "OF-01", run: of01, base: "fails on automatic folds and clipped text" },
  {
    id: "OF-02",
    run: of02,
    base: "fails at 33c09deb: Fold kept child visible on chromium; Unfold timed out on iphone",
  },
  { id: "OF-03", run: of03, base: "fails on the 100-character folded summary" },
  { id: "OF-04", run: of04, base: "passes as retained load-local reader folds" },
  { id: "OF-05", run: of05, base: "passes as retained reader-waiting question focus" },
  { id: "OF-06", run: of06, base: "fails on unfocused facts and decision actions" },
  { id: "OF-07", run: of07, base: "passes as retained focus across a re-read" },
  { id: "OF-08", run: of08, base: "passes as retained store-address links" },
  { id: "OF-09", run: of09, base: "passes as retained long-word wrapping" },
  { id: "OF-10", run: of10, base: "passes as retained informs links" },
  { id: "OF-11", run: of11, base: "fails on built-view order with Graph last" },
  { id: "OF-12", run: of12, base: "passes as retained mutually exclusive view controls" },
  { id: "OF-13", run: of13, base: "fails on Contents and the once-per-view memo" },
  { id: "OF-14", run: of14, base: "pending capability row 1" },
  { id: "OF-15", run: of15, base: "fails on the separate paged children section" },
  { id: "OF-16", run: of16, base: "fails on D8 folded opening at every width" },
  { id: "OF-17", run: of17, base: "fails on cross-issue children preference and focus" },
  { id: "OF-18", run: of18, base: "passes as retained one-row child identity" },
  { id: "OF-19", run: of19, base: "fails on D9 neutral word-and-shape kind marks" },
  { id: "OF-20", run: of20, base: "pending capability row 10" },
  { id: "OF-21", run: of21, base: "fails on D11 reserved attribution and status lines" },
  { id: "OF-22", run: of22, base: "pending capability row 1" },
];
