import type { components } from "@legion/contracts/dispatch-api";
import { expect, type Page, type Route } from "@playwright/test";
import { parseDispatchReference, referenceHref } from "../../web/src/features/refs/routes";
import { baseUrl, editArtifact } from "../api";
import { asFixtureAgent } from "../fixtures/redesign/shape";
import { settledState } from "../settled";
import {
  assertUniqueRendererIds,
  decisionReadPattern,
  drawnIds,
  expectSpecColumn,
  holdRequest,
  legacyBaseRenderer,
  nodeRow,
  onScreen,
  openView,
  press,
  readOutline,
  recordInput,
  rendererNodeId,
  requireCapability,
  root,
  row,
  rows,
  specProvenance,
  watchRequests,
  wholeText,
  words,
} from "./page";
import type { Scenario, ScenarioCase, ScenarioFixture, ScenarioSource } from "./scenario-types";

type DecisionEntry = components["schemas"]["DecisionEntry"];
type DecisionsRead = components["schemas"]["IssueDecisions"];

function variants(fixture: ScenarioFixture) {
  if (fixture.decisionNodes === undefined)
    throw new Error("decision fixture has no controlled decision nodes");
  return fixture.decisionNodes;
}

async function waiting(page: Page, source: ScenarioSource) {
  const fixture = await source.load("ordinary");
  const decision = fixture.decisions[0];
  if (decision === undefined) throw new Error("Keep fixture has no agent decision");
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  const entry = read.entries?.find(
    (item) => item.kind === "agent" && item.text.includes(decision.words)
  );
  if (entry?.document === null || entry?.document === undefined) {
    throw new Error("Keep fixture's decision has no real document and block identity");
  }
  expect(entry.waiting_review).toBe(true);
  expect(entry.text_sha256).toMatch(/^[a-f0-9]{64}$/);
  await openView(page, fixture, "decisions");
  await expect(nodeRow(page, decision)).toContainText(decision.words);
  return {
    fixture,
    decision,
    entry,
    path: `/api/v1/artifacts/${entry.document.artifact_id}/blocks/${entry.document.block_id}/keep`,
  };
}

function part(page: Page, id: string) {
  return row(page, id).locator("xpath=ancestor::*[@data-decisions-part][1]");
}

async function readDecision(
  source: ScenarioSource,
  key: string,
  reference: string
): Promise<DecisionEntry> {
  const read = await source.request<DecisionsRead>("GET", `/api/v1/issues/${key}/decisions`);
  const entry = read.entries?.find((item) => item.ref === reference);
  if (entry === undefined) throw new Error(`decisions read lost ${reference}`);
  return entry;
}

export const dn01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  const entries = read.entries?.filter((entry) => entry.node.kind !== "ask") ?? [];
  expect(entries.length).toBeGreaterThan(0);
  await openView(page, fixture, "decisions");
  await recordInput(page, source);
  for (const decision of fixture.decisions) {
    const entry = entries.find((item) => item.text.includes(decision.words));
    expect(entry).toBeDefined();
    const target = nodeRow(page, decision);
    await expect(target).toHaveCount(1);
    await wholeText(words(target), decision.words);
    await expect(target).toContainText(entry?.uncertainty ?? "");
    await expect(target).toContainText(entry?.uncertainty_reason ?? "");
    await expect(target).toContainText(entry?.waiting_review ? "Waiting for review" : "Kept by");
    for (const tie of entry?.shaped ?? []) {
      await expect(target.locator(`[data-to=${JSON.stringify(tie.to.id)}]`)).not.toHaveCount(0);
    }
  }
};

export const dn02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  expect(read.entries?.some((entry) => entry.decided_by !== null)).toBe(true);
  await openView(page, fixture, "decisions");
  for (const decision of fixture.decisions) {
    const entry = read.entries?.find((item) => item.text.includes(decision.words));
    if (entry === undefined) throw new Error("authorship fixture decision is missing from the API");
    const author = nodeRow(page, decision).locator("[data-node-author]");
    if (entry.decided_by === null) await expect(author).toHaveText("Author unknown");
    else {
      await expect(author).not.toContainText("Author unknown");
      await expect(author).toContainText(entry.decided_by.title ?? entry.decided_by.id);
    }
  }
};

export const dn03: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("decision-nodes");
  const controlled = variants(fixture);
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  const counted = (read.entries ?? []).filter((entry) => entry.document?.block_id !== "restated");
  const restatingRow = nodeRow(page, controlled.restating);
  const additionalRow = nodeRow(page, controlled.additional);
  for (const view of ["conversation", "decisions", "spec", "graph"] as const) {
    const answer = await readOutline(source, fixture.key, view, { frame: "1" });
    await openView(page, fixture, view);
    await expect(restatingRow).toHaveCount(0);
    await expect(
      root(page).locator(`[data-to=${JSON.stringify(controlled.restating.id)}]`)
    ).toHaveCount(0);
    if (view === "decisions" || view === "graph") {
      await expect(additionalRow).toHaveCount(1);
    }
    if (view === "decisions") {
      await expect(root(page).locator('[data-filter-count="decisions"]')).toHaveText(
        String(counted.length)
      );
    }
    await source.record(`restating-${view}`, answer);
  }
};

export const dn04: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("decision-nodes");
  const restated = variants(fixture).restating;
  if (!restated.reference) throw new Error("restating fixture has no authored reference");
  const reference = parseDispatchReference(restated.reference);
  const href = reference === undefined ? undefined : referenceHref(reference);
  if (href === undefined) throw new Error("restating fixture reference has no document route");
  const target = new URL(href, baseUrl);
  target.searchParams.set("issue_page", "new");
  await page.goto(target.href);
  await onScreen(page, row(page, restated.ask));
  await expect(row(page, restated.ask)).toContainText(/restates|restated/i);
  await expect(nodeRow(page, restated)).toHaveCount(0);
};

export const dn05: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("decision-nodes");
  const restated = variants(fixture).restating;
  await openView(page, fixture, "conversation");
  const thread = page.locator(`[data-margin-item=${JSON.stringify(restated.comment.id)}]`);
  await expect(thread).toContainText(restated.comment.words);
  await expect(thread).toHaveAttribute("data-anchor-node-id", restated.ask);
  await expect(thread).not.toHaveAttribute("data-anchor-node-id", fixture.key);
};

export const dn06: Scenario = async (page, source) => {
  const fixture = await source.load("decision-nodes");
  const loose = variants(fixture).loose;
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  const entry = read.entries?.find((item) => item.text.includes(loose.words));
  if (entry?.document === undefined || entry.document === null)
    throw new Error("loose decision has no document");
  expect(entry.shaped ?? []).toHaveLength(0);
  await source.request(
    "POST",
    `/api/v1/artifacts/${entry.document.artifact_id}/blocks/${entry.document.block_id}/keep`,
    {
      text_sha256: entry.text_sha256,
    }
  );
  await openView(page, fixture, "decisions");
  const looseRendererId = rendererNodeId(loose);
  const foot = root(page).getByRole("button", { name: /agent decisions/i });
  if (
    (await settledState("unattached agent decision", [
      ["drawn", row(page, looseRendererId)],
      ["folded", foot],
    ])) === "folded"
  ) {
    await press(source, foot);
  }
  await expect(part(page, looseRendererId)).toHaveAttribute("data-decisions-part", "agents");
  const parts = await root(page)
    .locator("[data-decisions-part]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-decisions-part")));
  const order = ["named", "open_questions", "review", "yours", "others", "agents"];
  expect(parts).toEqual(order.filter((name) => parts.includes(name)));
  const other = root(page).locator('[data-decisions-part="others"]');
  await expect(other.locator("[data-node-row]")).toHaveCount(0);
  await expect(
    root(page).getByRole("heading", { name: "Decided by others", exact: true })
  ).toHaveCount(0);
};

export const dn07: Scenario = async (page, source) => {
  const fixture = await source.load("decision-paging");
  expect(variants(fixture).paged).toHaveLength(43);
  await openView(page, fixture, "decisions");
  const section = root(page).locator('[data-decisions-part="review"]');
  await expect(section.locator("[data-node-row]")).toHaveCount(20);
  const before = await drawnIds(page);
  const more = section.getByRole("button", { name: /(?:next 20|20 more).*?(?:remain|left)/i });
  await expect(more).toBeVisible();
  await press(source, more);
  await expect(section.locator("[data-node-row]")).toHaveCount(40);
  const after = await drawnIds(page);
  const first = after.find((id) => id !== null && !before.includes(id));
  if (first === undefined || first === null) throw new Error("decision page added no new entry");
  await onScreen(page, row(page, first));
  expect(new Set(after).size).toBe(after.length);
};

export const dn08: Scenario = async (page, source) => {
  const fixture = await source.load("decision-nodes");
  const statement = fixture.statements[0];
  const person = variants(fixture).person;
  const agent = fixture.decisions[0];
  if (statement === undefined || person === undefined || agent === undefined) {
    throw new Error("person-first Spec fixture needs its statement, person and agent decisions");
  }
  if (
    [statement, person, agent].some((node) => node.id.trim() === "" || node.words.trim() === "") ||
    !statement.reference
  ) {
    throw new Error(
      "person-first Spec fixture needs real identities, words and a statement reference"
    );
  }
  assertUniqueRendererIds([...fixture.statements, ...fixture.decisions, person]);
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  const entry = read.entries?.find((item) => item.node.id === person.id);
  const agentEntry = read.entries?.find((item) => item.node.id === agent.id);
  if (entry?.document === undefined || entry.document === null || agentEntry === undefined) {
    throw new Error("person-first Spec fixture lost a stored shaping decision");
  }
  expect(entry.kind).toBe("agent");
  expect(entry.decided_by?.kind).toBe("person");
  expect(entry.waiting_review).toBe(false);
  expect(entry.replaced).toBe(false);
  expect(entry.text).toContain(person.words);
  expect(agentEntry.kind).toBe("agent");
  expect(agentEntry.decided_by?.kind).toBe("session");
  expect(agentEntry.text).toContain(agent.words);
  const shaped = entry.shaped?.map((tie) => tie.to.ref) ?? [];
  expect(shaped).toContain(statement.reference);
  expect(shaped).not.toContain(undefined);
  expect(agentEntry.shaped?.map((tie) => tie.to.ref)).toContain(statement.reference);
  await openView(page, fixture, "decisions");
  const personRendererId = rendererNodeId(person);
  const target = row(page, personRendererId);
  await expect(target).toHaveCount(1);
  await expect(target).not.toHaveAttribute("data-waiting", "true");
  await expect(target.getByRole("button", { name: /^(Keep|Change)$/ })).toHaveCount(0);
  await expect(target.locator("[data-decision-level], [data-waiting-count]")).toHaveCount(0);
  await expect(target).not.toContainText(/Waiting for review|Kept by|Changed by/);
  await expect(part(page, personRendererId)).toHaveAttribute("data-decisions-part", "yours");
  await openView(page, fixture, "spec");
  const column = await expectSpecColumn(page, statement);
  // The base's cell holds the leading decision; its inline line holds the complete ordered run.
  const because = legacyBaseRenderer
    ? nodeRow(page, statement).locator("[data-spec-because]")
    : column;
  await expect(because, "the statement has one ordered shaping-decision run").toHaveCount(1);
  if (!legacyBaseRenderer) {
    for (const decision of [person, agent]) {
      const packet = specProvenance(page, statement, decision);
      await expect(packet, "the ordered column holds this identified decision once").toHaveCount(1);
      await expect(packet).toContainText(decision.words);
    }
  }
  await expect(because).toContainText(person.words);
  await expect(because).toContainText(agent.words);
  const text = await because.innerText();
  const personAt = text.indexOf(person.words);
  const agentAt = text.indexOf(agent.words);
  expect(
    personAt,
    "the person's decision is present before comparing order"
  ).toBeGreaterThanOrEqual(0);
  expect(agentAt, "the agent's decision is present before comparing order").toBeGreaterThanOrEqual(
    0
  );
  expect(personAt).toBeLessThan(agentAt);
  await source.request("POST", `/api/v1/artifacts/${entry.document.artifact_id}/edits`, {
    ops: [
      {
        op: "retype",
        block: entry.document.block_id,
        type: "decision",
        attributes: { shaped, replaced: true },
      },
    ],
  });
  const stored = await readDecision(source, fixture.key, entry.ref);
  expect(stored.node).toEqual(entry.node);
  expect(stored.document).toEqual(entry.document);
  expect(stored.replaced).toBe(true);
  expect(stored.decided_by).toEqual(entry.decided_by);
  expect(stored.waiting_review).toBe(false);
  expect(stored.text).toContain(person.words);
  expect(stored.shaped?.map((tie) => tie.to.ref).sort()).toEqual([...shaped].sort());
  await openView(page, fixture, "decisions");
  await expect(target).toContainText("Replaced");
  await expect(target).not.toContainText(/Waiting for review|Kept by|Changed by/);
};

export const dn09: Scenario = async (page, source) => {
  const fixture = await source.load("decision-nodes");
  const read = await source.request<DecisionsRead>(
    "GET",
    `/api/v1/issues/${fixture.key}/decisions`
  );
  await openView(page, fixture, "decisions");
  for (const decision of [...fixture.decisions, ...variants(fixture).paged]) {
    const target = nodeRow(page, decision);
    await expect(target.locator("[data-decision-card]")).toHaveCount(1);
    await expect(target.locator("[data-node-author]")).toContainText(
      decision.author ?? "Synthetic writer"
    );
    const entry = read.entries?.find((item) => item.text.includes(decision.words));
    expect(entry?.uncertainty).toMatch(/^(high|medium|low)$/);
    await expect(target.locator("[data-decision-level]")).toHaveText(
      new RegExp(entry?.uncertainty ?? "^missing$", "i")
    );
    await expect(target).toContainText(entry?.uncertainty_reason ?? "^missing$");
  }
  const person = variants(fixture).person;
  const personRow = nodeRow(page, person);
  await expect(personRow.locator("[data-decision-card]")).toHaveCount(0);
  await wholeText(words(personRow), person.words);
  for (const ask of fixture.asks) {
    await expect(row(page, ask.id).locator("[data-ask-body]")).toHaveCount(1);
    await expect(row(page, ask.id)).toContainText(ask.words);
  }
};

export const dn10: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const decision = fixture.decisions[0];
  if (decision === undefined) throw new Error("decision actions fixture has no decision");
  await openView(page, fixture, "decisions");
  const target = nodeRow(page, decision);
  await target.focus();
  const card = target.locator("[data-decision-card]");
  await expect(card).toHaveCount(1);
  await expect(target.getByRole("button", { name: "Lens", exact: true })).toBeVisible();
  await expect(card.getByRole("button", { name: /^(Lens|Keep|Change)$/ })).toHaveCount(0);
};

export const dn11KeepPending: Scenario = async (page, source) => {
  const { fixture, decision, entry, path } = await waiting(page, source);
  const decisionRendererId = rendererNodeId(decision);
  const target = row(page, decisionRendererId);
  const held = await holdRequest(page, `**${path}`, "POST");
  try {
    await press(source, target.getByRole("button", { name: "Keep", exact: true }));
    const sent = await held.arrived;
    expect(sent.postDataJSON()).toEqual({ text_sha256: entry.text_sha256 });
    await expect(part(page, decisionRendererId)).toHaveAttribute("data-decisions-part", "review");
    await expect(target.getByRole("button", { name: /Keeping|Keep.*pending/i })).toBeVisible();
    expect((await readDecision(source, fixture.key, entry.ref)).kept).toBeNull();
    held.release();
    await expect
      .poll(async () => (await readDecision(source, fixture.key, entry.ref)).kept?.kept_by)
      .toBe("alice");
  } finally {
    await held.dispose();
  }
};

export const dn11KeepSuccess: Scenario = async (page, source) => {
  const { fixture, decision, entry, path } = await waiting(page, source);
  const decisionRendererId = rendererNodeId(decision);
  const target = row(page, decisionRendererId);
  const held = await holdRequest(page, `**${path}`, "POST");
  const reread = await holdRequest(page, decisionReadPattern(fixture.key));
  try {
    await press(source, target.getByRole("button", { name: "Keep", exact: true }));
    await held.arrived;
    held.release();
    await expect
      .poll(() => reread.requests.length, {
        message: "a stored Keep dispatches the Decisions re-read",
      })
      .toBe(1);
    await expect(part(page, decisionRendererId)).toHaveAttribute("data-decisions-part", "review");
    reread.release();
    await expect(part(page, decisionRendererId)).toHaveAttribute("data-decisions-part", "yours");
    await expect(target).toContainText(/Kept by.*alice/i);
    const stored = await readDecision(source, fixture.key, entry.ref);
    expect(stored.kept?.kept_by).toBe("alice");
    expect(stored.waiting_review).toBe(false);
  } finally {
    await held.dispose();
    await reread.dispose();
  }
  await page.reload();
  await expect(target).toContainText(/Kept by.*alice/i);
  await expect(part(page, decisionRendererId)).toHaveAttribute("data-decisions-part", "yours");
};

export const dn11KeepNetworkRetry: Scenario = async (page, source) => {
  const { fixture, decision, entry, path } = await waiting(page, source);
  const decisionRendererId = rendererNodeId(decision);
  const target = row(page, decisionRendererId);
  let outage = true;
  const held = await holdRequest(page, `**${path}`, "POST", async (route) => {
    if (outage) await route.abort("failed");
    else await route.continue();
  });
  try {
    await press(source, target.getByRole("button", { name: "Keep", exact: true }));
    const first = await held.arrived;
    held.release();
    const retry = root(page).getByRole("button", { name: "Retry", exact: true }).first();
    await expect(retry).toBeVisible();
    await expect(part(page, decisionRendererId)).toHaveAttribute("data-decisions-part", "review");
    await editArtifact(
      fixture.spec.id,
      {
        ops: [
          {
            op: "replace",
            find: decision.words,
            with: "Zinnia words changed while the old Keep waits for Retry.",
          },
        ],
      },
      asFixtureAgent
    );
    const changed = await readDecision(source, fixture.key, entry.ref);
    expect(changed.text_sha256).not.toBe(entry.text_sha256);
    outage = false;
    const count = held.requests.length;
    const reads = watchRequests(
      page,
      (request, url) =>
        request.method() === "GET" &&
        (/\/(?:decisions|text|blocks)(?:\/|$)/.test(url.pathname) ||
          decisionReadPattern(fixture.key).test(url.href))
    );
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path
    );
    await press(source, retry);
    await expect.poll(() => held.requests.length).toBe(count + 1);
    expect(held.requests.at(-1)?.postDataJSON()).toEqual(first.postDataJSON());
    expect(held.requests.at(-1)?.postDataJSON()).toEqual({ text_sha256: entry.text_sha256 });
    expect(reads, "Retry does not read a replacement digest").toHaveLength(0);
    const response = await answered;
    expect(response.status()).toBe(409);
    expect((await response.json()).code).toBe("DECISION_CHANGED");
    expect((await readDecision(source, fixture.key, entry.ref)).kept).toBeNull();
  } finally {
    await held.dispose();
  }
};

export const dn11: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const decision = fixture.decisions[0];
  if (decision === undefined) throw new Error("missing-digest fixture has no decision");
  const pattern = decisionReadPattern(fixture.key);
  const withoutDigest = async (route: Route) => {
    const response = await route.fetch();
    const answer = (await response.json()) as {
      entries?: { text: string; text_sha256: string }[];
      nodes?: { decision?: { text_sha256: string } }[];
    };
    let changed = 0;
    for (const entry of answer.entries ?? []) {
      if (entry.text.includes(decision.words)) {
        entry.text_sha256 = "";
        changed += 1;
      }
    }
    for (const node of answer.nodes ?? []) {
      if (node.decision !== undefined) {
        node.decision.text_sha256 = "";
        changed += 1;
      }
    }
    expect(changed, "the negative read removes an actual decision's digest").toBeGreaterThan(0);
    await route.fulfill({ response, json: answer });
  };
  const writes = watchRequests(
    page,
    (request, url) => request.method() === "POST" && url.pathname.endsWith("/keep")
  );
  await page.route(pattern, withoutDigest);
  try {
    await openView(page, fixture, "decisions");
    const target = nodeRow(page, decision);
    await expect(target).toHaveCount(1);
    await expect(target.getByRole("button", { name: "Keep", exact: true })).toHaveCount(0);
    await target.focus();
    await page.keyboard.press("k");
    expect(writes).toHaveLength(0);
    await source.record("injected-missing-decision-digest", { decision: decision.id });
  } finally {
    await page.unroute(pattern, withoutDigest);
  }
  await dn11KeepSuccess(page, source);
};

export const dn12KeepChanged: Scenario = async (page, source) => {
  const { fixture, decision, entry, path } = await waiting(page, source);
  const decisionRendererId = rendererNodeId(decision);
  const target = row(page, decisionRendererId);
  const held = await holdRequest(page, `**${path}`, "POST");
  const changed = "Zinnia decision words changed in another session.";
  try {
    await press(source, target.getByRole("button", { name: "Keep", exact: true }));
    const request = await held.arrived;
    expect(request.postDataJSON()).toEqual({ text_sha256: entry.text_sha256 });
    await editArtifact(
      fixture.spec.id,
      {
        ops: [{ op: "replace", find: decision.words, with: changed }],
      },
      asFixtureAgent
    );
    const response = page.waitForResponse((answer) => answer.request() === request);
    held.release();
    const refused = await response;
    expect(refused.status()).toBe(409);
    expect((await refused.json()).code).toBe("DECISION_CHANGED");
    await expect(target).toContainText(/decision changed since you read it/i);
    await expect(part(page, decisionRendererId)).toHaveAttribute("data-decisions-part", "review");
    const next = await readDecision(source, fixture.key, entry.ref);
    expect(next.text).toContain(changed);
    expect(next.kept).toBeNull();
    expect(next.waiting_review).toBe(true);
  } finally {
    await held.dispose();
  }
  await page.reload();
  await expect(target).toContainText(changed);
};

export const dn12: Scenario = dn12KeepChanged;

async function changeDecision(page: Page, source: ScenarioSource, pending: boolean) {
  const fixture = await source.load("ordinary");
  if (fixture.mode === "node") await requireCapability(page, source, 4);
  const decision = fixture.decisions[0];
  if (decision === undefined) throw new Error("Change fixture has no decision");
  await openView(page, fixture, "decisions");
  const decisionRendererId = rendererNodeId(decision);
  const target = row(page, decisionRendererId);
  await press(source, target.getByRole("button", { name: "Change", exact: true }));
  const composer = target.locator("form");
  await expect(composer).toHaveCount(1);
  const quote = composer.getByTestId("decision-quote");
  await expect(quote).toContainText(decision.words);
  const draft = "Alder requests a different synthetic decision.";
  await composer.getByRole("textbox").fill(draft);
  const before = await source.request<{ id: string; body: string }[]>(
    "GET",
    `/api/v1/issues/${fixture.key}/comments`
  );
  const held = await holdRequest(page, `**/api/v*/issues/${fixture.key}/comments`, "POST");
  try {
    await press(source, composer.getByRole("button", { name: /Send(?: change)?/i }));
    const sent = await held.arrived;
    const body = sent.postDataJSON() as { body: string; anchor: Record<string, unknown> };
    expect(body.body).toBe(draft);
    if (fixture.mode === "node") {
      expect(JSON.stringify(body.anchor)).toContain(decision.id);
      expect(body.anchor).not.toHaveProperty("artifact");
    } else {
      expect(body.anchor.artifact).toBe(fixture.spec.id);
      expect(body.anchor.quote).toContain(decision.words);
      expect(body.anchor.occurrence).toEqual(expect.any(Number));
    }
    if (pending) {
      await expect(composer.getByRole("textbox")).toHaveValue(draft);
      await expect(quote).toContainText(decision.words);
      await expect(composer.getByRole("button", { name: /Sending|Send.*pending/i })).toBeVisible();
      await expect(page.locator("[data-margin-item]").filter({ hasText: draft })).toHaveCount(0);
      expect(
        (
          await source.request<{ id: string }[]>("GET", `/api/v1/issues/${fixture.key}/comments`)
        ).map((item) => item.id)
      ).toEqual(before.map((item) => item.id));
    }
    held.release();
    await expect
      .poll(
        async () =>
          (
            await source.request<{ body: string }[]>(
              "GET",
              `/api/v1/issues/${fixture.key}/comments`
            )
          ).filter((comment) => comment.body === draft).length
      )
      .toBe(1);
    if (!pending) {
      const comments = await source.request<{ id: string; body: string; anchor: unknown }[]>(
        "GET",
        `/api/v1/issues/${fixture.key}/comments`
      );
      const created = comments.find((comment) => comment.body === draft);
      if (created === undefined)
        throw new Error("successful Change has no persisted anchored comment");
      expect(created.anchor).not.toBeNull();
      const thread = page.locator(`[data-margin-item=${JSON.stringify(created.id)}]`);
      await expect(composer).toHaveCount(0);
      await onScreen(page, thread);
      await expect(target).not.toContainText(draft);
      await expect(target).toContainText(/Changed by.*alice/i);
      await expect(part(page, decisionRendererId)).toHaveAttribute("data-decisions-part", "yours");
      await page.reload();
      await expect(thread).toContainText(draft);
      await expect(target).not.toContainText(draft);
      await expect(target).toContainText(/Changed by.*alice/i);
      const occurrences = await root(page).evaluate(
        (element, text) => (element.textContent ?? "").split(text).length - 1,
        draft
      );
      expect(occurrences).toBe(1);
    }
  } finally {
    await held.dispose();
  }
}

export const dn13SendPending: Scenario = async (page, source) => {
  await changeDecision(page, source, true);
};
export const dn13SendSuccess: Scenario = async (page, source) => {
  await changeDecision(page, source, false);
};
export const dn13: Scenario = dn13SendSuccess;

export const dn14: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("ordinary");
  const decision = fixture.decisions[0];
  if (decision === undefined) throw new Error("Decisions navigation fixture has no decision");
  const reads = watchRequests(
    page,
    (request, url) =>
      request.method() === "GET" &&
      (url.pathname.endsWith("/decisions") ||
        (url.pathname.endsWith("/tree") && url.searchParams.get("view") === "decisions"))
  );
  for (const view of ["conversation", "spec", "verification", "graph"] as const) {
    await openView(page, fixture, view);
    await expect(rows(page).first()).toBeVisible();
    expect(reads, `${view} sends no separate decisions read`).toHaveLength(0);
  }
  if (source.surface.width === 390) {
    await press(source, root(page).locator('[data-control="display-menu"]'));
    await press(source, page.getByRole("radio", { name: /^Decisions(?: |$)/ }));
  } else await press(source, root(page).getByRole("button", { name: /^Decisions(?: |$)/ }));
  await expect(nodeRow(page, decision)).toHaveCount(1);
  expect(reads).toHaveLength(1);
  expect(new URL(reads[0]?.url() ?? "http://invalid").searchParams.get("view")).toBe("decisions");
};

export const dn15: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const pattern = new RegExp(
    `/api/v[12]/(?:artifacts/${fixture.spec.id}/blocks|issues/${fixture.key}/tree\\?[^#]*view=spec)`
  );
  const held = await holdRequest(page, pattern, "GET", (route) => route.abort("failed"));
  try {
    await openView(page, fixture, "spec");
    await held.arrived;
    held.release();
    await expect(
      root(page).getByText("Could not load the statements.", { exact: true })
    ).toHaveCount(1);
    await expect(root(page).getByText(/could not load.*decisions/i)).toHaveCount(0);
  } finally {
    await held.dispose();
  }
};

export const decisionNodeCases: readonly ScenarioCase[] = [
  {
    id: "DN-01",
    run: dn01,
    base: "fails on canonical decision fields in the shared whole row (row 7 is present)",
  },
  { id: "DN-02", run: dn02, base: "passes as retained decision authorship (row 7 is present)" },
  { id: "DN-03", run: dn03, base: "pending capability row 1" },
  { id: "DN-04", run: dn04, base: "pending capability row 1" },
  { id: "DN-05", run: dn05, base: "pending capability row 1" },
  { id: "DN-06", run: dn06, base: "passes as retained decision grouping and loose-decision foot" },
  { id: "DN-07", run: dn07, base: "passes as retained 20-entry part paging and focus" },
  { id: "DN-08", run: dn08, base: "fails on person-first Spec provenance and replacement wording" },
  { id: "DN-09", run: dn09, base: "fails on whole shared decision and question cards" },
  { id: "DN-10", run: dn10, base: "fails on row actions outside the decision card" },
  {
    id: "DN-11",
    run: dn11,
    base: "fails on success re-read, Kept by and selected part; Keep route exists",
  },
  {
    id: "DN-11",
    state: "decision/keep-pending",
    run: dn11KeepPending,
    base: "fails on the redesigned pending control; Keep route exists",
  },
  {
    id: "DN-11",
    state: "decision/keep-success",
    run: dn11KeepSuccess,
    base: "fails on success re-read, Kept by and selected part",
  },
  {
    id: "DN-11",
    state: "decision/keep-network-retry",
    run: dn11KeepNetworkRetry,
    base: "passes as retained same-digest network Retry",
  },
  { id: "DN-12", run: dn12, base: "passes as retained real DECISION_CHANGED refusal" },
  {
    id: "DN-12",
    state: "decision/keep-changed",
    run: dn12KeepChanged,
    base: "passes as retained real DECISION_CHANGED refusal",
  },
  {
    id: "DN-13",
    run: dn13,
    base: "fails on document Change margin focus and words once; node sources pending row 4",
  },
  {
    id: "DN-13",
    state: "composer/send-pending",
    run: dn13SendPending,
    base: "fails on document draft and quote while held; node sources pending row 4",
  },
  {
    id: "DN-13",
    state: "composer/send-success",
    run: dn13SendSuccess,
    base: "fails on document Change margin focus and words once; node sources pending row 4",
  },
  { id: "DN-14", run: dn14, base: "pending capability row 1" },
  { id: "DN-15", run: dn15, base: "fails on one Spec failed-read line without a decisions line" },
];
