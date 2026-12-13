import { expect, type Frame, type Page, type Request, type Response } from "@playwright/test";
import { primarySpec, roleDocument } from "../../web/src/api/issue-cache";
import type { IssueCoverage, IssueDetails } from "../../web/src/api/types";
import {
  decodeOutlineResponse,
  type OutlineView,
} from "../../web/src/features/issue-page/outline/outline-source";
import { EMPTY_STATE_LINES } from "../../web/src/features/issue-page/page-words";
import {
  legacyBaseRenderer,
  nodeRow,
  openView,
  rendererNodeId,
  root,
  viewPath,
  words,
} from "./page";
import { requirePlanView } from "./plan";
import {
  type ExpectedNode,
  PendingCapability,
  type ScenarioFixture,
  type ScenarioSource,
} from "./scenario-types";

type BrowserRead = (path: string, query?: string) => Promise<unknown>;
interface ReadReceipt {
  path: string;
  query: string;
  status: number;
  bodyFinished: boolean;
  body?: unknown;
}

function expectRecords(
  body: unknown,
  path: string,
  shape: Record<string, unknown>
): asserts body is unknown[] {
  expect(Array.isArray(body), `${path} answers its unpaged array`).toBe(true);
  if (!Array.isArray(body)) throw new Error(`${path} did not answer an array`);
  for (const item of body) {
    expect(item, `${path} record has its production shape`).toMatchObject(shape);
  }
}

/** The frozen slots share these queries. Document UUIDs come from the browser's issue answer,
 * not a filename, a slug, an independent fixture request or a second subscription.
 * Where coverage is read, returns its validated requirements for the host witness. */
async function readFrozenHost(
  fixture: ScenarioFixture,
  host: OutlineView,
  read: BrowserRead
): Promise<IssueCoverage["requirements"] | undefined> {
  const issuePath = `/api/v1/issues/${encodeURIComponent(fixture.key)}`;
  const body = await read(issuePath);
  expect(body).toMatchObject({ key: fixture.key, artifacts: expect.any(Array) });
  const issue = body as IssueDetails;
  const spec = primarySpec(issue);
  const verification = roleDocument(issue, "verification");
  const plan = roleDocument(issue, "plan");
  for (const [role, document] of [
    ["plan", plan],
    ["verification", verification],
  ] as const) {
    const id: unknown = issue[`${role}_artifact_id`];
    expect(
      id === undefined || typeof id === "string",
      `${role} role has a document UUID or no role`
    ).toBe(true);
    if (typeof id === "string" && id !== "") {
      expect(document?.id, `${role} role resolves to an actual issue document`).toBe(id);
    }
  }
  expect(spec?.id, "the browser's primary Spec is the fixture's actual document").toBe(
    fixture.spec.id
  );
  if (spec === undefined) throw new Error("host readiness has no actual primary Spec");

  const coverage = async (): Promise<IssueCoverage["requirements"]> => {
    const answer = await read(`${issuePath}/coverage`);
    expect(answer).toMatchObject({
      issue: fixture.key,
      spec_artifact_id: spec.id,
      requirements: expect.any(Array),
    });
    for (const statement of fixture.statements) {
      expect(answer).toMatchObject({
        requirements: expect.arrayContaining([
          expect.objectContaining({
            block_id: statement.block,
            ref: statement.reference,
            text: expect.any(String),
          }),
        ]),
      });
    }
    return (answer as IssueCoverage).requirements;
  };
  const results = async (): Promise<void> => {
    if (verification === undefined) {
      throw new Error("host readiness has no actual Verification document");
    }
    const answer = await read(`${issuePath}/results`);
    expect(answer).toMatchObject({
      issue: fixture.key,
      verification_artifact_id: verification.id,
      checks: expect.any(Array),
    });
    for (const check of fixture.checks) {
      expect(check.artifactId, "fixture check belongs to the browser's Verification document").toBe(
        verification.id
      );
      expect(answer).toMatchObject({
        checks: expect.arrayContaining([
          expect.objectContaining({
            artifact_id: verification.id,
            block_id: check.block,
            text: check.words,
          }),
        ]),
      });
    }
  };
  const decisions = async (): Promise<void> => {
    const path = `${issuePath}/decisions`;
    const answer = await read(path);
    if (typeof answer !== "object" || answer === null || Array.isArray(answer)) {
      throw new Error(`${path} did not answer its decisions object`);
    }
    // The pinned client accepts the preceding release without entries (withEntries).
    for (const name of ["decisions", "open_questions"]) {
      const value: unknown = Reflect.get(answer, name);
      expect(value === null || Array.isArray(value), `${path}.${name} is an array or null`).toBe(
        true
      );
    }
    const entries: unknown = Reflect.get(answer, "entries");
    expect(
      entries === undefined || entries === null || Array.isArray(entries),
      `${path}.entries has the client's accepted shape`
    ).toBe(true);
  };
  const asks = async (): Promise<void> => {
    const path = `${issuePath}/asks`;
    expectRecords(await read(path, "state=all"), path, {
      id: expect.any(String),
      question: expect.any(String),
      state: expect.any(String),
    });
  };
  const blocks = async (id: string): Promise<void> => {
    const path = `/api/v1/artifacts/${encodeURIComponent(id)}/blocks`;
    const answer = await read(path);
    expectRecords(answer, path, { id: expect.any(String), type: expect.any(String) });
    for (const node of [...fixture.statements, ...fixture.decisions, ...fixture.checks]) {
      if (node.artifactId === id) {
        expect(answer, `${path} holds the fixture's stored block ${node.block}`).toEqual(
          expect.arrayContaining([expect.objectContaining({ id: node.block })])
        );
      }
    }
  };

  let requirements: IssueCoverage["requirements"] | undefined;
  if (host === "spec" || host === "verification" || host === "conversation") {
    requirements = await coverage();
    await results();
  }
  if (host === "spec" || host === "decisions" || host === "conversation") {
    await decisions();
    await asks();
  }
  if (host === "conversation") {
    const comments = `${issuePath}/comments`;
    expectRecords(await read(comments), comments, {
      id: expect.any(String),
      body: expect.any(String),
    });
    const messages = `${issuePath}/messages`;
    expectRecords(await read(messages), messages, {
      message: { id: expect.any(String), body: expect.any(String) },
    });
  }
  const documents = new Set<string>();
  if (host === "spec" || host === "plan" || host === "conversation") documents.add(spec.id);
  if (host === "spec" || host === "verification" || host === "conversation") {
    if (verification === undefined) {
      throw new Error("host readiness has no actual Verification document");
    }
    documents.add(verification.id);
  }
  if ((host === "plan" || host === "conversation") && plan !== undefined) documents.add(plan.id);
  for (const id of documents) await blocks(id);
  return requirements;
}

async function witnessHost(
  page: Page,
  fixture: ScenarioFixture,
  host: OutlineView,
  requirements: IssueCoverage["requirements"] | undefined
): Promise<object> {
  if (host === "plan") {
    // Canonical Plan returns this paragraph before its data-plan-body wrapper.
    const content = root(page).getByTestId("issue-column");
    const empty = content.getByText(EMPTY_STATE_LINES.plan, { exact: true });
    await expect(empty, "Plan draws its successful no-task state").toHaveCount(1);
    await expect(empty).toBeVisible();
    if (legacyBaseRenderer) {
      await expect(content.locator('[data-plan-body] [role="tree"]')).toHaveAttribute(
        "aria-busy",
        "false"
      );
    }
    return { kind: "ready-empty", scope: "issue-column", words: EMPTY_STATE_LINES.plan };
  }
  let node: ExpectedNode | undefined;
  if (host === "conversation" || host === "decisions") {
    // An open issue ask stays on Conversation's frontier and outside Decisions' folded agent foot.
    node = fixture.asks.find((ask) => ask.state === "open");
  } else {
    node = fixture.statements[0];
  }
  if (node === undefined || !node.id || !node.words) {
    throw new Error(`${host} readiness has no fixture identity and stored words`);
  }
  const frozenRequirement = legacyBaseRenderer && (host === "spec" || host === "verification");
  const { block, reference } = node;
  const expectedWords = frozenRequirement
    ? requirements?.find(
        (requirement) => requirement.block_id === block && requirement.ref === reference
      )?.text
    : node.words;
  if (!expectedWords) {
    throw new Error(`${host} readiness has no browser coverage words for its fixture requirement`);
  }
  const body = host === "conversation" ? "[data-issue-body]" : `[data-${host}-body]`;
  const target = nodeRow(page, node).and(root(page).locator(`${body} [data-node-row]`));
  await expect(target, `${host} draws its own fixture identity once`).toHaveCount(1);
  await expect(target).toBeVisible();
  if (host === "conversation" || host === "decisions") {
    await expect(target).toHaveAttribute("data-node-type", "ask");
    await expect(target).toContainText(node.words);
  } else {
    await expect(words(target)).toBeVisible();
    if (frozenRequirement) await expect(words(target)).toHaveText(expectedWords);
    else await expect(words(target)).toContainText(expectedWords);
  }
  return {
    kind: "node",
    id: node.id,
    rendererId: rendererNodeId(node),
    words: expectedWords,
    body,
  };
}

/** LI-08 and RO-01 alone use this success gate before a host's absence assertion.
 * A true result means only the exact independent Plan refusal is pending, not browser readiness. */
export async function checkHostNegative(
  page: Page,
  source: ScenarioSource,
  fixture: ScenarioFixture,
  host: OutlineView,
  caseId: "li-08" | "ro-01",
  negative: () => Promise<unknown>
): Promise<boolean> {
  const name = `${caseId}-host-${host}`;
  if (legacyBaseRenderer && host === "graph") {
    await source.record(`${name}-readiness`, {
      host,
      comparison: "no-base-surface",
      reason:
        "Frozen parseIssuePath and VIEW_SLOTS have no Graph; IssueOutlinePage renders NotFoundPage.",
    });
    await source.record(`${name}-negative`, { host, state: "not-run", reason: "no-base-surface" });
    return false;
  }

  const responses: Response[] = [];
  const failures: Request[] = [];
  const reads: ReadReceipt[] = [];
  const owned = new WeakSet<Request>();
  let navigationTarget: string | undefined;
  let navigation: Request | undefined;
  let committed = false;
  const started = (request: Request): void => {
    if (request.method() !== "GET" || request.frame() !== page.mainFrame()) return;
    const url = new URL(request.url());
    if (request.isNavigationRequest()) {
      if (`${url.pathname}${url.search}` === navigationTarget) navigation = request;
      return;
    }
    if (committed && url.pathname.startsWith("/api/")) owned.add(request);
  };
  const navigated = (frame: Frame): void => {
    if (
      frame !== page.mainFrame() ||
      navigation === undefined ||
      frame.url() !== navigation.url()
    ) {
      return;
    }
    committed = true;
    navigation = undefined;
  };
  const observe = (response: Response): void => {
    const request = response.request();
    if (request === navigation && (response.status() === 204 || response.status() === 205)) {
      navigation = undefined;
    }
    if (owned.has(request)) responses.push(response);
  };
  const failed = (request: Request): void => {
    if (request === navigation) navigation = undefined;
    if (owned.has(request)) failures.push(request);
  };
  const read: BrowserRead = async (path, query = "") => {
    const key = `${path}?${query}`;
    const parameters = new URLSearchParams(query);
    const accepts = (request: Request): boolean => {
      const url = new URL(request.url());
      return (
        url.pathname === path &&
        url.searchParams.size === parameters.size &&
        [...parameters].every(([name, value]) => url.searchParams.get(name) === value)
      );
    };
    await expect
      .poll(() => responses.some((answer) => accepts(answer.request())) || failures.some(accepts), {
        message: `${host} receives its own browser GET ${key}`,
      })
      .toBe(true);
    const failure = failures.find(accepts);
    if (failure !== undefined) {
      throw new Error(`${host} browser GET ${key} failed: ${failure.failure()?.errorText}`);
    }
    const response = responses.find((answer) => accepts(answer.request()));
    if (response === undefined) throw new Error(`${host} has no browser response for ${key}`);
    const receipt: ReadReceipt = { path, query, status: response.status(), bodyFinished: false };
    reads.push(receipt);
    expect(await response.finished(), `${host} browser GET ${key} body completes`).toBeNull();
    receipt.bodyFinished = true;
    const body: unknown = await response.json();
    receipt.body = body;
    expect(response.ok(), `${host} browser GET ${key} succeeds (HTTP ${response.status()})`).toBe(
      true
    );
    return body;
  };
  let phase: "readiness" | "negative" = "readiness";
  // Full openView navigation resets the JS query cache; shared observers need only one answer.
  // Own only API GETs started after this navigation commits, never the previous document's reads.
  page.on("request", started);
  page.on("framenavigated", navigated);
  page.on("response", observe);
  page.on("requestfailed", failed);
  try {
    if (host === "plan") {
      try {
        await requirePlanView(page, source, fixture);
      } catch (error) {
        if (!(error instanceof PendingCapability) || error.row !== 1) throw error;
        await source.record(`${name}-readiness`, {
          host,
          state: "pending",
          independentProbe: "capability-1-plan-view",
          browserReads: [],
          witness: null,
        });
        await source.record(`${name}-negative`, {
          host,
          state: "not-run",
          reason: "exact Plan refusal",
        });
        return true;
      }
    }
    // The old document's hash/pushState events during the Plan probe cannot arm this navigation.
    navigationTarget = viewPath(fixture.key, host);
    await openView(page, fixture, host);
    let requirements: IssueCoverage["requirements"] | undefined;
    if (legacyBaseRenderer) {
      requirements = await readFrozenHost(fixture, host, read);
    } else {
      const path = `/api/v2/issues/${encodeURIComponent(fixture.key)}/tree`;
      const body = await read(path, `view=${host}&frame=1`);
      const decoded = decodeOutlineResponse(body, {
        issue: fixture.key,
        view: host,
        retry: () => {
          throw new Error(`${host} readiness does not retry failed browser reads`);
        },
      });
      expect(
        decoded.kind,
        `${host} browser response has the requested identity, scope and schema`
      ).toBe("loaded");
    }
    const witness = await witnessHost(page, fixture, host, requirements);
    await source.record(`${name}-readiness`, {
      host,
      state: "ready",
      browserReads: reads,
      witness,
    });
    phase = "negative";
    const evidence = await negative();
    await source.record(`${name}-negative`, { host, state: "passed", evidence });
    return false;
  } catch (error) {
    await source.record(`${name}-${phase}`, {
      host,
      state: "failed",
      ...(phase === "readiness" ? { browserReads: reads } : { readiness: `${name}-readiness` }),
      error: error instanceof Error ? error.message : String(error),
    });
    if (phase === "readiness") {
      await source.record(`${name}-negative`, {
        host,
        state: "not-run",
        reason: "readiness failed",
      });
    }
    throw error;
  } finally {
    page.off("request", started);
    page.off("framenavigated", navigated);
    page.off("response", observe);
    page.off("requestfailed", failed);
  }
}
